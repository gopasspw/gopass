//go:build linux

package tempfile

import (
	"bytes"
	"os"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestTempdirBaseRequiresTmpfs(t *testing.T) {
	origShm := shmDir
	origStderr := out.Stderr
	t.Cleanup(func() {
		shmDir = origShm
		out.Stderr = origStderr
	})

	// Check if /dev/shm itself is tmpfs on this host.
	var shmStat unix.Statfs_t
	if err := unix.Statfs("/dev/shm", &shmStat); err == nil && shmStat.Type == unix.TMPFS_MAGIC {
		shmDir = "/dev/shm"
		assert.Equal(t, "/dev/shm", tempdirBase())
	}

	// Pick a writable non-tmpfs directory (use t.TempDir(), or fall back to
	// the working directory if /tmp itself is tmpfs).
	diskDir := t.TempDir()
	var st unix.Statfs_t
	if err := unix.Statfs(diskDir, &st); err == nil && st.Type == unix.TMPFS_MAGIC {
		wd, err := os.Getwd()
		require.NoError(t, err)
		diskDir = wd
		require.NoError(t, unix.Statfs(diskDir, &st))
		if st.Type == unix.TMPFS_MAGIC {
			t.Skip("no non-tmpfs filesystem available in test environment")
		}
	}

	shmDir = diskDir
	assert.Empty(t, tempdirBase(), "non-tmpfs directory must not be treated as RAM-backed")

	var stderr bytes.Buffer
	out.Stderr = &stderr

	ctx := config.NewContextInMemory()
	tf, err := New(ctx, "gp-fallback-")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tf.Remove(ctx))
	}()

	assert.False(t, tf.ramBacked)
	assert.Contains(t, stderr.String(), "not a writable tmpfs")
}
