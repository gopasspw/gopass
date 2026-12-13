package updater

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gopasspw/gopass/pkg/debug"
)

// IsUpdateable returns an error if this binary is not updateable.
func IsUpdateable(ctx context.Context) error {
	return isUpdateable(ctx, executable, canWrite)
}

//nolint:goerr113
func isUpdateable(ctx context.Context, getExecutable func(context.Context) (string, error), checkWrite func(string) error) error {
	fn, err := getExecutable(ctx)
	if err != nil {
		return err
	}

	debug.Log("File: %s", fn)
	// check if this is a test binary
	if strings.HasSuffix(filepath.Base(fn), ".test") {
		return nil
	}

	// check if we want to force updateability
	if uf := os.Getenv("GOPASS_FORCE_UPDATE"); uf != "" {
		debug.Log("updateable due to force flag")

		return nil
	}

	// check if file is in GOPATH
	if gp := os.Getenv("GOPATH"); gp != "" {
		for _, dir := range filepath.SplitList(gp) {
			if dir == "" {
				continue
			}

			if isPathWithin(dir, fn) {
				return fmt.Errorf("use go get -u to update binary in GOPATH")
			}
		}
	}

	// check file
	fi, err := os.Stat(fn)
	if err != nil {
		return err //nolint:wrapcheck
	}

	if !fi.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}

	if err := checkWrite(fn); err != nil {
		return fmt.Errorf("cannot write %q: %w", fn, err)
	}

	// no need to check the directory since we'll be writing to the destination file directly
	return nil
}

//nolint:wrapcheck
var executable = func(ctx context.Context) (string, error) {
	path, err := os.Executable()
	if err != nil {
		return path, err
	}
	path, err = filepath.EvalSymlinks(path)

	return path, err
}

func isPathWithin(base, target string) bool {
	base = filepath.Clean(base)
	target = filepath.Clean(target)

	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}

	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}

	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}

	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
