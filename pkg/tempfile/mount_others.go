//go:build !linux && !darwin && !windows

package tempfile

import (
	"context"

	"github.com/gopasspw/gopass/pkg/debug"
)

var shmDir = ""

// tempdirBase returns a temporary directory suitable for sensitive data.
// Platforms without a dedicated RAM-backed backend fall back to os.TempDir().
func tempdirBase() string {
	return ""
}

func (t *File) mount(context.Context) error {
	_ = t.dev // to trick megacheck
	debug.Log("using disk-backed temporary directory %s (no RAM-backed tempdir support on this platform)", t.dir)

	return nil
}

func (t *File) unmount(context.Context) error {
	return nil
}
