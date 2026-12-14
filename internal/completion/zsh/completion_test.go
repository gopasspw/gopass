package zsh

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

type unknownFlag struct{}

func (u *unknownFlag) String() string {
	return ""
}

func (u *unknownFlag) Get() any {
	return nil
}

func (u *unknownFlag) PreParse() error {
	return nil
}

func (u *unknownFlag) PostParse() error {
	return nil
}

func (u *unknownFlag) Set(string, string) error {
	return nil
}

func (u *unknownFlag) GetName() string {
	return ""
}

func (u *unknownFlag) IsSet() bool {
	return true
}

func (u *unknownFlag) Names() []string {
	return []string{}
}

func TestFormatFlag(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		usage string
		out   string
	}{
		{"print, p", "Print", "--print[Print]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.out, formatFlag(tc.name, tc.usage))
		})
	}
}

func TestGetCompletion(t *testing.T) {
	t.Parallel()

	app := &cli.Command{Name: "zsh.test"}
	sv, err := GetCompletion(app)
	require.NoError(t, err)
	assert.Contains(t, sv, "#compdef zsh.test")

	zshTemplate = "{{.unexported}}"
	sv, err = GetCompletion(app)
	require.Error(t, err)
	assert.Contains(t, sv, "")

	zshTemplate = "{{}}"
	sv, err = GetCompletion(app)
	require.Error(t, err)
	assert.Contains(t, sv, "")
}

// The passwords must reach compadd as plain candidates, one per name.
func TestCompletePasswordsCandidates(t *testing.T) { //nolint:paralleltest // TestGetCompletion replaces zshTemplate.
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skipf("zsh unavailable: %v", err)
	}

	comp, err := GetCompletion(&cli.Command{Name: "gopass"})
	require.NoError(t, err)

	names := "x:msg:{touch marker}\na[1-2]b\nweb/git hub\nback\\slash\n"
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "names"), []byte(names), 0o600))

	script := `compdef() { }
_arguments() { }
_wanted() { shift 3; print -rl -- "$@" "${passwords[@]}" }
gopass() { cat names }
` + comp + `
_gopass_complete_passwords
`
	cmd := exec.Command(zsh, "-f", "-c", script)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	assert.Equal(t, "compadd\n-a\npasswords\n"+names, string(output))
	assert.NoFileExists(t, filepath.Join(dir, "marker"))
}

func TestFormatflagFunc(t *testing.T) {
	t.Parallel()

	ff := formatFlagFunc()
	for _, flag := range []cli.Flag{
		&cli.BoolFlag{Name: "foo", Usage: "bar"},
		&cli.Float64Flag{Name: "foo", Usage: "bar"},
		&cli.GenericFlag{Name: "foo", Usage: "bar"},
		&cli.Int64Flag{Name: "foo", Usage: "bar"},
		&cli.Int64SliceFlag{Name: "foo", Usage: "bar"},
		&cli.IntFlag{Name: "foo", Usage: "bar"},
		&cli.IntSliceFlag{Name: "foo", Usage: "bar"},
		&cli.StringFlag{Name: "foo", Usage: "bar"},
		&cli.StringSliceFlag{Name: "foo", Usage: "bar"},
		&cli.Uint64Flag{Name: "foo", Usage: "bar"},
		&cli.UintFlag{Name: "foo", Usage: "bar"},
	} {
		sv, err := ff(flag)
		require.NoError(t, err)
		assert.Equal(t, "--foo[bar]", sv)
	}

	sv, err := ff(&unknownFlag{})
	require.Error(t, err)
	assert.Empty(t, sv)
}
