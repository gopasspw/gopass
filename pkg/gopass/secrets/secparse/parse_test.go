package secparse

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()

	for _, tc := range []string{
		"foo\n",                                  // Plain
		"foo\nbar\n",                             // Plain
		"foo\nbar: baz\n",                        // KV
		"foo\nbar\n---\nzab: 1\n",                // YAML
		secrets.Ident + "\nFoo: Bar\n\nBarfoo\n", // MIME
		secrets.Ident + "\nFoo: Bar\n\nBarfoo",   // MIME
	} {
		_, err := Parse([]byte(tc))
		require.NoError(t, err)
	}
}

func TestParsedIsSerialized(t *testing.T) {
	t.Parallel()

	for _, tc := range []string{
		"foo\n",                   // Plain
		"foo\nbar\n",              // Plain
		"foo\nbar: baz\n",         // KV
		"foo\nbar\n---\nzab: 1\n", // YAML
		// MIME is forcefully converted to KV
	} {
		sec, err := Parse([]byte(tc))
		require.NoError(t, err)
		assert.Equal(t, tc, string(sec.Bytes()), tc)
	}
}

func FuzzParse(f *testing.F) {
	for _, tc := range []string{
		"foo\n",                                  // Plain
		"foo\nbar\n",                             // Plain
		"foo\nbar: baz\n",                        // KV
		"foo\nbar\n---\nzab: 1\n",                // YAML
		secrets.Ident + "\nFoo: Bar\n\nBarfoo\n", // MIME
		secrets.Ident + "\nFoo: Bar\n\nBarfoo",   // MIME
	} {
		f.Add(tc)
	}

	f.Fuzz(func(t *testing.T, in string) {
		sec, err := Parse([]byte(in))
		if err != nil {
			t.Fatalf("Parse failed to decode a valid secret %q: %v", in, err)
		}

		if sec == nil {
			t.Errorf("secret should not be nil")
		}
	})
}

func TestParseLegacyMIMEHardening(t *testing.T) {
	t.Parallel()

	t.Run("duplicate password headers preserved and YAML separator isolated", func(t *testing.T) {
		t.Parallel()

		in := secrets.Ident + "\nPassword: firstpw\nPassword: secondpw\nUser: alice\n\n---\ninjected: yaml\n"
		sec, err := Parse([]byte(in))
		require.NoError(t, err)

		akv, ok := sec.(*secrets.AKV)
		require.True(t, ok)
		assert.True(t, akv.FromMime())
		assert.Equal(t, "firstpw", akv.Password())

		pws, ok := akv.Values("password")
		assert.True(t, ok)
		assert.Equal(t, []string{"secondpw"}, pws)

		// Re-parsing serialized bytes must not reclassify the secret as YAML.
		reparsed, err := Parse(sec.Bytes())
		require.NoError(t, err)
		_, isAKV := reparsed.(*secrets.AKV)
		assert.True(t, isAKV, "re-parsed secret must remain AKV, got %T", reparsed)
		u, ok := reparsed.Get("user")
		assert.True(t, ok)
		assert.Equal(t, "alice", u)
	})

	t.Run("unsafe MIME password returns PermanentError", func(t *testing.T) {
		t.Parallel()

		for _, pw := range []string{"---", secrets.Ident} {
			in := secrets.Ident + "\nPassword: " + pw + "\nUser: alice\n\nbody\n"
			_, err := Parse([]byte(in))
			var perm *secrets.PermanentError
			require.ErrorAs(t, err, &perm)
		}
	})
}

func TestParseMultiDocYAMLFallsBackWithoutTruncation(t *testing.T) {
	t.Parallel()

	in := "pw\n---\nfirst: one\n---\nsecond: two\n"
	sec, err := Parse([]byte(in))
	require.NoError(t, err)
	assert.Equal(t, in, string(sec.Bytes()))
}

func TestMustParseAcceptsTestingT(t *testing.T) {
	t.Parallel()

	sec := MustParse(t, "pw\nuser: alice\n")
	assert.Equal(t, "pw", sec.Password())
	v, ok := sec.Get("user")
	assert.True(t, ok)
	assert.Equal(t, "alice", v)
}

func TestParseDoesNotLeakSecretsInErrorsOrDebugLog(t *testing.T) {
	t.Cleanup(func() {
		debug.Reinit()
	})

	logFile := filepath.Join(t.TempDir(), "secparse.log")
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	require.True(t, debug.Reinit())

	// Non-MIME secret: parseLegacyMIME must not embed line 0 password in error.
	_, err := parseLegacyMIME([]byte("SENTINEL_LINE0_PW\nuser: alice\n"))
	require.ErrorIs(t, err, ErrUnknown)
	assert.NotContains(t, err.Error(), "SENTINEL_LINE0_PW")

	// Malformed MIME header: PermanentError must not leak raw secret line.
	_, err = Parse([]byte(secrets.Ident + "\nSENTINEL_MALFORMED_HEADER_LINE\n\nbody\n"))
	var perm *secrets.PermanentError
	require.ErrorAs(t, err, &perm)
	assert.NotContains(t, err.Error(), "SENTINEL_MALFORMED_HEADER_LINE")

	// Invalid YAML: YAML error and secret bytes must be elided in debug log.
	_, err = Parse([]byte("SENTINEL_YAML_PW\n---\nkey: [SENTINEL_YAML_SCALAR\n"))
	require.NoError(t, err)

	logData, err := os.ReadFile(logFile)
	require.NoError(t, err)
	logStr := string(logData)
	assert.NotContains(t, logStr, "SENTINEL_LINE0_PW")
	assert.NotContains(t, logStr, "SENTINEL_MALFORMED_HEADER_LINE")
	assert.NotContains(t, logStr, "SENTINEL_YAML_PW")
	assert.NotContains(t, logStr, "SENTINEL_YAML_SCALAR")
}
