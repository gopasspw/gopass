package api

import (
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Example() { //nolint:testableexamples
	matches, err := Lookup("sha1sum of secret")
	if err != nil {
		panic(err)
	}
	fmt.Printf("Number of matches: %d", matches)
}

func TestLookup(t *testing.T) { //nolint:paralleltest
	match := "match"
	noMatch := "no match"
	matchSum := sha1sum(match)
	var matchCount uint64 = 324567

	reqCnt := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCnt++
		if reqCnt < 2 {
			http.Error(w, "fake error", http.StatusInternalServerError)

			return
		}
		if strings.TrimPrefix(r.URL.String(), "/range/") == matchSum[:5] {
			fmt.Fprintf(w, "%s", matchSum[5:10]+":1\r\n")         // invalid
			fmt.Fprintf(w, "%s", matchSum[5:39]+":3234879\r\n")   // invalid
			fmt.Fprintf(w, "%s", matchSum[5:]+":\r\n")            // invalid
			fmt.Fprintf(w, "%s", matchSum[5:]+"\r\n")             // invalid
			fmt.Fprintf(w, "%s:%d\r\n", matchSum[5:], matchCount) // valid

			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()
	URL = ts.URL

	// test with one entry
	count, err := Lookup(matchSum)
	require.NoError(t, err)
	assert.Equal(t, matchCount, count)

	// add another one
	count, err = Lookup(sha1sum(noMatch))
	require.NoError(t, err)
	assert.Equal(t, uint64(0), count)

	// invalid input
	count, err = Lookup("")
	require.Error(t, err)
	assert.Equal(t, uint64(0), count)
}

func TestLookupCR(t *testing.T) { //nolint:paralleltest
	match := "match"
	noMatch := "no match"
	matchSum := sha1sum(match)
	var matchCount uint64 = 324567

	reqCnt := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCnt++
		if reqCnt < 2 {
			http.Error(w, "fake error", http.StatusInternalServerError)

			return
		}
		if strings.TrimPrefix(r.URL.String(), "/range/") == matchSum[:5] {
			fmt.Fprintf(w, "%s", matchSum[5:10]+":1\n")         // invalid
			fmt.Fprintf(w, "%s", matchSum[5:39]+":3234879\n")   // invalid
			fmt.Fprintf(w, "%s", matchSum[5:]+":\n")            // invalid
			fmt.Fprintf(w, "%s", matchSum[5:]+"\n")             // invalid
			fmt.Fprintf(w, "%s:%d\n", matchSum[5:], matchCount) // valid

			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()
	URL = ts.URL

	// test with one entry
	count, err := Lookup(matchSum)
	require.NoError(t, err)
	assert.Equal(t, matchCount, count)

	// add another one
	count, err = Lookup(sha1sum(noMatch))
	require.NoError(t, err)
	assert.Equal(t, uint64(0), count)
}

func sha1sum(data string) string {
	h := sha1.New()
	_, _ = h.Write([]byte(data))

	return fmt.Sprintf("%X", h.Sum(nil))
}

func TestLookupHardening(t *testing.T) { //nolint:paralleltest
	origURL := URL
	origClient := httpClient
	t.Cleanup(func() {
		URL = origURL
		httpClient = origClient
	})

	t.Run("rejects non-hex 40-char shasum", func(t *testing.T) {
		for _, bad := range []string{
			"../x/01234567890123456789012345678901234",
			"?a=b&01234567890123456789012345678901234",
			"ZZZZZ01234567890123456789012345678901234",
			"short",
		} {
			_, err := Lookup(bad)
			require.Error(t, err, "expected invalid shasum error for %q", bad)
		}
	})

	t.Run("sends Add-Padding header and does not leak hash or body to debug log", func(t *testing.T) {
		logFile := filepath.Join(t.TempDir(), "hibp-debug.log")
		t.Setenv("GOPASS_DEBUG_LOG", logFile)
		t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
		t.Setenv("GOPASS_DEBUG_VERBOSE", "3")
		require.True(t, debug.Reinit())
		t.Cleanup(func() {
			debug.Reinit()
		})

		sum := sha1sum("super-secret-password-for-hibp-test")
		var gotPadding string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPadding = r.Header.Get("Add-Padding")
			fmt.Fprintf(w, "%s:7\r\n", sum[5:])
		}))
		defer ts.Close()

		URL = ts.URL
		httpClient = newHTTPClient(nil)

		cnt, err := Lookup(sum)
		require.NoError(t, err)
		assert.Equal(t, uint64(7), cnt)
		assert.Equal(t, "true", gotPadding)

		logData, err := os.ReadFile(logFile)
		require.NoError(t, err)
		assert.NotContains(t, string(logData), sum, "debug log leaked full unsalted SHA-1 hash")
		assert.NotContains(t, string(logData), sum[5:], "debug log leaked HIBP range response body")
	})

	t.Run("does not retry on 4xx and omits raw body from error", func(t *testing.T) {
		var attempts atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			http.Error(w, "SENSITIVE_UPSTREAM_BODY", http.StatusBadRequest)
		}))
		defer ts.Close()

		URL = ts.URL
		httpClient = newHTTPClient(nil)

		_, err := Lookup(sha1sum("client-error"))
		require.Error(t, err)
		assert.Equal(t, int32(1), attempts.Load(), "4xx response must not be retried")
		assert.NotContains(t, err.Error(), "SENSITIVE_UPSTREAM_BODY")
	})

	t.Run("rejects oversized response body", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("A", maxRangeBytes+1024)))
		}))
		defer ts.Close()

		URL = ts.URL
		httpClient = newHTTPClient(nil)

		_, err := Lookup(sha1sum("oversized"))
		require.ErrorIs(t, err, errResponseTooLarge)
	})

	t.Run("blocks HTTPS to HTTP downgrade redirect", func(t *testing.T) {
		httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("should-not-be-reached"))
		}))
		defer httpTarget.Close()

		tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, httpTarget.URL+r.URL.Path, http.StatusFound)
		}))
		defer tlsServer.Close()

		URL = tlsServer.URL
		tr, ok := tlsServer.Client().Transport.(*http.Transport)
		require.True(t, ok)
		httpClient = newHTTPClient(tr)

		_, err := Lookup(sha1sum("downgrade"))
		require.ErrorIs(t, err, errRedirectBlocked)
	})

	t.Run("blocks cross-host redirect", func(t *testing.T) {
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("other-host"))
		}))
		defer other.Close()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
		}))
		defer ts.Close()

		URL = ts.URL
		httpClient = newHTTPClient(nil)

		_, err := Lookup(sha1sum("cross-host"))
		require.ErrorIs(t, err, errRedirectBlocked)
	})
}
