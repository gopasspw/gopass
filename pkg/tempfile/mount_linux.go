//go:build linux

package tempfile

import (
	"context"
	"os"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"golang.org/x/sys/unix"
)

var shmDir = "/dev/shm"

// tempdirBase returns a temporary directory suitable for sensitive data. It
// verifies /dev/shm is a writable tmpfs mount; if not, it returns an empty
// string so os.MkdirTemp falls back to os.TempDir().
func tempdirBase() string {
	fi, err := os.Stat(shmDir)
	if err != nil || !fi.IsDir() {
		return ""
	}

	if err := unix.Access(shmDir, unix.W_OK); err != nil {
		return ""
	}

	var st unix.Statfs_t
	if err := unix.Statfs(shmDir, &st); err != nil {
		debug.Log("failed to statfs %s: %s", shmDir, err)

		return ""
	}

	if st.Type != unix.TMPFS_MAGIC {
		debug.Log("%s is not tmpfs (magic=0x%x), falling back to default tempdir", shmDir, st.Type)

		return ""
	}

	return shmDir
}

func (t *File) mount(ctx context.Context) error {
	if !t.ramBacked {
		debug.Log("falling back to disk-backed tempdir %s (%s is not a writable tmpfs)", t.dir, shmDir)
		out.Warningf(ctx, "Warning: %s is not a writable tmpfs; temporary secret files will be stored on disk", shmDir)
	}

	return nil
}

func (t *File) unmount(context.Context) error {
	return nil
}
