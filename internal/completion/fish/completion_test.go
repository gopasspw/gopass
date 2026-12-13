package fish

import (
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
	return false
}

func (u *unknownFlag) Names() []string {
	return nil
}

func TestFormatFlag(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		Name  string
		Usage string
		Typ   string
		Out   string
	}{
		{"print, p", "Print", "short", "p"},
		{"print, p", "Print", "long", "print"},
		{"print, p", "Print", "usage", "Print"},
		{"print", "Print", "short", ""},
		{"", "Print", "long", ""},
		{"print, p", "Print", "foo", ""},
	} {
		t.Run(tc.Name, func(t *testing.T) {
			assert.Equal(t, tc.Out, formatFlag(tc.Name, tc.Usage, tc.Typ))
			t.Parallel()
		})
	}
}

func TestGetCompletion(t *testing.T) {
	originalTemplate := fishTemplate
	t.Cleanup(func() {
		fishTemplate = originalTemplate
	})

	app := &cli.Command{}
	sv, err := GetCompletion(app)
	require.NoError(t, err)
	assert.Contains(t, sv, "#!/usr/bin/env fish")

	fishTemplate = "{{.unexported}}"
	sv, err = GetCompletion(app)
	require.Error(t, err)
	assert.Contains(t, sv, "")

	fishTemplate = "{{}}"
	sv, err = GetCompletion(app)
	require.Error(t, err)
	assert.Contains(t, sv, "")
}

// The secret carrying commands must offer store entries regardless of whether
// they were typed by name or by an alias, and `cat` must offer them as well.
func TestGetCompletionSecretArguments(t *testing.T) {
	t.Parallel()

	app := &cli.Command{
		Name: "gopass",
		Commands: []*cli.Command{
			{Name: "copy", Aliases: []string{"cp"}},
			{Name: "move", Aliases: []string{"mv"}},
			{Name: "delete", Aliases: []string{"remove", "rm"}},
			{Name: "edit", Aliases: []string{"set"}},
			{Name: "show"},
			{Name: "otp", Aliases: []string{"totp", "hotp"}},
			{Name: "cat"},
			{Name: "list", Aliases: []string{"ls"}},
			{Name: "insert"},
		},
	}

	sv, err := GetCompletion(app)
	require.NoError(t, err)

	for _, cond := range []string{
		"uses_command copy cp'",
		"uses_command move mv'",
		"uses_command delete remove rm'",
		"uses_command edit set'",
		"uses_command show'",
		"uses_command otp totp hotp'",
		"uses_command cat'",
	} {
		assert.Contains(t, sv, cond+" -a \"(__fish_gopass_print_entries)\"")
	}

	assert.Contains(t, sv, "uses_command list ls' -a \"(__fish_gopass_print_dir)\"")
	assert.Contains(t, sv, "for name in $argv")
}

func TestFormatflagFunc(t *testing.T) {
	t.Parallel()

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
		sv, err := formatFlagFunc("short")(flag)
		require.NoError(t, err)
		assert.Empty(t, sv)

		sv, err = formatFlagFunc("long")(flag)
		require.NoError(t, err)
		assert.Equal(t, "foo", sv)

		sv, err = formatFlagFunc("usage")(flag)
		require.NoError(t, err)
		assert.Equal(t, "bar", sv)
	}

	sv, err := formatFlagFunc("short")(&unknownFlag{})
	require.Error(t, err)
	assert.Empty(t, sv)

	sv, err = formatFlagFunc("long")(&unknownFlag{})
	require.Error(t, err)
	assert.Empty(t, sv)

	sv, err = formatFlagFunc("usage")(&unknownFlag{})
	require.Error(t, err)
	assert.Empty(t, sv)
}
