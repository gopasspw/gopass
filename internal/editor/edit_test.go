package editor

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEdit(t *testing.T) {
	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	_, err := Invoke(ctx, "true", []byte{})
	require.Error(t, err)
	buf.Reset()
}

func TestPathConfig(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")
	t.Setenv("EDITOR", "env-editor")

	_ = config.New()
	cfg := config.New()

	subDir := t.TempDir()
	require.NoError(t, cfg.SetMountPath("sub", subDir))
	require.NoError(t, os.MkdirAll(cfg.Path(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Path(), "config.worktree"), []byte("[edit]\n\teditor = worktree-editor\n"), 0o600))

	cfg = config.New()
	require.NoError(t, cfg.Set("<root>", "edit.editor", "local-editor"))
	require.NoError(t, cfg.Set("sub", "edit.editor", "sub-editor"))

	ctx := cfg.WithConfig(t.Context())
	assert.Equal(t, "env-editor", Path(ctx, nil))
	assert.Equal(t, "env-editor", Path(config.WithMount(ctx, "sub"), nil))

	require.NoError(t, cfg.Set("", "edit.editor", "user-editor"))
	assert.Equal(t, "user-editor", Path(ctx, nil))
	assert.Equal(t, "user-editor", Path(config.WithMount(ctx, "sub"), nil))

	require.NoError(t, cfg.SetEnv("edit.editor", "override-editor"))
	assert.Equal(t, "override-editor", Path(ctx, nil))
}
