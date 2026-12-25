package pwgen

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCrypticForDomain(t *testing.T) {
	t.Parallel()

	rules := pwrules.AllRules()
	keys := make([]string, 0, len(rules))

	for k := range rules {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	for _, domain := range keys {
		t.Run(domain, func(t *testing.T) {
			for _, length := range []int{1, 4, 8, 100} {
				tcName := fmt.Sprintf("%s: generated password with %d chars", domain, length)
				c := NewCrypticForDomain(config.NewContextInMemory(), length, domain)
				c.MaxTries = 1024

				require.NotNil(t, c, tcName)

				pw := c.Password()

				assert.NotEmpty(t, pw, tcName)
				t.Logf("%s -> %s (%d)", tcName, pw, len(pw))
			}
		})
	}
}

func TestCrypticForDomainChars(t *testing.T) {
	t.Parallel()

	for domain, want := range map[string]string{
		"apple.com":   CharAll,                       // allowed: ascii-printable
		"google.com":  Prune(CharAll, "\\`"),         // allowed: lower, upper, digit, [...]
		"ubisoft.com": CharAlphaNum + "-!@#$%^&*()+", // required: [-]; required: [...]
		"costco.com":  CharAlphaNum + "-!#$%&'()*+/:;=?@[^_`{|}~]",
	} {
		t.Run(domain, func(t *testing.T) {
			t.Parallel()

			c := NewCrypticForDomain(config.NewContextInMemory(), 16, domain)
			assert.Equal(t, uniqueChars(want), uniqueChars(c.Chars))
		})
	}
}

func TestUniqueChars(t *testing.T) {
	t.Parallel()

	for in, out := range map[string]string{
		"foobar": "abfor",
		"abced":  "abcde",
	} {
		assert.Equal(t, out, uniqueChars(in))
	}
}

func TestCrypticWithAllClasses(t *testing.T) {
	t.Parallel()

	withoutSymbols := NewCrypticWithAllClasses(16, false)
	assert.True(t, withoutSymbols.isValid("SamplePassword12"))
	assert.False(t, withoutSymbols.isValid("SamplePasswordAb"), "strict validator accepted a password without digits")
	assert.False(t, withoutSymbols.isValid("samplepassword12"), "strict validator accepted a password without uppercase")
	assert.False(t, withoutSymbols.isValid("SAMPLEPASSWORD12"), "strict validator accepted a password without lowercase")

	withSymbols := NewCrypticWithAllClasses(16, true)
	assert.True(t, withSymbols.isValid("SamplePassword1!"))
	assert.False(t, withSymbols.isValid("SamplePassword12"), "strict validator accepted a password without symbols")
	assert.False(t, withSymbols.isValid("SamplePassword!!"), "strict validator accepted a password without digits")
	assert.False(t, withSymbols.isValid("samplepassword1!"), "strict validator accepted a password without uppercase")
	assert.False(t, withSymbols.isValid("SAMPLEPASSWORD1!"), "strict validator accepted a password without lowercase")
}

func TestCrypticForDomainValidators(t *testing.T) {
	t.Parallel()

	// chase.com requires [!#$%+/=@~], digit, lower, upper and max-consecutive: 2
	c := NewCrypticForDomain(config.NewContextInMemory(), 12, "chase.com")
	require.NotNil(t, c)

	assert.True(t, c.isValid("Aa1!bb2@cc3#"))
	assert.False(t, c.isValid("Aa12bb23cc34"), "accepted password without required symbol")
	assert.False(t, c.isValid("Aa!@bb#$cc%+"), "accepted password without required digit")
	assert.False(t, c.isValid("AA1!BB2@CC3#"), "accepted password without required lowercase")
	assert.False(t, c.isValid("aa1!bb2@cc3#"), "accepted password without required uppercase")
	assert.False(t, c.isValid("Aaaa1!bb2@cc"), "accepted password with more than 2 consecutive identical characters")
}

func TestCrypticZeroMaxTriesTerminates(t *testing.T) {
	t.Parallel()

	attempts := 0
	c := &Cryptic{
		Chars:  "a",
		Length: 4,
		// Zero-value MaxTries must default to 64 instead of looping forever.
		Validators: []func(string) error{
			func(string) error {
				attempts++

				return errors.New("always fails")
			},
		},
	}

	assert.Empty(t, c.Password())
	assert.Equal(t, defaultMaxTries, attempts)

	neg := &Cryptic{
		Chars:    "a",
		Length:   4,
		MaxTries: -5,
	}
	assert.Empty(t, neg.Password())
}

func TestCrypticUTF8AndEmptyCharset(t *testing.T) {
	t.Parallel()

	assert.Empty(t, GeneratePasswordCharset(12, ""))
	assert.Empty(t, GeneratePasswordCharset(12, Prune("abc", "abc")))
	assert.Empty(t, (&Cryptic{Chars: "abc", Length: 0}).Password())

	utf8Charset := "αβγδε🔐"
	pw := GeneratePasswordCharset(24, utf8Charset)
	assert.True(t, utf8.ValidString(pw), "generated password must be valid UTF-8")
	assert.Equal(t, 24, utf8.RuneCountInString(pw))
	for _, r := range pw {
		assert.Contains(t, utf8Charset, string(r))
	}

	// Duplicate characters in charset must be deduplicated so they do not bias entropy.
	biasedCharset := strings.Repeat("a", 500) + "b"
	sample := GeneratePasswordCharset(200, biasedCharset)
	bCount := strings.Count(sample, "b")
	assert.Greater(t, bCount, 30, "expected unbiased deduplicated charset, got only %d 'b' out of 200", bCount)
}

func TestCrypticDebugLogRedactsRejectedCandidates(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "cryptic-debug.log")
	t.Cleanup(func() {
		debug.Reinit()
	})
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	t.Setenv("GOPASS_DEBUG_VERBOSE", "3")
	require.True(t, debug.Reinit())

	// Single-rune charset guarantees candidate is "ZZZZZZZZ".
	c := &Cryptic{
		Chars:    "Z",
		Length:   8,
		MaxTries: 2,
		Validators: []func(string) error{
			func(string) error {
				return ErrCrypticInvalid
			},
		},
	}
	assert.Empty(t, c.Password())

	// Also verify NewCrypticForDomain's max-consecutive validator does not leak candidate in error.
	dom := NewCrypticForDomain(config.NewContextInMemory(), 12, "chase.com")
	const sentinel = "AAAA1!bb2@cc"
	assert.False(t, dom.isValid(sentinel))

	logData, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.NotContains(t, string(logData), "ZZZZZZZZ")
	assert.NotContains(t, string(logData), sentinel)
}
