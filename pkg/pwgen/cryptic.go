package pwgen

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
	"github.com/muesli/crunchy"
)

// ErrCrypticInvalid is returned when a password is invalid.
var ErrCrypticInvalid = fmt.Errorf("password does not satisfy all validators")

// Cryptic is a generator for hard-to-remember passwords as required by (too)
// many sites. Prefer memorable or xkcd-style passwords, if possible.
//
// The generator can be configured with a character set, a length, a maximum
// number of tries, and a list of validators.
type Cryptic struct {
	Chars      string
	Length     int
	MaxTries   int
	Validators []func(string) error
}

// NewCryptic creates a new generator with sane defaults.
// The default length is 16, and the default character set is digits, upper and lower case letters.
// If symbols is true, the symbol character set is added.
func NewCryptic(length int, symbols bool) *Cryptic {
	if length < 1 {
		length = 16
	}

	chars := Digits + Upper + Lower

	if symbols {
		chars += Syms
	}

	return &Cryptic{
		Chars:    chars,
		Length:   length,
		MaxTries: 64,
	}
}

// NewCrypticForDomain tries to look up password rules for the given domain
// or uses the default generator.
// It will adjust the length and character set of the generator based on the rules.
func NewCrypticForDomain(ctx context.Context, length int, domain string) *Cryptic {
	c := NewCryptic(length, true)
	r, found := pwrules.LookupRule(ctx, domain)

	debug.Log("found rules for %s: %t", domain, found)

	if !found {
		return c
	}

	if r.Maxlen > 0 && c.Length > r.Maxlen {
		c.Length = r.Maxlen
	}

	if r.Minlen > 0 && c.Length < r.Minlen {
		c.Length = r.Minlen
	}

	if chars := charsFromRule(slices.Concat(r.Required, r.Allowed)...); chars != "" {
		c.Chars = chars
	}

	var classes []string
	for _, req := range r.Required {
		chars := charsFromRule(req)
		if req == "" || strings.TrimSpace(chars) == "" {
			continue
		}

		if slices.Contains(classes, chars) {
			continue
		}

		debug.Log("Adding required class for %s: %q -> %q", domain, req, chars)
		classes = append(classes, chars)
	}

	if len(classes) > 0 {
		c.Validators = append(c.Validators, func(pw string) error {
			if containsAllClasses(pw, classes...) {
				return nil
			}

			return fmt.Errorf("password does not contain all required classes: %w", ErrCrypticInvalid)
		})
	}
	// if we have a required rule, we need to make sure the password is at least that long.
	if c.Length < len(classes) {
		c.Length = len(classes) + 1
	}

	if r.Maxconsec > 0 {
		c.Validators = append(c.Validators, func(pw string) error {
			if containsMaxConsecutive(pw, r.Maxconsec) {
				return nil
			}

			return fmt.Errorf("password contains more than %d consecutive characters: %w", r.Maxconsec, ErrCrypticInvalid)
		})
	}

	debug.Log("initialized generator: %+v", c)

	return c
}

func charsFromRule(rules ...string) string {
	var chars strings.Builder

	for _, req := range rules {
		switch req {
		case "lower":
			chars.WriteString(Lower)
		case "upper":
			chars.WriteString(Upper)
		case "digit":
			chars.WriteString(Digits)
		case "special":
			chars.WriteString(Syms)
		case "ascii-printable", "unicode":
			chars.WriteString(CharAll)
		default:
			// Remove only the outer brackets, "[[]]" contains "[" and "]".
			if class, found := strings.CutPrefix(req, "["); found {
				chars.WriteString(strings.TrimSuffix(class, "]"))
			}
		}
	}

	return uniqueChars(chars.String())
}

func uniqueChars(in string) string {
	// a set of chars, not a charset
	charSet := make(map[rune]struct{}, len(in))
	for _, c := range in {
		charSet[c] = struct{}{}
	}

	charSlice := make([]string, 0, len(charSet))
	for k := range charSet {
		charSlice = append(charSlice, string(k))
	}

	slices.Sort(charSlice)

	return strings.Join(charSlice, "")
}

// NewCrypticWithAllClasses returns a password generator that generates passwords
// containing all available character classes.
// This is useful for password policies that require a mix of character types.
func NewCrypticWithAllClasses(length int, symbols bool) *Cryptic {
	c := NewCryptic(length, symbols)
	classes := []string{Digits, Upper, Lower}
	if symbols {
		classes = append(classes, Syms)
	}
	c.Validators = append(c.Validators, func(pw string) error {
		if containsAllClasses(pw, classes...) {
			return nil
		}

		return fmt.Errorf("password does not contain all classes: %w", ErrCrypticInvalid)
	})

	return c
}

// NewCrypticWithCrunchy returns a password generator that only returns a
// password if it's successfully validated with crunchy.
func NewCrypticWithCrunchy(length int, symbols bool) *Cryptic {
	c := NewCryptic(length, symbols)
	c.MaxTries = 3
	validator := crunchy.NewValidator()
	c.Validators = append(c.Validators, validator.Check)

	return c
}

const defaultMaxTries = 64

// Password returns a single password from the generator.
// It will try to generate a password that satisfies all validators.
// If it fails after MaxTries, it will return an empty string.
func (c *Cryptic) Password() string {
	maxTries := c.MaxTries
	if maxTries == 0 {
		maxTries = defaultMaxTries
	}
	if maxTries < 0 {
		debug.Log("invalid negative MaxTries (%d)", c.MaxTries)

		return ""
	}

	chars := uniqueRunes(c.Chars)
	if len(chars) == 0 || c.Length < 1 {
		return ""
	}

	for round := 1; round <= maxTries; round++ {
		pw := c.randomString(chars)
		if c.isValid(pw) {
			return pw
		}
		debug.Log("generated invalid password %q, trying again (%d/%d)", out.Secret(pw), round, maxTries)
	}

	debug.Log("failed to generate password after %d rounds", maxTries)

	return ""
}

func (c *Cryptic) isValid(pw string) bool {
	for _, v := range c.Validators {
		if err := v(pw); err != nil {
			debug.Log("failed to validate: %s", err)

			return false
		}
	}

	return true
}

func (c *Cryptic) randomString(chars []rune) string {
	if len(chars) == 0 || c.Length < 1 {
		return ""
	}

	var pw strings.Builder
	pw.Grow(c.Length)
	for range c.Length {
		pw.WriteRune(chars[randomInteger(len(chars))])
	}

	return pw.String()
}

func uniqueRunes(in string) []rune {
	if in == "" {
		return nil
	}

	seen := make(map[rune]struct{}, len(in))
	res := make([]rune, 0, len(in))
	for _, r := range in {
		if _, ok := seen[r]; ok {
			continue
		}
		seen[r] = struct{}{}
		res = append(res, r)
	}

	return res
}
