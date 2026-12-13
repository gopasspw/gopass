package api

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadChunk(t *testing.T) { //nolint:paralleltest // sets the shared URL.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/range/00000" {
			http.NotFound(w, r)

			return
		}
		_, _ = io.WriteString(w, "0018A45C4D1DEF81644B54AB7F969B88D65:3\r\n")
	}))
	t.Cleanup(ts.Close)

	oldURL := URL
	URL = ts.URL
	t.Cleanup(func() { URL = oldURL })

	const (
		downloaded = "000000018A45C4D1DEF81644B54AB7F969B88D65:3\n"
		existing   = "00000FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF:1\n"
	)

	for _, tc := range []struct {
		name     string
		existing bool
		keep     bool
		want     string
	}{
		{name: "new chunk", want: downloaded},
		{name: "new chunk, keep", keep: true, want: downloaded},
		{name: "existing chunk is replaced", existing: true, want: downloaded},
		{name: "existing chunk is kept", existing: true, keep: true, want: existing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := filepath.Join(t.TempDir(), "00000.gz")
			if tc.existing {
				buf := &bytes.Buffer{}
				gzw := gzip.NewWriter(buf)
				_, err := io.WriteString(gzw, existing)
				require.NoError(t, err)
				require.NoError(t, gzw.Close())
				require.NoError(t, os.WriteFile(fn, buf.Bytes(), 0o644))
			}

			require.NoError(t, downloadChunk(0, filepath.Dir(fn), tc.keep))

			fh, err := os.Open(fn)
			require.NoError(t, err)
			defer fh.Close() //nolint:errcheck

			gzr, err := gzip.NewReader(fh)
			require.NoError(t, err)

			got, err := io.ReadAll(gzr)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got), "chunk after downloadChunk(0, dir, %t)", tc.keep)
		})
	}
}
