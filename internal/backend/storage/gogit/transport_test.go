package gogit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type mockHostKeyCall struct {
	hostname          string
	keyType           string
	fingerprintSHA256 string
	knownMismatch     bool
}

type mockTransportProvider struct {
	mu           sync.Mutex
	credsFunc    func(ctx context.Context, rawURL string) (*GitCredentials, error)
	verifyFunc   func(ctx context.Context, hostname, keyType, fingerprintSHA256 string, knownMismatch bool) (HostKeyDecision, error)
	credCalls    int
	hostKeyCalls []mockHostKeyCall
}

func (m *mockTransportProvider) CredentialsForURL(ctx context.Context, rawURL string) (*GitCredentials, error) {
	m.mu.Lock()
	m.credCalls++
	fn := m.credsFunc
	m.mu.Unlock()

	if fn == nil {
		var noCreds *GitCredentials

		return noCreds, nil
	}

	return fn(ctx, rawURL)
}

func (m *mockTransportProvider) VerifySSHHostKey(ctx context.Context, hostname, keyType, fingerprintSHA256 string, knownMismatch bool) (HostKeyDecision, error) {
	m.mu.Lock()
	m.hostKeyCalls = append(m.hostKeyCalls, mockHostKeyCall{
		hostname:          hostname,
		keyType:           keyType,
		fingerprintSHA256: fingerprintSHA256,
		knownMismatch:     knownMismatch,
	})
	fn := m.verifyFunc
	m.mu.Unlock()

	if fn == nil {
		return HostKeyReject, nil
	}

	return fn(ctx, hostname, keyType, fingerprintSHA256, knownMismatch)
}

func (m *mockTransportProvider) getHostKeyCalls() []mockHostKeyCall {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]mockHostKeyCall, len(m.hostKeyCalls))
	copy(out, m.hostKeyCalls)

	return out
}

func (m *mockTransportProvider) getCredCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.credCalls
}

// generateTestEd25519Key generates an Ed25519 SSH key pair and returns its
// OpenSSH PEM bytes (encrypted if passphrase is non-empty) and public key.
func generateTestEd25519Key(t *testing.T, passphrase []byte) ([]byte, gossh.PublicKey, gossh.Signer) {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	var block *pem.Block
	if len(passphrase) > 0 {
		block, err = gossh.MarshalPrivateKeyWithPassphrase(priv, "", passphrase)
	} else {
		block, err = gossh.MarshalPrivateKey(priv, "")
	}
	require.NoError(t, err)

	pemBytes := pem.EncodeToMemory(block)
	sshPub, err := gossh.NewPublicKey(pub)
	require.NoError(t, err)

	signer, err := gossh.NewSignerFromKey(priv)
	require.NoError(t, err)

	return pemBytes, sshPub, signer
}

// mockSSHGitServer is a minimal in-process SSH server that authenticates a
// single client public key and responds to git-upload-pack exec requests with
// an empty repository advertisement ("0000"), exercising go-git's full SSH
// handshake, host-key verification, and client key auth without external binaries.
type mockSSHGitServer struct {
	ln       net.Listener
	mu       sync.RWMutex
	hostKey  gossh.Signer
	allowKey gossh.PublicKey
	wg       sync.WaitGroup
}

func startMockSSHGitServer(t *testing.T, hostKey gossh.Signer, allowKey gossh.PublicKey) *mockSSHGitServer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := &mockSSHGitServer{
		ln:       ln,
		hostKey:  hostKey,
		allowKey: allowKey,
	}

	s.wg.Add(1)
	go s.serve()

	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})

	return s
}

func (s *mockSSHGitServer) addr() string {
	return s.ln.Addr().String()
}

func (s *mockSSHGitServer) setHostKey(k gossh.Signer) {
	s.mu.Lock()
	s.hostKey = k
	s.mu.Unlock()
}

func (s *mockSSHGitServer) serve() {
	defer s.wg.Done()

	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}

		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() { _ = c.Close() }()
			s.handleConn(c)
		}(conn)
	}
}

func (s *mockSSHGitServer) handleConn(c net.Conn) {
	s.mu.RLock()
	hk := s.hostKey
	ak := s.allowKey
	s.mu.RUnlock()

	cfg := &gossh.ServerConfig{
		PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			if bytes.Equal(key.Marshal(), ak.Marshal()) {
				return &gossh.Permissions{}, nil
			}

			return nil, fmt.Errorf("unauthorized key")
		},
	}
	cfg.AddHostKey(hk)

	_, chans, reqs, err := gossh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go gossh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(gossh.UnknownChannelType, "unsupported")

			continue
		}
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func(ch gossh.Channel, reqs <-chan *gossh.Request) {
			defer func() { _ = ch.Close() }()
			for req := range reqs {
				if req.Type == "exec" {
					_ = req.Reply(true, nil)
					// Empty smart-git ref advertisement triggers ErrEmptyRemoteRepository
					// in go-git, allowing Clone to succeed cleanly.
					_, _ = ch.Write([]byte("0000"))
					_ = ch.CloseWrite()
					_, _ = io.Copy(io.Discard, ch)
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})

					return
				}
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
			}
		}(ch, requests)
	}
}

func TestSSHTransportProviderHostKeyTOFUAndMismatch(t *testing.T) {
	clientPEM, clientPub, _ := generateTestEd25519Key(t, nil)
	_, hostPub1, hostSigner1 := generateTestEd25519Key(t, nil)
	_, hostPub2, hostSigner2 := generateTestEd25519Key(t, nil)

	srv := startMockSSHGitServer(t, hostSigner1, clientPub)
	repoURL := fmt.Sprintf("ssh://git@%s/repo.git", srv.addr())
	expectedFP1 := gossh.FingerprintSHA256(hostPub1)
	expectedFP2 := gossh.FingerprintSHA256(hostPub2)

	t.Run("unknown host rejected by provider fails closed", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())
		t.Setenv("SSH_KNOWN_HOSTS", filepath.Join(t.TempDir(), "nonexistent"))

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				keyCopy := append([]byte(nil), clientPEM...)

				return &GitCredentials{SSHPrivateKeyPEM: keyCopy}, nil
			},
			verifyFunc: func(_ context.Context, hostname, keyType, fp string, mismatch bool) (HostKeyDecision, error) {
				assert.Equal(t, knownhosts.Normalize(srv.addr()), hostname)
				assert.Equal(t, hostPub1.Type(), keyType)
				assert.Equal(t, expectedFP1, fp)
				assert.False(t, mismatch)

				return HostKeyReject, nil
			},
		}

		ctx := WithTransportProvider(testContext(), provider)
		_, err := Clone(ctx, repoURL, t.TempDir(), "T", "t@e.org")
		require.Error(t, err)
		require.ErrorIs(t, err, ErrSSHHostKeyRejected)
		assert.Len(t, provider.getHostKeyCalls(), 1)
		_, statErr := os.Stat(knownHostsPath())
		assert.True(t, os.IsNotExist(statErr), "rejected host must not be pinned")
	})

	t.Run("unknown host accept once succeeds without persisting", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())
		t.Setenv("SSH_KNOWN_HOSTS", filepath.Join(t.TempDir(), "nonexistent"))

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return &GitCredentials{SSHPrivateKeyPEM: append([]byte(nil), clientPEM...)}, nil
			},
			verifyFunc: func(_ context.Context, _, _, _ string, mismatch bool) (HostKeyDecision, error) {
				assert.False(t, mismatch)

				return HostKeyAcceptOnce, nil
			},
		}

		ctx := WithTransportProvider(testContext(), provider)
		_, err := Clone(ctx, repoURL, t.TempDir(), "T", "t@e.org")
		require.NoError(t, err)
		_, statErr := os.Stat(knownHostsPath())
		assert.True(t, os.IsNotExist(statErr), "accept-once must not write ssh_known_hosts")

		// Second connection must prompt again.
		_, err = Clone(ctx, repoURL, t.TempDir(), "T", "t@e.org")
		require.NoError(t, err)
		assert.Len(t, provider.getHostKeyCalls(), 2)
	})

	t.Run("unknown host accept and pin persists 0600 and skips prompt on reconnect", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())
		t.Setenv("SSH_KNOWN_HOSTS", filepath.Join(t.TempDir(), "nonexistent"))

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return &GitCredentials{SSHPrivateKeyPEM: append([]byte(nil), clientPEM...)}, nil
			},
			verifyFunc: func(_ context.Context, _, _, _ string, _ bool) (HostKeyDecision, error) {
				return HostKeyAcceptAndPin, nil
			},
		}

		ctx := WithTransportProvider(testContext(), provider)
		_, err := Clone(ctx, repoURL, t.TempDir(), "T", "t@e.org")
		require.NoError(t, err)
		assert.Len(t, provider.getHostKeyCalls(), 1)

		khPath := knownHostsPath()
		fi, err := os.Lstat(khPath)
		require.NoError(t, err)
		if runtime.GOOS != "windows" {
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
		}
		pinnedBefore, err := os.ReadFile(khPath)
		require.NoError(t, err)

		// Second connection must match ssh_known_hosts without invoking VerifySSHHostKey.
		_, err = Clone(ctx, repoURL, t.TempDir(), "T", "t@e.org")
		require.NoError(t, err)
		assert.Len(t, provider.getHostKeyCalls(), 1, "pinned host must not re-prompt")

		// Now rotate server host key to simulate MITM / host-key mismatch.
		srv.setHostKey(hostSigner2)
		defer srv.setHostKey(hostSigner1)

		// Even if provider erroneously returns HostKeyAcceptAndPin on mismatch,
		// gogit must hard-fail and leave ssh_known_hosts unmodified.
		_, err = Clone(ctx, repoURL, t.TempDir(), "T", "t@e.org")
		require.Error(t, err)
		require.ErrorIs(t, err, ErrSSHHostKeyMismatch)

		calls := provider.getHostKeyCalls()
		require.Len(t, calls, 2)
		assert.True(t, calls[1].knownMismatch, "mismatch callback must set knownMismatch=true")
		assert.Equal(t, expectedFP2, calls[1].fingerprintSHA256)

		pinnedAfter, err := os.ReadFile(khPath)
		require.NoError(t, err)
		assert.Equal(t, pinnedBefore, pinnedAfter, "mismatch must never overwrite ssh_known_hosts")
	})

	t.Run("nil provider fails closed on unknown host", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())
		t.Setenv("SSH_KNOWN_HOSTS", filepath.Join(t.TempDir(), "nonexistent"))

		cb := sshHostKeyCallback(context.Background(), nil)
		err := cb(srv.addr(), srv.ln.Addr(), hostPub1)
		require.Error(t, err)
	})

	t.Run("symlinked ssh_known_hosts rejected on read and write", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())

		khPath := knownHostsPath()
		require.NoError(t, os.MkdirAll(filepath.Dir(khPath), 0o700))
		target := filepath.Join(t.TempDir(), "outside-known-hosts")
		require.NoError(t, os.WriteFile(target, []byte(knownhosts.Line([]string{knownhosts.Normalize(srv.addr())}, hostPub1)+"\n"), 0o600))
		require.NoError(t, os.Symlink(target, khPath))

		provider := &mockTransportProvider{
			verifyFunc: func(_ context.Context, _, _, _ string, _ bool) (HostKeyDecision, error) {
				return HostKeyAcceptAndPin, nil
			},
		}

		cb := sshHostKeyCallback(context.Background(), provider)
		err := cb(srv.addr(), srv.ln.Addr(), hostPub1)
		require.Error(t, err)
		require.ErrorIs(t, err, ErrSSHHostKeyInvalid)

		err = pinAppKnownHost(khPath, knownhosts.Normalize(srv.addr()), hostPub1)
		require.Error(t, err)
		require.ErrorIs(t, err, ErrSSHHostKeyInvalid)
	})
}

func TestSSHHostKeyCallbackConcurrentRace(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	_, hostPub1, _ := generateTestEd25519Key(t, nil)
	_, hostPub2, _ := generateTestEd25519Key(t, nil)

	provider := &mockTransportProvider{
		verifyFunc: func(_ context.Context, _, _, _ string, mismatch bool) (HostKeyDecision, error) {
			if mismatch {
				return HostKeyReject, nil
			}

			return HostKeyAcceptAndPin, nil
		},
	}
	cb := sshHostKeyCallback(context.Background(), provider)
	dummyAddr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				assert.NoError(t, cb("host-a.example.com:22", dummyAddr, hostPub1))
			} else {
				assert.NoError(t, cb("host-b.example.com:22", dummyAddr, hostPub2))
			}
		}(i)
	}
	wg.Wait()
}

func TestTransportProviderZeroesSSHKeyAndPassphraseBuffers(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	allZero := func(b []byte) bool {
		for _, v := range b {
			if v != 0 {
				return false
			}
		}

		return true
	}

	t.Run("unencrypted key zeroed after signer construction", func(t *testing.T) {
		pemBytes, _, _ := generateTestEd25519Key(t, nil)
		creds := &GitCredentials{
			SSHUsername:      "alice",
			SSHPrivateKeyPEM: pemBytes,
		}
		assert.Contains(t, creds.SafeStr(), "hasSSHKey:true")

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return creds, nil
			},
		}

		ctx := WithTransportProvider(context.Background(), provider)
		auth, err := resolveAuth(ctx, "git@example.com:org/repo.git", t.TempDir())
		require.NoError(t, err)
		require.NotNil(t, auth)

		pk, ok := auth.(*gitssh.PublicKeys)
		require.True(t, ok)
		assert.Equal(t, "alice", pk.User)
		assert.True(t, allZero(creds.SSHPrivateKeyPEM), "SSHPrivateKeyPEM must be zeroed immediately after signer construction")
	})

	t.Run("encrypted key and passphrase zeroed after signer construction", func(t *testing.T) {
		pass := []byte("super-secret-ssh-passphrase")
		pemBytes, _, _ := generateTestEd25519Key(t, pass)
		creds := &GitCredentials{
			SSHPrivateKeyPEM: pemBytes,
			SSHPassphrase:    pass,
		}

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return creds, nil
			},
		}

		ctx := WithTransportProvider(context.Background(), provider)
		auth, err := resolveAuth(ctx, "ssh://git@example.com/org/repo.git", t.TempDir())
		require.NoError(t, err)
		require.NotNil(t, auth)

		assert.True(t, allZero(creds.SSHPrivateKeyPEM), "SSHPrivateKeyPEM must be zeroed")
		assert.True(t, allZero(creds.SSHPassphrase), "SSHPassphrase must be zeroed")
	})

	t.Run("key and passphrase still zeroed when parsing fails", func(t *testing.T) {
		pass := []byte("wrong-passphrase")
		pemBytes, _, _ := generateTestEd25519Key(t, []byte("correct-passphrase"))
		creds := &GitCredentials{
			SSHPrivateKeyPEM: pemBytes,
			SSHPassphrase:    pass,
		}

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return creds, nil
			},
		}

		ctx := WithTransportProvider(context.Background(), provider)
		auth, err := resolveAuth(ctx, "git@example.com:org/repo.git", t.TempDir())
		require.Error(t, err)
		assert.Nil(t, auth)

		assert.True(t, allZero(creds.SSHPrivateKeyPEM), "SSHPrivateKeyPEM must be zeroed on parse failure")
		assert.True(t, allZero(creds.SSHPassphrase), "SSHPassphrase must be zeroed on parse failure")
	})
}

func TestHTTPSTransportProviderAndPlaintextHTTPBlocked(t *testing.T) {
	t.Run("plaintext HTTP blocks TransportProvider credentials by default", func(t *testing.T) {
		var sawAuthHeader atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				sawAuthHeader.Store(true)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		provider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return &GitCredentials{
					HTTPUsername: "alice",
					HTTPPassword: "secret-pat-value",
				}, nil
			},
		}

		cfg := config.NewInMemory()
		ctx := cfg.WithConfig(context.Background())
		ctx = WithTransportProvider(ctx, provider)

		_, err := Clone(ctx, srv.URL+"/repo.git", t.TempDir(), "T", "t@e.org")
		require.Error(t, err)
		assert.False(t, sawAuthHeader.Load(), "plaintext HTTP must never send Authorization header by default")
		assert.Equal(t, 0, provider.getCredCalls(), "CredentialsForURL must not be called for blocked plaintext HTTP")

		// With explicit user-scoped opt-in, credentials are resolved and sent.
		require.NoError(t, cfg.SetEnv("gogit.allow-insecure-http", "true"))
		_, _ = Clone(ctx, srv.URL+"/repo.git", t.TempDir(), "T", "t@e.org")
		assert.True(t, sawAuthHeader.Load(), "opted-in HTTP should send Authorization header")
		assert.Equal(t, 1, provider.getCredCalls())
	})

	t.Run("HTTPS resolves BasicAuth and TokenAuth from TransportProvider", func(t *testing.T) {
		var gotAuth string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		// 1. BasicAuth (username + password)
		basicProvider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return &GitCredentials{HTTPUsername: "alice", HTTPPassword: "pat-123"}, nil
			},
		}
		ctx := WithTransportProvider(config.NewContextInMemory(), basicProvider)
		auth, err := resolveAuth(ctx, srv.URL+"/repo.git", t.TempDir())
		require.NoError(t, err)
		basic, ok := auth.(*githttp.BasicAuth)
		require.True(t, ok)

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/repo.git", nil)
		require.NoError(t, err)
		basic.SetAuth(req)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.True(t, strings.HasPrefix(gotAuth, "Basic "))

		// 2. TokenAuth (password/token only)
		tokenProvider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return &GitCredentials{HTTPPassword: "bearer-token-xyz"}, nil
			},
		}
		ctx = WithTransportProvider(config.NewContextInMemory(), tokenProvider)
		auth, err = resolveAuth(ctx, srv.URL+"/repo.git", t.TempDir())
		require.NoError(t, err)
		tok, ok := auth.(*githttp.TokenAuth)
		require.True(t, ok)

		req, err = http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/repo.git", nil)
		require.NoError(t, err)
		tok.SetAuth(req)
		resp, err = srv.Client().Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, "Bearer bearer-token-xyz", gotAuth)

		// 3. Provider error propagates fail-closed
		errProvider := &mockTransportProvider{
			credsFunc: func(_ context.Context, _ string) (*GitCredentials, error) {
				return nil, errors.New("keychain locked")
			},
		}
		ctx = WithTransportProvider(config.NewContextInMemory(), errProvider)
		auth, err = resolveAuth(ctx, srv.URL+"/repo.git", t.TempDir())
		require.Error(t, err)
		assert.Nil(t, auth)
	})
}

func countCommits(t *testing.T, repo *git.Repository) int {
	t.Helper()

	iter, err := repo.CommitObjects()
	require.NoError(t, err)
	defer iter.Close()

	n := 0
	require.NoError(t, iter.ForEach(func(_ *object.Commit) error {
		n++

		return nil
	}))

	return n
}

func TestShallowCloneDepth1AndFetchFullHistory(t *testing.T) {
	ctx := testContext()

	remoteDir := t.TempDir()
	remote, err := Init(ctx, remoteDir, "Remote", "r@e.org")
	require.NoError(t, err)

	// Create 4 distinct commits on remote.
	for i := 1; i <= 4; i++ {
		require.NoError(t, remote.Set(ctx, "secret.gpg", []byte(fmt.Sprintf("v%d", i))))
		require.NoError(t, remote.Add(ctx, "secret.gpg"))
		require.NoError(t, remote.Commit(ctx, fmt.Sprintf("commit %d", i)))
	}
	assert.GreaterOrEqual(t, countCommits(t, remote.repo), 4)

	// Clone with Depth: 1.
	shallowCtx := WithCloneDepth(ctx, 1)
	assert.Equal(t, 1, CloneDepthFromContext(shallowCtx))

	localDir := t.TempDir()
	local, err := Clone(shallowCtx, remoteDir, localDir, "Local", "l@e.org")
	require.NoError(t, err)

	got, err := local.Get(ctx, "secret.gpg")
	require.NoError(t, err)
	assert.Equal(t, "v4", string(got))

	shallows, err := local.repo.Storer.Shallow()
	require.NoError(t, err)
	assert.NotEmpty(t, shallows, "shallow clone must record shallow boundary commits")
	assert.Equal(t, 1, countCommits(t, local.repo), "shallow clone Depth:1 should contain only 1 commit")

	// Unshallow on demand via FetchFullHistory.
	require.NoError(t, local.FetchFullHistory(shallowCtx, "origin"))
	assert.GreaterOrEqual(t, countCommits(t, local.repo), 4, "FetchFullHistory must fetch full commit history")

	revs, err := local.Revisions(ctx, "secret.gpg")
	require.NoError(t, err)
	assert.Len(t, revs, 4)

	// Verify NoNetwork skips FetchFullHistory cleanly.
	noNetCtx := ctxutil.WithNoNetwork(ctx, true)
	require.NoError(t, local.FetchFullHistory(noNetCtx, "origin"))
}
