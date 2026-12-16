package zsh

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

func TestZshCompletionUsesCompadd(t *testing.T) {
	app := &cli.Command{
		Name: "gopass",
		Commands: []*cli.Command{
			{Name: "show"},
			{Name: "list", Aliases: []string{"ls"}},
		},
	}

	script, err := GetCompletion(app)
	require.NoError(t, err)
	assert.NotContains(t, script, "_values")
	assert.Contains(t, script, "compadd -a -- passwords")
	assert.Contains(t, script, "compadd -a -- keys")
	assert.Contains(t, script, `_describe -t folders "folders" folders -qS /`)
}

func TestZshCompletionAdversarial(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skipf("zsh unavailable: %v", err)
	}

	if err := exec.Command(zsh, "-f", "-c", "zmodload zsh/zpty").Run(); err != nil {
		t.Skipf("zsh/zpty unavailable: %v", err)
	}

	app := &cli.Command{
		Name: "gopass",
		Commands: []*cli.Command{
			{Name: "show"},
			{Name: "list", Aliases: []string{"ls"}},
		},
	}
	compScript, err := GetCompletion(app)
	require.NoError(t, err)

	dir := t.TempDir()
	marker := filepath.Join(dir, "executed")
	resultsFile := filepath.Join(dir, "results.txt")

	entries := []string{
		"bad:msg:{touch " + marker + "}",
		"sub$(touch " + marker + ")",
		"bt`touch " + marker + "`",
		"foo bar",
		"websites:github",
		"semi;touch " + marker,
		"-leading",
	}
	entriesFile := filepath.Join(dir, "entries.txt")
	require.NoError(t, os.WriteFile(entriesFile, []byte(strings.Join(entries, "\n")+"\n"), 0o600))

	mockGopass := filepath.Join(dir, "gopass")
	mockSrc := "#!/bin/sh\ncat '" + entriesFile + "'\n"
	require.NoError(t, os.WriteFile(mockGopass, []byte(mockSrc), 0o700))

	compFile := filepath.Join(dir, "_gopass")
	require.NoError(t, os.WriteFile(compFile, []byte(compScript), 0o600))

	setupFile := filepath.Join(dir, "setup.zsh")
	setupSrc := "setopt NO_BEEP\n" +
		"export PATH='" + dir + "':\"$PATH\"\n" +
		"autoload -Uz compinit\n" +
		"compinit -D\n" +
		"source '" + compFile + "'\n" +
		"zle-dump-buffer() {\n" +
		"  print -r -- \"$BUFFER\" >> '" + resultsFile + "'\n" +
		"  BUFFER=\"\"\n" +
		"  print -r -- \"STEP_DONE\" >/dev/tty\n" +
		"  zle send-break\n" +
		"}\n" +
		"zle -N zle-dump-buffer\n" +
		"bindkey '^O' zle-dump-buffer\n" +
		"PROMPT='ZSH_PROMPT_READY> '\n"
	require.NoError(t, os.WriteFile(setupFile, []byte(setupSrc), 0o600))

	driver := `zmodload zsh/zpty
zpty gopasszsh "ZDOTDIR=` + dir + ` ` + zsh + ` -f -i"
zpty -w gopasszsh "source ` + setupFile + ` && echo SETUP_COMPLETE"
zpty -r gopasszsh out "*SETUP_COMPLETE*"

for prefix in "gopass show bad" "gopass show sub" "gopass show bt" "gopass show semi" "gopass show foo" "gopass list web" "gopass list bad"; do
  zpty -w -n gopasszsh "${prefix}"$'\t\x0f'
  zpty -r gopasszsh out "*STEP_DONE*"
done

zpty -d gopasszsh
`

	cmd := exec.Command(zsh, "-f", "-c", driver)
	outBytes, err := cmd.CombinedOutput()
	require.NoError(t, err, "zsh zpty driver failed: %s", string(outBytes))

	_, statErr := os.Stat(marker)
	require.ErrorIs(t, statErr, os.ErrNotExist, "zsh completion must not execute commands")

	gotBytes, err := os.ReadFile(resultsFile)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimRight(string(gotBytes), "\n"), "\n")
	require.Len(t, lines, 7, "got buffers: %q", string(gotBytes))

	assert.Equal(t, `gopass show bad:msg:\{touch\ `+marker+`\} `, lines[0])
	assert.Equal(t, `gopass show sub\$\(touch\ `+marker+`\) `, lines[1])
	assert.Equal(t, "gopass show bt\\`touch\\ "+marker+"\\` ", lines[2])
	assert.Equal(t, `gopass show semi\;touch\ `+marker+` `, lines[3])
	assert.Equal(t, `gopass show foo\ bar `, lines[4])
	assert.Equal(t, `gopass list websites:github/`, lines[5])
	assert.Equal(t, `gopass list bad:msg:\{touch\ `+marker+`\}/`, lines[6])
}
