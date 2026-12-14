//go:build unix

package debug

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenLogFile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, fn string)
		wantErr bool
	}{
		{
			name:    "missing file is created",
			prepare: func(*testing.T, string) {},
		},
		{
			name: "existing file is narrowed to the user",
			prepare: func(t *testing.T, fn string) {
				t.Helper()
				require.NoError(t, os.WriteFile(fn, []byte("old\n"), 0o600))
				require.NoError(t, os.Chmod(fn, 0o666))
			},
		},
		{
			name: "symlink is refused",
			prepare: func(t *testing.T, fn string) {
				t.Helper()
				require.NoError(t, os.WriteFile(fn+".target", nil, 0o600))
				require.NoError(t, os.Symlink(fn+".target", fn))
			},
			wantErr: true,
		},
		{
			name: "dangling symlink is refused",
			prepare: func(t *testing.T, fn string) {
				t.Helper()
				require.NoError(t, os.Symlink(fn+".target", fn))
			},
			wantErr: true,
		},
		{
			name: "named pipe is refused",
			prepare: func(t *testing.T, fn string) {
				t.Helper()
				require.NoError(t, syscall.Mkfifo(fn, 0o600))
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fn := filepath.Join(t.TempDir(), "gopass.log")
			tc.prepare(t, fn)

			f, err := openLogFile(fn)
			if tc.wantErr {
				require.Error(t, err)
				buf, _ := os.ReadFile(fn + ".target")
				assert.Empty(t, buf, "openLogFile(%q) wrote through the link", fn)

				return
			}
			require.NoError(t, err)

			_, err = f.WriteString("new\n")
			require.NoError(t, err)
			require.NoError(t, f.Close())

			fi, err := os.Stat(fn)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

			buf, err := os.ReadFile(fn)
			require.NoError(t, err)
			assert.Contains(t, string(buf), "new\n")
		})
	}
}
