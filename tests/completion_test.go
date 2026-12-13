package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping test on windows.")
	}

	ts := newTester(t)
	defer ts.teardown()

	t.Run("completion help", func(t *testing.T) {
		out, err := ts.run("completion")
		require.NoError(t, err)
		assert.Contains(t, out, "Source for auto completion in bash")
		assert.Contains(t, out, "Source for auto completion in zsh")
	})

	t.Run("bash completion", func(t *testing.T) {
		shipped, err := os.ReadFile(filepath.Join("..", "bash.completion"))
		require.NoError(t, err)

		out, err := ts.run("completion bash")
		require.NoError(t, err)
		assert.Equal(t, strings.TrimSuffix(string(shipped), "\n"), out)
	})

	t.Run("bash completion in zsh", func(t *testing.T) {
		zsh, err := exec.LookPath("zsh")
		if err != nil {
			t.Skip("zsh not found")
		}

		out, err := ts.run("completion bash")
		require.NoError(t, err)

		script := filepath.Join(t.TempDir(), "gopass.bash")
		require.NoError(t, os.WriteFile(script, []byte(out), 0o600))

		// In zsh "declare -F name" succeeds even if no such function exists.
		got, err := exec.Command(zsh, "-f", "-c", `complete() { :; }; . "$1"; __gopass_init_completion`, "zsh", script).CombinedOutput()
		require.NoError(t, err, string(got))
	})

	t.Run("zsh completion", func(t *testing.T) {
		out, err := ts.run("completion zsh")
		require.NoError(t, err)
		assert.Contains(t, out, "compdef gopass")
	})

	t.Run("fish completion", func(t *testing.T) {
		out, err := ts.run("completion fish")
		require.NoError(t, err)
		assert.Contains(t, out, "complete")
	})
}
