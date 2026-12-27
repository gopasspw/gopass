package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateSecretName(t *testing.T) {
	t.Parallel()

	valid := []string{
		"foo",
		"foo/bar",
		"a/b/c",
		".create/pin.yml",
		"a.b/c.d",
		"foo..bar",
		"sub/config",
		"work/db/config",
		"sub/config/user",
		"sub/config.worktree",
	}
	for _, name := range valid {
		t.Run("valid/"+name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, ValidateSecretName(name))
		})
	}

	invalid := []string{
		"",
		"/",
		"foo/",
		"/foo",
		"foo//bar",
		"..",
		"foo/..",
		"../foo",
		"foo/../bar",
		".",
		"foo/.",
		"./foo",
		"foo/./bar",
		`foo\bar`,
		`foo\..\..\bar`,
		"foo\x00bar",
		"foo\nbar",
		"foo\rbar",
		"foo\x1b[31mbar",
		"-flag",
		"dir/-flag",
		".git",
		"foo/.git/config",
		".jj",
		".fslckout",
		"_FOSSIL_",
		"GIT~1",
		"git~9",
		"GI1A2B~1",
		"JJ~1",
		".public-keys",
		"sub/.public-keys/key",
		".gpg-keys",
		".gpg-id",
		".age-recipients",
		".plain-id",
		".gopass-mapping",
		".gitattributes",
		".gitignore",
		".pass-template",
		".gopass-audit-ignore",
		"config",
		"CONFIG",
		"config:stream",
		"config/user",
		"config.worktree",
		"CON",
		"dir/NUL.txt",
		"PRN",
		"AUX",
		"COM1",
		"LPT9.gpg",
		"C:foo",
		"foo.",
		"foo ",
	}
	for _, name := range invalid {
		t.Run("invalid/"+name, func(t *testing.T) {
			t.Parallel()
			require.Error(t, ValidateSecretName(name))
		})
	}
}
