package jjfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFileArguments verifies that file names follow a "--", so jj never
// parses them as options.
func TestFileArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub jj program is a shell script")
	}

	bin := t.TempDir()
	log := filepath.Join(bin, "args")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + log + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "jj"), []byte(stub), 0o755))
	t.Setenv("PATH", bin)

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, ".jj"), 0o700))
	j, err := New(dir)
	require.NoError(t, err)

	ctx := t.Context()
	require.NoError(t, j.Add(ctx, "--config-file=x.gpg"))
	_, err = j.GetRevision(ctx, "--config-file=x.gpg", "@")
	require.NoError(t, err)

	got, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"git", "add", "--", "--config-file=x.gpg",
		"show", "--revision", "@", "--", "--config-file=x.gpg",
	}, strings.Fields(string(got)))
}
