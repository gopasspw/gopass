package ghssh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListKeys(t *testing.T) {
	// Set GOPASS_HOMEDIR to a temp directory
	tempDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tempDir)

	// Mock HTTP server
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/validuser.keys" {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("ssh-rsa AAAAB3Nza... validuser@github\n")) //nolint:errcheck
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
		assert.Len(t, keys, 1)
		assert.Equal(t, "ssh-rsa AAAAB3Nza... validuser@github", keys[0])
	})

	t.Run("invalid user", func(t *testing.T) {
		keys, err := cache.ListKeys(t.Context(), "invaliduser")
		require.Error(t, err)
		assert.Nil(t, keys)
	})
}

func TestFetchKeys(t *testing.T) {
	// Set GOPASS_HOMEDIR to a temp directory
	tempDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tempDir)

	// Mock HTTP server
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/validuser.keys" {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("ssh-rsa AAAAB3Nza... validuser@github\n")) //nolint:errcheck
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
		assert.Len(t, keys, 1)
		assert.Equal(t, "ssh-rsa AAAAB3Nza... validuser@github", keys[0])
	})

	t.Run("invalid user", func(t *testing.T) {
		keys, err := cache.fetchKeys(t.Context(), "invaliduser")
		require.Error(t, err)
		assert.Nil(t, keys)
	})
}

func TestListKeysRejectsInvalidNames(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	requests := 0
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Write([]byte("ssh-ed25519 AAAA valid\n")) //nolint:errcheck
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
	assert.Equal(t, []string{"ssh-ed25519 AAAA valid"}, keys)
}

func TestListKeysKeepsAcceptedKeys(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	served := "ssh-ed25519 AAAA first\n"
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(served)) //nolint:errcheck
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

	assert.Equal(t, []string{"ssh-ed25519 AAAA first"}, list(), "first use")

	served = "ssh-ed25519 AAAA first\nssh-ed25519 AAAA second\n"
	assert.Equal(t, []string{"ssh-ed25519 AAAA first"}, list(), "added key, no Confirm")

	var asked []string
	cache.Confirm = func(_ context.Context, _ string, added []string) bool {
		asked = added

		return false
	}
	assert.Equal(t, []string{"ssh-ed25519 AAAA first"}, list(), "added key, declined")
	assert.Equal(t, []string{"ssh-ed25519 AAAA second"}, asked)

	served = "ssh-ed25519 AAAA other\n"
	_ = cache.disk.Remove("user")
	keys, err := cache.ListKeys(t.Context(), "user")
	require.Error(t, err, "replaced key, declined")
	assert.Empty(t, keys, "replaced key, declined")

	// the next run
	cache, err = New()
	require.NoError(t, err)
	cache.Confirm = func(context.Context, string, []string) bool { return true }
	assert.Equal(t, []string{"ssh-ed25519 AAAA other"}, list(), "replaced key, accepted")

	served = "ssh-ed25519 AAAA other\nssh-ed25519 AAAA third\n"
	cache.Confirm = nil
	assert.Equal(t, []string{"ssh-ed25519 AAAA other"}, list(), "accepted keys were stored")
}

func TestListKeysAsksAgainAfterDecline(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	const first, second = "ssh-ed25519 AAAA first", "ssh-ed25519 AAAA second"

	served, requests := first+"\n", 0
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Write([]byte(served)) //nolint:errcheck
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

	const first, second, third = "ssh-ed25519 AAAA first", "ssh-ed25519 AAAA second", "ssh-ed25519 AAAA third"

	served, status, requests := first+"\n"+second+"\n", http.StatusOK, 0
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(status)
		w.Write([]byte(served)) //nolint:errcheck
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
	const first, second = "ssh-ed25519 AAAA first", "ssh-ed25519 AAAA second"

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
				w.Write([]byte(served)) //nolint:errcheck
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
