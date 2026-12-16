package cli

import (
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateIdentityRejectsControlChars(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	// Point binary at a non-existent path so if validation ever failed to reject
	// early, we would see an exec error instead of the validation error.
	g := &GPG{binary: "/nonexistent-gpg-binary"}

	cases := []struct {
		name       string
		realName   string
		email      string
		passphrase string
	}{
		{"newline in name", "Alice\n%no-protection\n%commit", "a@example.com", "strong-pass"},
		{"cr in name", "Alice\rBob", "a@example.com", "strong-pass"},
		{"nul in name", "Alice\x00Bob", "a@example.com", "strong-pass"},
		{"newline in email", "Alice", "a@example.com\n%no-protection", "strong-pass"},
		{"cr in email", "Alice", "a@example.com\r", "strong-pass"},
		{"nul in email", "Alice", "a@example.com\x00", "strong-pass"},
		{"newline in passphrase", "Alice", "a@example.com", "pass\nKey-Length: 1024"},
		{"cr in passphrase", "Alice", "a@example.com", "pass\rword"},
		{"nul in passphrase", "Alice", "a@example.com", "pass\x00word"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := g.GenerateIdentity(ctx, tc.realName, tc.email, tc.passphrase)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "control characters")
			assert.NotContains(t, err.Error(), tc.passphrase, "error must never echo passphrase")
		})
	}
}

func TestGPGRevocsRegexWindowsAndUnixPaths(t *testing.T) {
	t.Parallel()

	fp := "0123456789ABCDEF0123456789ABCDEF01234567"
	unixLine := "gpg: revocation certificate stored as '/home/alice/.gnupg/openpgp-revocs.d/" + fp + ".rev'"
	winLine := `gpg: revocation certificate stored as 'C:\Users\alice\AppData\Roaming\gnupg\openpgp-revocs.d\` + fp + `.rev'`

	for _, line := range []string{unixLine, winLine} {
		m := gpgRevocsRE.FindStringSubmatch(line)
		require.Len(t, m, 2, "must match %q", line)
		assert.Equal(t, fp, m[1])
	}
}
