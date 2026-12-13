//go:build unix

package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrepareDirRefusesSharedDir(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), ".hibp-dl")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o777))

	require.Error(t, prepareDir(dir))
}
