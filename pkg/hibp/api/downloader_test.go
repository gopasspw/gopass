package api

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadBoundedWorkersAndPermissions(t *testing.T) { //nolint:paralleltest
	origURL := URL
	origClient := httpClient
	origChunks := numChunks
	t.Cleanup(func() {
		URL = origURL
		httpClient = origClient
		numChunks = origChunks
	})

	const testChunks = 32
	numChunks = testChunks
	maxWorkers := max(runtime.NumCPU()*4, 1)

	var inFlight atomic.Int32
	var peakInFlight atomic.Int32
	var reqCount atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := peakInFlight.Load()
			if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		reqCount.Add(1)
		assert.Equal(t, "true", r.Header.Get("Add-Padding"))

		suffix := strings.Repeat("A", 35)
		fmt.Fprintf(w, "%s:3\r\n", suffix)
	}))
	defer ts.Close()

	URL = ts.URL
	httpClient = newHTTPClient(nil)

	td := t.TempDir()
	outPath := filepath.Join(td, "hibp.txt.gz")
	ctx := ctxutil.WithHidden(t.Context(), true)

	require.NoError(t, Download(ctx, outPath, true))
	assert.Equal(t, int32(testChunks), reqCount.Load())
	assert.LessOrEqual(t, int(peakInFlight.Load()), maxWorkers)

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(outPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

		di, err := os.Stat(filepath.Join(td, ".hibp-dl"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())
	}

	// Verify assembled gzip output contains all testChunks entries.
	fh, err := os.Open(outPath)
	require.NoError(t, err)
	defer func() { _ = fh.Close() }()

	gzr, err := gzip.NewReader(fh)
	require.NoError(t, err)
	defer func() { _ = gzr.Close() }()

	data, err := io.ReadAll(gzr)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	assert.Len(t, lines, testChunks)
}

func TestDownloadPropagatesChunkFailure(t *testing.T) { //nolint:paralleltest
	origURL := URL
	origClient := httpClient
	origChunks := numChunks
	t.Cleanup(func() {
		URL = origURL
		httpClient = origClient
		numChunks = origChunks
	})

	numChunks = 16
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/00005") {
			http.Error(w, "bad request", http.StatusBadRequest)

			return
		}
		fmt.Fprintf(w, "%s:1\r\n", strings.Repeat("B", 35))
	}))
	defer ts.Close()

	URL = ts.URL
	httpClient = newHTTPClient(nil)

	outPath := filepath.Join(t.TempDir(), "should-not-exist.txt.gz")
	ctx := ctxutil.WithHidden(t.Context(), true)

	err := Download(ctx, outPath, false)
	require.Error(t, err)
	assert.NoFileExists(t, outPath)
}

func TestCopyChunkRejectsGzipBombAndSymlink(t *testing.T) { //nolint:paralleltest
	origCap := maxChunkBytes
	t.Cleanup(func() {
		maxChunkBytes = origCap
	})
	maxChunkBytes = 512

	td := t.TempDir()
	bombPath := filepath.Join(td, "00000.gz")

	fh, err := os.OpenFile(bombPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	gzw := gzip.NewWriter(fh)
	_, err = gzw.Write(bytes.Repeat([]byte("A"), 4096))
	require.NoError(t, err)
	require.NoError(t, gzw.Close())
	require.NoError(t, fh.Close())

	var dst bytes.Buffer
	err = copyChunk(&dst, bombPath)
	require.ErrorIs(t, err, errChunkTooLarge)

	if runtime.GOOS != "windows" {
		link := filepath.Join(td, "00001.gz")
		require.NoError(t, os.Symlink(bombPath, link))
		err = copyChunk(&dst, link)
		require.Error(t, err)
	}
}
