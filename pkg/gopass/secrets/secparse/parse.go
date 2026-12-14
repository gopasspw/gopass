// Package secparse provides functions to parse secrets from various formats.
// It can parse secrets from legacy MIME format, YAML format, and AKV format.
package secparse

import (
	"errors"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
)

// Parse tries to parse a secret from a byte slice. It attempts to parse the
// secret in the following order: legacy MIME, YAML, and finally AKV.
// If parsing as legacy MIME or YAML fails, it falls back to the next format.
// If a permanent error is encountered while parsing as legacy MIME, it returns
// the error immediately.
//
//nolint:ireturn
func Parse(in []byte) (gopass.Secret, error) {
	var s gopass.Secret

	var err error

	s, err = parseLegacyMIME(in)
	if err == nil {
		debug.Log("parsed as MIME: %+v", s)

		return s, nil
	}

	debug.Log("failed to parse as MIME: %s", out.Secret(err.Error()))

	var permError *secrets.PermanentError
	if errors.As(err, &permError) {
		return secrets.ParseAKV(in), err
	}

	s, err = secrets.ParseYAML(in)
	if err == nil {
		debug.Log("parsed as YAML: %+v", s)

		return s, nil
	}

	debug.Log("failed to parse as YAML: %s\n%s", out.Secret(err.Error()), out.Secret(string(in)))

	s = secrets.ParseAKV(in)
	debug.Log("parsed as AVK: %+v", s)

	return s, nil
}

// TestingTB is a minimal subset of testing.TB accepted by MustParse so
// production binaries importing secparse do not link the "testing" package.
type TestingTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// MustParse parses a secret from a string and calls tb.Fatal if an error occurs.
// This function must only be used in tests.
func MustParse(tb TestingTB, in string) gopass.Secret {
	tb.Helper()

	sec, err := Parse([]byte(in))
	if err != nil {
		tb.Fatalf("secparse.MustParse: %v", err)
	}

	return sec
}
