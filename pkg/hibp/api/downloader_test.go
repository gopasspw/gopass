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

func TestPrepareDir(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dir string)
		wantErr bool
	}{
		{
			name:    "missing directory is created",
			prepare: func(*testing.T, string) {},
		},
		{
			name: "own directory is reused",
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.Mkdir(dir, 0o755))
			},
		},
		{
			name: "file is refused",
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.WriteFile(dir, nil, 0o600))
			},
			wantErr: true,
		},
		{
			name: "link to a directory is refused",
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.Symlink(t.TempDir(), dir))
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "out", ".hibp-dl")
			require.NoError(t, os.Mkdir(filepath.Dir(dir), 0o755))
			tc.prepare(t, dir)

			err := prepareDir(dir)
			if tc.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.DirExists(t, dir)
		})
	}
}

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
		link     bool // the chunk is a link to the file "target"
		keep     bool
		want     string
	}{
		{name: "new chunk", want: downloaded},
		{name: "new chunk, keep", keep: true, want: downloaded},
		{name: "existing chunk is replaced", existing: true, want: downloaded},
		{name: "existing chunk is kept", existing: true, keep: true, want: existing},
		{name: "link is replaced, its target stays untouched", link: true, keep: true, want: downloaded},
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
			target := filepath.Join(filepath.Dir(fn), "target")
			if tc.link {
				require.NoError(t, os.WriteFile(target, []byte("keep me"), 0o600))
				require.NoError(t, os.Symlink(target, fn))
			}

			require.NoError(t, downloadChunk(0, filepath.Dir(fn), tc.keep))

			fi, err := os.Lstat(fn)
			require.NoError(t, err)
			assert.True(t, fi.Mode().IsRegular(), "chunk mode = %s, want a regular file", fi.Mode())
			if tc.link {
				buf, err := os.ReadFile(target)
				require.NoError(t, err)
				assert.Equal(t, "keep me", string(buf), "target of the link")
			}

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
