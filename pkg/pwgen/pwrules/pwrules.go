package pwrules

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/pkg/debug"
)

//go:generate go run gen.go

// AllRules returns a copy of all password rules.
func AllRules() map[string]Rule {
	out := make(map[string]Rule, len(genRules))
	for k, v := range genRules {
		v.Required = slices.Clone(v.Required)
		v.Allowed = slices.Clone(v.Allowed)
		out[k] = v
	}

	return out
}

// LookupRule looks up a rule either directly or through one of its known
// aliases.
func LookupRule(ctx context.Context, domain string) (Rule, bool) {
	r, found := genRules[domain]
	if found {
		return r, true
	}

	for _, alias := range LookupAliases(ctx, domain) {
		if r, found := genRules[alias]; found {
			return r, true
		}
	}

	return Rule{}, false
}

// Rule is a password rule as defined by Apple.
// See: https://developer.apple.com/password-rules/
type Rule struct {
	Minlen    int
	Maxlen    int
	Required  []string
	Allowed   []string
	Maxconsec int
	Exact     bool
}

// ParseRule parses a password rule. Unknown properties are ignored.
func ParseRule(in string) Rule {
	r := Rule{}

	for in != "" {
		end := strings.IndexAny(in, ":;")
		if end < 0 {
			break
		}

		key := strings.TrimSpace(in[:end])
		sep := in[end]
		in = in[end+1:]

		// a property without a value
		if sep == ';' {
			continue
		}

		var values []string
		values, in = parseValues(in)

		switch key {
		case "minlength":
			r.Minlen = parseNumber(key, values)
		case "maxlength":
			r.Maxlen = parseNumber(key, values)
		case "max-consecutive":
			r.Maxconsec = parseNumber(key, values)
		case "required":
			r.Required = append(r.Required, values...)
		case "allowed":
			r.Allowed = append(r.Allowed, values...)
		}
	}

	r.Required = sanitize(r.Required)
	r.Allowed = sanitize(r.Allowed)

	return r
}

// parseValues reads the comma separated values of one property. It returns them
// and the text after the semicolon that ends the property. A comma or semicolon
// in a character class, like "[,;]", is part of that value.
func parseValues(in string) ([]string, string) {
	var values []string

	for {
		in = strings.TrimSpace(in)

		start := classLen(in)
		end := strings.IndexAny(in[start:], ",;")
		if end < 0 {
			return append(values, in), ""
		}

		end += start
		values = append(values, strings.TrimSpace(in[:end]))

		if in[end] == ';' {
			return values, in[end+1:]
		}

		in = in[end+1:]
	}
}

// classLen returns the length of the character class that in starts with, or 0
// if it doesn't start with one. A "]" can only be the last character of a class,
// so "[ab]]" contains "a", "b" and "]".
func classLen(in string) int {
	if !strings.HasPrefix(in, "[") {
		return 0
	}

	end := strings.IndexByte(in, ']')
	if end < 0 {
		return 0
	}

	if strings.HasPrefix(in[end+1:], "]") {
		end++
	}

	return end + 1
}

func parseNumber(key string, values []string) int {
	n, err := strconv.Atoi(values[0])
	if err != nil {
		debug.Log("failed to parse %s for %s: %s", values[0], key, err)
	}

	return n
}

func sanitize(in []string) []string {
	out := make([]string, 0, len(in))

	for _, v := range in {
		if v == "" || strings.HasPrefix(v, "[") && !strings.HasSuffix(v, "]") {
			continue
		}

		out = append(out, v)
	}

	slices.Sort(out)

	return out
}
