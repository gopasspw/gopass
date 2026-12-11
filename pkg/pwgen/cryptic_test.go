package pwgen

import (
	"fmt"
	"sort"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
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

	withSymbols := NewCrypticWithAllClasses(16, true)
	assert.True(t, withSymbols.isValid("SamplePassword1!"))
	assert.False(t, withSymbols.isValid("SamplePassword12"), "strict validator accepted a password without symbols")
}
