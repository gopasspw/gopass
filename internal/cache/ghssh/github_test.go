package ghssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func testED25519AuthorizedKey(t *testing.T) string {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)

	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

func TestListKeys(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tempDir)

	validKey := testED25519AuthorizedKey(t)

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/validuser.keys" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(validKey + "\n"))
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	cache, err := New()
	require.NoError(t, err)

	t.Run("valid user", func(t *testing.T) {
		keys, err := cache.ListKeys(t.Context(), "validuser")
		require.NoError(t, err)
		assert.Equal(t, []string{validKey}, keys)

		// Second call hits disk cache cleanly.
		keys2, err := cache.ListKeys(t.Context(), "validuser")
		require.NoError(t, err)
		assert.Equal(t, []string{validKey}, keys2)
	})

	t.Run("invalid user", func(t *testing.T) {
		keys, err := cache.ListKeys(t.Context(), "invaliduser")
		require.Error(t, err)
		assert.Nil(t, keys)
	})
}

func TestFetchKeys(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tempDir)

	validKey := testED25519AuthorizedKey(t)

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/validuser.keys" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(validKey + "\n"))
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	cache, err := New()
	require.NoError(t, err)

	t.Run("valid user", func(t *testing.T) {
		keys, err := cache.fetchKeys(t.Context(), "validuser")
		require.NoError(t, err)
		assert.Equal(t, []string{validKey}, keys)
	})

	t.Run("invalid user", func(t *testing.T) {
		keys, err := cache.fetchKeys(t.Context(), "invaliduser")
		require.Error(t, err)
		assert.Nil(t, keys)
	})
}

func TestListKeysRejectsInvalidNames(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	validKey := testED25519AuthorizedKey(t)
	requests := 0
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = w.Write([]byte(validKey + "\n"))
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	cache, err := New()
	require.NoError(t, err)

	for _, user := range []string{"", "victim#", "victim?", "org/repo", "../victim", "a b", "a.keys", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		keys, err := cache.ListKeys(t.Context(), user)
		require.Error(t, err, "ListKeys(%q)", user)
		assert.Nil(t, keys)
	}
	assert.Zero(t, requests, "requests for invalid names")

	keys, err := cache.ListKeys(t.Context(), "valid-user1")
	require.NoError(t, err)
	assert.Equal(t, []string{validKey}, keys)
}

func TestListKeysKeepsAcceptedKeys(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	first := testED25519AuthorizedKey(t)
	second := testED25519AuthorizedKey(t)
	other := testED25519AuthorizedKey(t)
	third := testED25519AuthorizedKey(t)

	served := first + "\n"
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(served))
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	cache, err := New()
	require.NoError(t, err)

	list := func() []string {
		t.Helper()
		// Drop the short-lived entry, as if it had expired.
		_ = cache.disk.Remove("user")
		keys, err := cache.ListKeys(t.Context(), "user")
		require.NoError(t, err)

		return keys
	}

	assert.Equal(t, []string{first}, list(), "first use")

	served = first + "\n" + second + "\n"
	assert.Equal(t, []string{first}, list(), "added key, no Confirm")

	var asked []string
	cache.Confirm = func(_ context.Context, _ string, added []string) bool {
		asked = added

		return false
	}
	assert.Equal(t, []string{first}, list(), "added key, declined")
	assert.Equal(t, []string{second}, asked)

	served = other + "\n"
	_ = cache.disk.Remove("user")
	keys, err := cache.ListKeys(t.Context(), "user")
	require.Error(t, err, "replaced key, declined")
	assert.Empty(t, keys, "replaced key, declined")

	// the next run
	cache, err = New()
	require.NoError(t, err)
	cache.Confirm = func(context.Context, string, []string) bool { return true }
	assert.Equal(t, []string{other}, list(), "replaced key, accepted")

	served = other + "\n" + third + "\n"
	cache.Confirm = nil
	assert.Equal(t, []string{other}, list(), "accepted keys were stored")
}

func TestListKeysAsksAgainAfterDecline(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	first := testED25519AuthorizedKey(t)
	second := testED25519AuthorizedKey(t)

	served, requests := first+"\n", 0
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = w.Write([]byte(served))
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	cache, err := New()
	require.NoError(t, err)

	list := func() []string {
		t.Helper()
		keys, err := cache.ListKeys(t.Context(), "user")
		require.NoError(t, err)

		return keys
	}

	assert.Equal(t, []string{first}, list(), "first use")
	assert.Equal(t, []string{first}, list(), "cached")
	assert.Equal(t, 1, requests)

	// the cached entry expires and GitHub lists another key
	require.NoError(t, cache.disk.Remove("user"))
	served = first + "\n" + second + "\n"
	assert.Equal(t, []string{first}, list(), "added key, no Confirm")
	assert.Equal(t, 2, requests)

	assert.Equal(t, []string{first}, list(), "second call of the same run")
	assert.Equal(t, 2, requests)

	// the next run has a terminal
	cache, err = New()
	require.NoError(t, err)
	cache.Confirm = func(context.Context, string, []string) bool { return true }
	assert.Equal(t, []string{first, second}, list(), "added key, accepted on the next run")
	assert.Equal(t, 3, requests)

	assert.Equal(t, []string{first, second}, list(), "accepted keys are cached")
	assert.Equal(t, 3, requests)
}

func TestListKeysDropsRemovedKeys(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	first := testED25519AuthorizedKey(t)
	second := testED25519AuthorizedKey(t)
	third := testED25519AuthorizedKey(t)

	served, status, requests := first+"\n"+second+"\n", http.StatusOK, 0
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(status)
		_, _ = w.Write([]byte(served))
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	cache, err := New()
	require.NoError(t, err)

	list := func() []string {
		t.Helper()
		keys, err := cache.ListKeys(t.Context(), "user")
		require.NoError(t, err)

		return keys
	}

	assert.Equal(t, []string{first, second}, list(), "first use")

	served = second + "\n"
	assert.Equal(t, []string{first, second}, list(), "cached list")
	assert.Equal(t, 1, requests, "requests with a cached list")

	cache.Refresh()
	assert.Equal(t, []string{second}, list(), "after Refresh")
	assert.Equal(t, []string{second}, list(), "second call after Refresh")
	assert.Equal(t, 2, requests, "requests after one Refresh")

	// A removed key goes away even when a new key is declined.
	served = third + "\n" + second + "\n" + first + "\n"
	cache.Refresh()
	assert.Equal(t, []string{second}, list(), "re-added key, no Confirm")

	status = http.StatusInternalServerError
	cache.Refresh()
	assert.Equal(t, []string{second}, list(), "fetch fails after Refresh")
	assert.Equal(t, []string{second}, list(), "second call after a failed fetch")
	assert.Equal(t, 4, requests, "requests after a failed fetch")
}

func TestListKeysFetchesOncePerRun(t *testing.T) {
	first := testED25519AuthorizedKey(t)
	second := testED25519AuthorizedKey(t)

	for _, tc := range []struct {
		desc string
		// accepted is the key list of an earlier run, if any.
		accepted string
		status   int
		served   string
		prompts  int
	}{
		{desc: "fetch fails", status: http.StatusInternalServerError},
		{desc: "no keys", status: http.StatusOK},
		{desc: "all keys replaced, declined", accepted: first, status: http.StatusOK, served: second, prompts: 1},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())

			status, served, requests := http.StatusOK, tc.accepted, 0
			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(status)
				_, _ = w.Write([]byte(served))
			}))
			defer mockServer.Close()

			oURL := baseURL
			baseURL = mockServer.URL
			defer func() {
				baseURL = oURL
			}()

			cache, err := New()
			require.NoError(t, err)

			if tc.accepted != "" {
				_, err := cache.ListKeys(t.Context(), "user")
				require.NoError(t, err)
				require.NoError(t, cache.disk.Remove("user"))

				cache, err = New()
				require.NoError(t, err)
			}

			prompts := 0
			cache.Confirm = func(context.Context, string, []string) bool {
				prompts++

				return false
			}
			status, served, requests = tc.status, tc.served, 0

			_, err = cache.ListKeys(t.Context(), "user")
			require.Error(t, err)
			_, again := cache.ListKeys(t.Context(), "user")
			require.Equal(t, err, again, "second call of the same run")
			assert.Equal(t, 1, requests, "requests in one run")
			assert.Equal(t, tc.prompts, prompts, "prompts in one run")

			cache.Refresh()
			_, err = cache.ListKeys(t.Context(), "user")
			require.Error(t, err)
			assert.Equal(t, 2, requests, "requests after Refresh")
		})
	}
}

func TestGitHubUserValidationAndHardening(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tempDir)

	validKey := testED25519AuthorizedKey(t)

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect.keys":
			http.Redirect(w, r, "http://example.invalid/evil.keys", http.StatusFound)
		case "/oversized.keys":
			w.WriteHeader(http.StatusOK)
			line := validKey + "\n"
			for total := 0; total <= maxGitHubKeysResponseSize+len(line); total += len(line) {
				_, _ = w.Write([]byte(line))
			}
		case "/longline.keys":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ssh-ed25519 " + strings.Repeat("A", 100*1024) + "\n"))
		case "/html.keys":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>not a key</body></html>\n"))
		case "/slow.keys":
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(validKey + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	oURL := baseURL
	baseURL = mockServer.URL
	defer func() {
		baseURL = oURL
	}()

	c, err := New()
	require.NoError(t, err)

	t.Run("rejects path query fragment and malformed usernames", func(t *testing.T) {
		badUsers := []string{
			"",
			"../attacker",
			"alice/../attacker",
			"a/b/raw/main/k#",
			"alice?q=1",
			"alice#frag",
			"-leadinghyphen",
			"trailinghyphen-",
			"double--hyphen",
			"space user",
			strings.Repeat("a", 40),
		}
		for _, u := range badUsers {
			keys, err := c.ListKeys(t.Context(), u)
			require.Error(t, err, "username %q must be rejected", u)
			assert.Nil(t, keys)
		}
	})

	t.Run("rejects HTTP redirects", func(t *testing.T) {
		keys, err := c.ListKeys(t.Context(), "redirect")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "redirects are not allowed")
		assert.Nil(t, keys)
	})

	t.Run("rejects oversized responses", func(t *testing.T) {
		keys, err := c.ListKeys(t.Context(), "oversized")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")
		assert.Nil(t, keys)
	})

	t.Run("checks scanner errors on oversized lines", func(t *testing.T) {
		keys, err := c.ListKeys(t.Context(), "longline")
		require.Error(t, err)
		assert.Nil(t, keys)
	})

	t.Run("rejects non-SSH content", func(t *testing.T) {
		keys, err := c.ListKeys(t.Context(), "html")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid SSH key")
		assert.Nil(t, keys)
	})

	t.Run("honors c.Timeout", func(t *testing.T) {
		cShort, err := New()
		require.NoError(t, err)
		cShort.Timeout = 30 * time.Millisecond
		keys, err := cShort.fetchKeys(t.Context(), "slow")
		require.Error(t, err)
		assert.Nil(t, keys)
	})
}
