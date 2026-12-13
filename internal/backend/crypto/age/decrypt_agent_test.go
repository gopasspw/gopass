package age

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// useShortTempDir relocates TMPDIR to a short, writable directory before any
// t.TempDir() call, but only if the default TMPDIR would produce a socket path
// too long for the OS. macOS caps unix-domain socket paths at ~104 bytes, and a
// deeply nested TMPDIR (e.g. under nix-shell) plus the appended
// ".run/gopass-age-agent.sock" easily exceeds that, surfacing as
// `bind: invalid argument` when the agent tries to listen.
func useShortTempDir(t *testing.T) {
	t.Helper()
	// Include the actual test name, the random suffix, and t.TempDir's child
	// directory rather than assuming every test name fits a fixed length.
	socketPath := func(base string) string {
		return filepath.Join(base, strings.ReplaceAll(t.Name(), "/", "_")+strings.Repeat("x", 10), "001", ".run", "gopass-age-agent.sock")
	}
	probe := socketPath(os.TempDir())
	if len(probe) <= 100 {
		return
	}
	for _, c := range []string{"/tmp/gpa", "/tmp/claude/gpa"} {
		if len(socketPath(c)) > 100 {
			continue
		}
		if err := os.MkdirAll(c, 0o700); err == nil {
			t.Setenv("TMPDIR", c)

			return
		}
	}
	t.Fatal("cannot find a short writable TMPDIR for the age agent unix socket")
}

// ctxWithAgentEnabled returns a context whose config has age.agent-enabled=true
// so that Age.Decrypt routes through the agent code path.
func ctxWithAgentEnabled(t *testing.T) context.Context {
	t.Helper()
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.agent-enabled", "true"))

	return cfg.WithConfig(t.Context())
}

// startFreshAgent starts an age agent that — like one launched ahead of time by
// launchd — holds NO identities, and waits until it is reachable. The socket is
// isolated to the test's GOPASS_HOMEDIR (set up by newTestAge).
func startFreshAgent(t *testing.T) *agent.Agent {
	t.Helper()
	ctx := t.Context()
	a, err := agent.New()
	require.NoError(t, err)

	runErr := make(chan error, 1)
	go func() {
		runErr <- a.Run(ctx)
	}()

	c := agent.NewClient()
	var lastPingErr error
	for range 60 {
		if err := c.Ping(); err == nil {
			return a
		} else {
			lastPingErr = err
		}
		select {
		case e := <-runErr:
			if e != nil {
				t.Fatalf("agent.Run exited early: %v", e)
			}
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("age agent did not become ready in time; last ping error: %v", lastPingErr)

	return nil
}

func encryptToRecipient(t *testing.T, rec age.Recipient, plaintext []byte) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	wc, err := age.Encrypt(buf, rec)
	require.NoError(t, err)
	_, err = wc.Write(plaintext)
	require.NoError(t, err)
	require.NoError(t, wc.Close())

	return buf.Bytes()
}

// TestDecryptSelfHealsOnFreshAgent reproduces the launchd-style failure.
//
// When the age agent is started ahead of time (e.g. by launchd) it is reachable
// but holds zero identities. Age.Decrypt is expected to notice this and load the
// backend's identities into the agent before decrypting through it.
//
// On current master this test FAILS: decryptWithAgent only self-heals when the
// agent reports "agent is locked", but a fresh *unlocked* agent returns
// "no identities specified". That error is not recognised, so Age.Decrypt
// silently falls back to direct decryption and the agent is never populated.
// The final raw client decrypt below therefore fails — which is the bug.
//
// After fixing decryptWithAgent to treat "no identities specified" the same as
// "agent is locked", the agent gets populated and the whole test passes.
func TestDecryptSelfHealsOnFreshAgent(t *testing.T) {
	useShortTempDir(t)
	a := newTestAge(t)
	ctx := ctxWithAgentEnabled(t)

	// Give the backend an identity it can load from disk (scrypt-protected with
	// the fixed test passphrase configured by newTestAge).
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(ctx, id))

	// Start a launchd-style agent: up and reachable, but with zero identities.
	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)

	plaintext := []byte("the owls are not what they seem")
	ciphertext := encryptToRecipient(t, id.Recipient(), plaintext)

	// Age.Decrypt must succeed ...
	pt, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	require.Equal(t, plaintext, pt)

	// ... AND it must have routed through the agent. Proof: a raw client decrypt
	// must now succeed, because Age.Decrypt should have loaded the identities
	// into the previously-empty agent. If this fails with "no identities
	// specified", Age.Decrypt fell back to direct decryption instead of using
	// the agent — the very symptom seen with a launchd-managed agent.
	raw := agent.NewClient()
	pt2, err := raw.Decrypt(ciphertext)
	require.NoError(t, err, "agent should hold identities after Age.Decrypt self-heals")
	require.Equal(t, plaintext, pt2)
}

// TestDecryptMultipleIdentitiesViaAgent reproduces the original user-facing
// symptom on the full path: a keyring with several identities, Age.Decrypt
// routing through the agent's self-heal, and a secret encrypted to a NON-first
// identity decrypting via the agent.
//
// Before the framing fix the client sent identities newline-separated, so the
// line-oriented agent parsed only the first one; when map iteration put another
// identity first the agent never received the one this secret was encrypted to
// and silently fell back to local decryption (the browser-vs-CLI discrepancy).
// Here the agent must end up holding BOTH identities — proven by a raw client
// decrypting id2's ciphertext after Age.Decrypt self-heals.
func TestDecryptMultipleIdentitiesViaAgent(t *testing.T) {
	useShortTempDir(t)
	a := newTestAge(t)
	ctx := ctxWithAgentEnabled(t)

	id1, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	id2, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	require.NoError(t, a.addIdentity(ctx, id1))
	require.NoError(t, a.addIdentity(ctx, id2))

	// launchd-style agent: reachable, zero identities.
	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)

	// Secret encrypted to id2 only — the agent must hold id2 to decrypt it.
	plaintext := []byte("the owls are not what they seem")
	ciphertext := encryptToRecipient(t, id2.Recipient(), plaintext)

	// Age.Decrypt must succeed and route through the agent.
	pt, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	require.Equal(t, plaintext, pt)

	// Proof the agent loaded BOTH identities (not just whichever sorted first):
	// a raw client with no local fallback can decrypt id2's ciphertext.
	raw := agent.NewClient()
	pt2, err := raw.Decrypt(ciphertext)
	require.NoError(t, err, "agent must hold id2 after self-heal, not just the first identity")
	require.Equal(t, plaintext, pt2)
}

func TestDecryptCachesEncryptedSSHIdentityInAgent(t *testing.T) {
	useShortTempDir(t)
	sshCacheMu.Lock()
	sshCache = nil
	sshCacheMu.Unlock()
	t.Cleanup(func() {
		sshCacheMu.Lock()
		sshCache = nil
		sshCacheMu.Unlock()
	})

	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	sshDir := filepath.Join(home, ".ssh")
	require.NoError(t, os.MkdirAll(sshDir, 0o700))

	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	passphrase := []byte("correct horse battery staple")
	block, err := ssh.MarshalPrivateKeyWithPassphrase(privateKey, "test", passphrase)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sshDir, "id_ed25519"), pem.EncodeToMemory(block), 0o600))
	sshPublicKey, err := ssh.NewPublicKey(publicKey)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sshDir, "id_ed25519.pub"), ssh.MarshalAuthorizedKey(sshPublicKey), 0o600))
	recipient, err := agessh.NewEd25519Recipient(sshPublicKey)
	require.NoError(t, err)

	ctx := ctxWithAgentEnabled(t)
	a, err := New(ctx, true, "")
	require.NoError(t, err)
	prompts := 0
	a.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
		prompts++

		return passphrase, nil
	})

	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)

	plaintext := []byte("ssh identity survives the client process")
	ciphertext := encryptToRecipient(t, recipient, plaintext)

	// The empty agent cannot decrypt yet, so the backend falls back locally,
	// prompts once, then transfers only the successfully used SSH identity.
	decrypted, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	require.Equal(t, plaintext, decrypted)
	require.Equal(t, 1, prompts)

	// A raw agent client has no local fallback. Success proves the unlocked SSH
	// identity was transferred and is independently usable by a new process.
	client := agent.NewClient()
	decrypted, err = client.Decrypt(ciphertext)
	require.NoError(t, err)
	require.Equal(t, plaintext, decrypted)

	// Locking must clear the SSH identity. Reset the process-global discovery
	// cache to model a fresh gopass process, then confirm a second prompt is
	// needed before the identity is loaded again.
	require.NoError(t, client.Lock())
	sshCacheMu.Lock()
	sshCache = nil
	sshCacheMu.Unlock()

	afterLock, err := New(ctx, true, "")
	require.NoError(t, err)
	afterLock.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
		prompts++

		return passphrase, nil
	})
	decrypted, err = afterLock.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	require.Equal(t, plaintext, decrypted)
	require.Equal(t, 2, prompts)
}

// A lock that reaches the agent while the keyring passphrase prompt is open
// must win over the load that follows the prompt.
func TestLockDuringPassphrasePromptKeepsAgentLocked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("age agent requires Unix sockets")
	}
	useShortTempDir(t)
	a := newTestAge(t)
	ctx := ctxWithAgentEnabled(t)

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(ctx, id))
	ciphertext := encryptToRecipient(t, id.Recipient(), []byte("entry"))

	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)
	client := agent.NewClient()

	for _, tc := range []struct {
		name string
		load func() error
	}{
		{name: "decrypt", load: func() error {
			_, err := a.decryptWithAgent(ctx, ciphertext)

			return err
		}},
		{name: "unlock", load: func() error { return a.loadAgent(ctx, client) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.pwCallback = func(string, bool) ([]byte, error) {
				require.NoError(t, client.Lock())

				return []byte("test-passphrase"), nil
			}
			require.Error(t, tc.load(), "load after a lock during the prompt")

			status, err := client.Status()
			require.NoError(t, err)
			require.Equal(t, "locked", status)

			// Unlocking without a new load must not expose the identities.
			require.NoError(t, client.Unlock())
			_, err = client.Decrypt(ciphertext)
			require.Error(t, err, "agent holds identities after a lock during the prompt")

			a.pwCallback = func(string, bool) ([]byte, error) { return []byte("test-passphrase"), nil }
			require.NoError(t, client.Lock())
			require.NoError(t, tc.load(), "load without a lock")
			_, err = client.Decrypt(ciphertext)
			require.NoError(t, err)
		})
	}
}

func TestChangedAgentTimeoutReachesRunningAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("age agent requires Unix sockets")
	}
	useShortTempDir(t)
	a := newTestAge(t)
	ctx := ctxWithAgentEnabled(t)
	cfg, _ := config.FromContext(ctx)

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(ctx, id))
	ciphertext := encryptToRecipient(t, id.Recipient(), []byte("entry"))

	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)
	client := agent.NewClient()

	for _, tc := range []struct {
		timeout string
		armed   bool
		atMost  int
	}{
		{timeout: "0"},
		{timeout: "600", armed: true, atMost: 600},
		{timeout: "60", armed: true, atMost: 60},
		{timeout: "0"},
	} {
		require.NoError(t, cfg.Set("", "age.agent-timeout", tc.timeout))
		_, err := a.Decrypt(ctx, ciphertext)
		require.NoError(t, err)

		status, err := client.Status()
		require.NoError(t, err)
		require.NotEqual(t, "locked", status, "agent status with age.agent-timeout = %s", tc.timeout)

		lockIn, err := client.LockIn()
		require.NoError(t, err)
		if !tc.armed {
			require.Negative(t, lockIn, "LockIn() with age.agent-timeout = %s", tc.timeout)

			continue
		}
		require.Positive(t, lockIn, "LockIn() with age.agent-timeout = %s", tc.timeout)
		require.LessOrEqual(t, lockIn, tc.atMost, "LockIn() with age.agent-timeout = %s", tc.timeout)
	}
}

// An agent of an earlier release has no load-identities command.
func TestLoadOldAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("age agent requires Unix sockets")
	}
	useShortTempDir(t)
	a := newTestAge(t)
	ctx := ctxWithAgentEnabled(t)

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(ctx, id))
	ciphertext := encryptToRecipient(t, id.Recipient(), []byte("entry"))

	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)
	client := agent.NewClient()
	require.NoError(t, client.Lock())

	require.NoError(t, a.loadOldAgent(ctx, client, 60))
	_, err = client.Decrypt(ciphertext)
	require.NoError(t, err)
	lockIn, err := client.LockIn()
	require.NoError(t, err)
	require.Positive(t, lockIn)
}
