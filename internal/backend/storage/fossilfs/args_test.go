package fossilfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFileArguments verifies that a file name is never passed to fossil in a
// form it parses as an option.
func TestFileArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub fossil program is a shell script")
	}

	bin := t.TempDir()
	log := filepath.Join(bin, "args")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + log + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "fossil"), []byte(stub), 0o755))
	t.Setenv("PATH", bin)

	// The store keeps the resolved root; on macOS the temp dir is behind a link.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, CheckoutMarker), nil, 0o600))
	f, err := New(dir)
	require.NoError(t, err)

	ctx := t.Context()
	require.NoError(t, f.Add(ctx, "--reset", filepath.Join(dir, "plain.gpg"), "-R"))
	_, err = f.Revisions(ctx, "--chdir=x.gpg")
	require.NoError(t, err)
	_, err = f.GetRevision(ctx, "--errorlog=x.gpg", "tip")
	require.NoError(t, err)

	got, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"add", "--force", "--dotfiles", "./--reset", "plain.gpg", "./-R",
		"finfo", "-W", "0", "./--chdir=x.gpg",
		"cat", "-r", "tip", "./--errorlog=x.gpg",
	}, strings.Fields(string(got)))
}
