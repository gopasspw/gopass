package fossilfs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFossilRejectsOptionInjectionAndEmptyConfigGetNoPanic(t *testing.T) {
	ctx := config.NewContextInMemory()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CheckoutMarker), []byte("marker"), 0o600))

	f := &Fossil{fs: fs.New(dir)}

	// Leading-dash non-path arguments must be rejected prior to executing fossil.
	_, err := Clone(ctx, "--args=/etc/passwd", filepath.Join(t.TempDir(), "dst"))
	require.Error(t, err)
	_, err = Clone(ctx, "repo.fossil", "--workdir=/tmp/evil")
	require.Error(t, err)
	_, err = Init(ctx, "--flag", "", "")
	require.Error(t, err)
	require.Error(t, f.AddRemote(ctx, "--flag", "https://example.com/repo"))
	require.Error(t, f.AddRemote(ctx, "origin", "--ssh-command=evil"))
	require.Error(t, f.RemoveRemote(ctx, "--flag"))
	_, err = f.GetRevision(ctx, "secret.gpg", "--args=/etc/passwd")
	require.Error(t, err)
	require.Error(t, f.ConfigSet(ctx, "--flag", "val"))
	_, err = f.ConfigGet(ctx, "--flag")
	require.Error(t, err)

	if runtime.GOOS == "windows" {
		return
	}

	// Stub fossil binary returning empty output for settings and EXTRA for status.
	binDir := t.TempDir()
	stub := filepath.Join(binDir, "fossil")
	script := `#!/bin/sh
if [ "$1" = "status" ]; then
  echo "EXTRA untracked.gpg"
  echo "ADDED staged.gpg"
  exit 0
fi
exit 0
`
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// ConfigGet on empty output must not panic.
	val, err := f.ConfigGet(ctx, "autosync")
	require.NoError(t, err)
	assert.Empty(t, val)

	// status.go must record EXTRA entries in Extra, not Added.
	st, err := f.getStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.Extra.Contains("untracked.gpg"), "EXTRA entries must populate s.Extra")
	assert.False(t, st.Added.Contains("untracked.gpg"), "EXTRA entries must not populate s.Added")
	assert.True(t, st.Added.Contains("staged.gpg"))
}
