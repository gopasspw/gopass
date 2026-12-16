package agent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestCheckSocketSecurity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix mode/symlink socket checks")
	}

	t.Run("accepts listenSocket output", func(t *testing.T) {
		dir := shortTempDir(t)
		sockDir := filepath.Join(dir, "run")
		sockPath := filepath.Join(sockDir, "a.sock")
		l, _, err := listenSocket(sockPath)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = l.Close()
			_ = os.Remove(sockPath)
		})

		c := &Client{socketPath: sockPath}
		require.NoError(t, c.checkSocketSecurity())
	})

	t.Run("rejects permissive parent dir", func(t *testing.T) {
		dir := shortTempDir(t)
		sockDir := filepath.Join(dir, "run")
		sockPath := filepath.Join(sockDir, "a.sock")
		l, _, err := listenSocket(sockPath)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = l.Close()
			_ = os.Remove(sockPath)
		})
		require.NoError(t, os.Chmod(sockDir, 0o755))

		c := &Client{socketPath: sockPath}
		err = c.checkSocketSecurity()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "socket directory permissions")
	})

	t.Run("rejects symlink to socket", func(t *testing.T) {
		dir := shortTempDir(t)
		sockDir := filepath.Join(dir, "run")
		realSock := filepath.Join(sockDir, "real.sock")
		l, _, err := listenSocket(realSock)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = l.Close()
			_ = os.Remove(realSock)
		})
		linkSock := filepath.Join(sockDir, "link.sock")
		require.NoError(t, os.Symlink(realSock, linkSock))

		c := &Client{socketPath: linkSock}
		err = c.checkSocketSecurity()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "symlink")
	})

	t.Run("rejects regular file masquerading as socket", func(t *testing.T) {
		dir := shortTempDir(t)
		sockDir := filepath.Join(dir, "run")
		require.NoError(t, ensureSocketDir(sockDir))
		fakeSock := filepath.Join(sockDir, "fake.sock")
		require.NoError(t, os.WriteFile(fakeSock, nil, 0o600))

		c := &Client{socketPath: fakeSock}
		err := c.checkSocketSecurity()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a unix socket")
	})

	t.Run("rejects overly permissive socket file", func(t *testing.T) {
		dir := shortTempDir(t)
		sockDir := filepath.Join(dir, "run")
		sockPath := filepath.Join(sockDir, "a.sock")
		l, _, err := listenSocket(sockPath)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = l.Close()
			_ = os.Remove(sockPath)
		})
		require.NoError(t, os.Chmod(sockPath, 0o644))

		c := &Client{socketPath: sockPath}
		err = c.checkSocketSecurity()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "incorrect socket permissions")
	})

	t.Run("ensureSocketDir tightens existing permissive dir", func(t *testing.T) {
		dir := shortTempDir(t)
		sockDir := filepath.Join(dir, "loose")
		require.NoError(t, os.MkdirAll(sockDir, 0o755))
		require.NoError(t, os.Chmod(sockDir, 0o755))

		require.NoError(t, ensureSocketDir(sockDir))
		info, err := os.Lstat(sockDir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	})
}

func TestTimeoutBoundsAndOverflow(t *testing.T) {
	t.Parallel()

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	encoded := base64.StdEncoding.EncodeToString([]byte(id.String()))

	badTimeouts := []string{
		"-1",
		"-3600",
		"9223372037",          // int64 * time.Second overflow
		"9999999999999999999", // int64 parse overflow
		"2592001",             // > 30 days
		"notanumber",
	}

	for _, bad := range badTimeouts {
		a := &Agent{}
		resp := a.setTimeoutResponse([]string{bad})
		assert.Contains(t, resp, "ERR ", "set-timeout must reject %q", bad)

		err := a.loadSession([]string{"src", bad, encoded})
		require.Error(t, err, "session load must reject timeout %q", bad)
	}

	a := &Agent{}
	assert.Equal(t, "OK", a.setTimeoutResponse([]string{"0"}))
	assert.Equal(t, "OK", a.setTimeoutResponse([]string{"3600"}))
	a.lock()
}

func TestSetTimeoutRejectedDuringKeyringSession(t *testing.T) {
	t.Parallel()

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	encoded := base64.StdEncoding.EncodeToString([]byte(id.String()))

	a := &Agent{locked: true}
	t.Cleanup(a.lock)

	require.NoError(t, a.loadSession([]string{"keyring-source", "3600", encoded}))
	resp := a.setTimeoutResponse([]string{"0"})
	assert.Contains(t, resp, "ERR ")
	assert.Positive(t, a.lockInSeconds(), "auto-lock timer must remain armed")

	token := a.beginSession()
	require.NotEmpty(t, token)
	resp = a.setTimeoutResponse([]string{"0"})
	assert.Equal(t, "OK", resp)
	a.mux.Lock()
	assert.Equal(t, token, a.unlockToken, "pending unlockToken must not be cleared by set-timeout")
	a.mux.Unlock()
}

func TestAddSSHIdentityRejectedWhileLocked(t *testing.T) {
	t.Parallel()

	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := ssh.MarshalPrivateKey(privateKey, "test locked")
	require.NoError(t, err)
	args := []string{base64.StdEncoding.EncodeToString(pem.EncodeToMemory(block))}

	a := &Agent{locked: true, timeout: time.Hour}
	err = a.addSSHIdentity(args)
	require.ErrorIs(t, err, ErrAgentLocked)
	assert.Empty(t, a.identities)

	require.NoError(t, a.unlock())
	t.Cleanup(a.lock)
	require.NoError(t, a.addSSHIdentity(args))
	assert.Len(t, a.identities, 1)
	assert.Positive(t, a.lockInSeconds(), "adding SSH identity must keep auto-lock timer armed")
}

type blockingIdentity struct {
	inner   age.Identity
	started chan struct{}
	release chan struct{}
}

func (b *blockingIdentity) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	close(b.started)
	<-b.release

	return b.inner.Unwrap(stanzas)
}

func TestConcurrentLockDuringSlowDecrypt(t *testing.T) {
	t.Parallel()

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	buf := &bytes.Buffer{}
	wc, err := age.Encrypt(buf, id.Recipient())
	require.NoError(t, err)
	_, err = wc.Write([]byte("top secret"))
	require.NoError(t, err)
	require.NoError(t, wc.Close())
	ciphertext := buf.Bytes()

	started := make(chan struct{})
	release := make(chan struct{})
	blk := &blockingIdentity{inner: id, started: started, release: release}

	a := &Agent{
		identities: []age.Identity{blk},
		locked:     false,
	}

	type result struct {
		pt  []byte
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		pt, err := a.decrypt(ciphertext)
		resCh <- result{pt: pt, err: err}
	}()

	<-started

	// Lock must not block on the in-flight slow plugin decrypt.
	lockDone := make(chan struct{})
	go func() {
		a.lock()
		close(lockDone)
	}()

	select {
	case <-lockDone:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("lock() blocked while decrypt was in flight")
	}

	a.mux.Lock()
	assert.True(t, a.locked)
	assert.Empty(t, a.identities)
	a.mux.Unlock()

	close(release)
	res := <-resCh
	require.ErrorIs(t, res.err, ErrAgentLocked)
	assert.Nil(t, res.pt)
}

func TestClientExchangeStrictResponseFraming(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		wire    string
		want    string
		wantErr string
	}{
		{name: "bare OK", wire: "OK\n", want: ""},
		{name: "OK with payload", wire: "OK locked\n", want: "locked"},
		{name: "ERR with message", wire: "ERR nope\n", wantErr: "nope"},
		{name: "bare ERR", wire: "ERR\n", wantErr: "agent error"},
		{name: "malformed response", wire: "GARBAGE\n", wantErr: "unexpected agent response"},
		{name: "OK without space", wire: "OKAY\n", wantErr: "unexpected agent response"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clientConn, serverConn := net.Pipe()
			t.Cleanup(func() {
				_ = clientConn.Close()
				_ = serverConn.Close()
			})

			go func() {
				buf := make([]byte, 128)
				_, _ = serverConn.Read(buf)
				_, _ = serverConn.Write([]byte(tc.wire))
			}()

			c := &Client{}
			got, err := c.exchange(clientConn, "ping")
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAgentConcurrentUnlockDecryptLockRace(t *testing.T) {
	t.Parallel()

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	var buf bytes.Buffer
	wc, err := age.Encrypt(&buf, id.Recipient())
	require.NoError(t, err)
	_, err = wc.Write([]byte("concurrent-secret"))
	require.NoError(t, err)
	require.NoError(t, wc.Close())
	ciphertext := buf.Bytes()
	ctB64 := base64.StdEncoding.EncodeToString(ciphertext)
	idB64 := base64.StdEncoding.EncodeToString([]byte(id.String() + "\n"))

	a := &Agent{locked: true}
	t.Cleanup(func() {
		a.lock()
	})

	var wg sync.WaitGroup
	// Concurrent session and token-based identity loaders.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				tok := a.beginSession()
				_ = a.loadSessionGeneration([]string{"src-fp", "60", tok, idB64})
				_ = a.loadSession([]string{"src-fp", "60", idB64})
				tok2 := a.beginSession()
				_ = a.loadIdentities([]string{tok2, idB64})
			}
		}()
	}

	// Concurrent decryptors (both legacy decrypt and session decrypt).
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				pt, dErr := a.decrypt(ciphertext)
				if dErr == nil {
					assert.Equal(t, []byte("concurrent-secret"), pt)
				}
				pt, dErr = a.decryptSession([]string{"src-fp", ctB64})
				if dErr == nil {
					assert.Equal(t, []byte("concurrent-secret"), pt)
				}
			}
		}()
	}

	// Concurrent lockers and timeout/status observers.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_ = a.lockInSeconds()
				_ = a.setTimeout(time.Minute)
				a.lock()
			}
		}()
	}

	wg.Wait()
}
