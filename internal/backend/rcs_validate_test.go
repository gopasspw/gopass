package backend

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateRCSArgAndToken(t *testing.T) {
	t.Parallel()

	for _, ok := range []string{
		"https://example.com/org/store.git",
		"git@github.com:org/store.git",
		"/tmp/my store/repo",
		"origin",
		"main",
	} {
		require.NoError(t, ValidateRCSArg("arg", ok), ok)
	}

	for _, bad := range []string{
		"",
		"-u",
		"--upload-pack=evil",
		"--config=core.fsmonitor=evil",
		"https://example.com/repo\nfoo",
		"https://example.com/repo\rfoo",
		"repo\x00name",
	} {
		require.Error(t, ValidateRCSArg("arg", bad), bad)
	}

	require.NoError(t, ValidateOptionalRCSToken("branch", ""))
	require.NoError(t, ValidateOptionalRCSToken("branch", "feature/my-branch"))
	require.Error(t, ValidateOptionalRCSToken("branch", "--receive-pack=evil"))
	require.Error(t, ValidateRCSToken("remote", "has space"))
	require.Error(t, ValidateRCSToken("revision", "--output=/tmp/pwned"))
}

func TestRedactURLAndArgs(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "https://REDACTED@github.com/org/repo.git", RedactURL("https://user:s3cr3t@github.com/org/repo.git"))
	assert.Equal(t, "https://REDACTED@github.com/org/repo.git", RedactURL("https://ghp_secretPAT@github.com/org/repo.git"))
	assert.Equal(t, "https://github.com/org/repo.git", RedactURL("https://github.com/org/repo.git"))
	assert.Equal(t, "git@github.com:org/repo.git", RedactURL("git@github.com:org/repo.git"))

	args := []string{"clone", "--", "https://alice:topsecret@example.com/store.git", "/tmp/store"}
	got := RedactArgs(args)
	assert.Equal(t, []string{"clone", "--", "https://REDACTED@example.com/store.git", "/tmp/store"}, got)
	// Original slice must not be mutated.
	assert.Equal(t, "https://alice:topsecret@example.com/store.git", args[2])
}
