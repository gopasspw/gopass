package fish

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestFishCompletionTemplateSafety(t *testing.T) {
	app := &cli.Command{
		Name: "gopass",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "revision", Usage: "Use exact revision or -<N> to select"},
		},
		Commands: []*cli.Command{
			{
				Name:  "completion",
				Usage: "Shell completions",
				Commands: []*cli.Command{
					{
						Name:  "openbsdksh",
						Usage: "Source for auto completion in OpenBSD's ksh",
						Flags: []cli.Flag{
							&cli.BoolFlag{Name: "help, h", Usage: "show help"},
						},
					},
				},
			},
			{Name: "show", Usage: "Show secret"},
			{Name: "list", Aliases: []string{"ls"}, Usage: "List secrets"},
		},
	}

	script, err := GetCompletion(app)
	require.NoError(t, err)

	// text/template must not HTML-escape quotes or angle brackets.
	assert.NotContains(t, script, "&#39;")
	assert.NotContains(t, script, "&lt;")
	assert.NotContains(t, script, "&gt;")
	assert.Contains(t, script, `dirname -- "$i"`)
	assert.Contains(t, script, `OpenBSD\'s ksh`)
	assert.Contains(t, script, `-n '__fish_gopass_uses_command completion openbsdksh' -s h -l help -d 'show help'`)
	assert.Contains(t, script, `-n '__fish_gopass_uses_command completion openbsdksh' -l revision -d 'Use exact revision or -<N> to select'`)
}

func TestFishCompletionAdversarial(t *testing.T) {
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skipf("fish unavailable: %v", err)
	}

	app := &cli.Command{
		Name: "gopass",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "revision", Usage: "Use exact revision or -<N> to select"},
		},
		Commands: []*cli.Command{
			{
				Name:  "completion",
				Usage: "Shell completions",
				Commands: []*cli.Command{
					{
						Name:  "openbsdksh",
						Usage: "Source for auto completion in OpenBSD's ksh",
					},
				},
			},
			{Name: "show", Usage: "Show secret"},
			{Name: "list", Aliases: []string{"ls"}, Usage: "List secrets"},
		},
	}

	script, err := GetCompletion(app)
	require.NoError(t, err)

	dir := t.TempDir()
	marker := filepath.Join(dir, "executed")

	compFile := filepath.Join(dir, "gopass.fish")
	require.NoError(t, os.WriteFile(compFile, []byte(script), 0o600))

	// Validate generated script syntax with fish -n.
	syntaxOut, err := exec.Command(fish, "-n", compFile).CombinedOutput()
	require.NoError(t, err, "fish syntax check failed: %s", string(syntaxOut))

	entries := []string{
		"$(touch " + marker + ")",
		"`touch " + marker + "`",
		"a;touch " + marker,
		"good ol' days",
		`my "bad" pw`,
		`a\b`,
		"-leading/secret",
		"dir/sub/secret",
	}
	entriesFile := filepath.Join(dir, "entries.txt")
	require.NoError(t, os.WriteFile(entriesFile, []byte(strings.Join(entries, "\n")+"\n"), 0o600))

	mockGopass := filepath.Join(dir, "gopass")
	mockSrc := "#!/bin/sh\ncat '" + entriesFile + "'\n"
	require.NoError(t, os.WriteFile(mockGopass, []byte(mockSrc), 0o700))

	driver := `set -gx PATH '` + dir + `' $PATH
source '` + compFile + `'
echo "=== SHOW ==="
complete -C "gopass show "
echo "=== LIST ==="
complete -C "gopass list "
`
	cmd := exec.Command(fish, "--no-config", "-c", driver)
	outBytes, err := cmd.CombinedOutput()
	require.NoError(t, err, "fish driver failed: %s", string(outBytes))

	_, statErr := os.Stat(marker)
	require.ErrorIs(t, statErr, os.ErrNotExist, "fish completion must not execute commands")

	output := string(outBytes)
	assert.Contains(t, output, "good ol' days")
	assert.Contains(t, output, `my "bad" pw`)
	assert.Contains(t, output, `a\b`)
	assert.Contains(t, output, "-leading/secret")
	assert.Contains(t, output, "\n-leading\n")
	assert.Contains(t, output, "\ndir/sub\n")
}
