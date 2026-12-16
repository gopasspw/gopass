package backend

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// ValidateRCSArg validates an external RCS positional argument such as a
// repository URL, remote URL, or file path. It rejects empty values, values
// starting with '-' (which external RCS CLIs could parse as options), and
// values containing NUL bytes or line breaks.
func ValidateRCSArg(kind, val string) error {
	if val == "" {
		return fmt.Errorf("invalid %s: must not be empty", kind)
	}
	if strings.HasPrefix(val, "-") {
		return fmt.Errorf("invalid %s %q: must not start with '-'", kind, RedactURL(val))
	}
	if strings.ContainsAny(val, "\x00\r\n") {
		return fmt.Errorf("invalid %s: must not contain NUL or newline characters", kind)
	}

	return nil
}

// ValidateRCSToken validates a single RCS token such as a remote name, branch
// name, revision, or setting key. In addition to ValidateRCSArg checks, it
// rejects all whitespace and Unicode control characters.
func ValidateRCSToken(kind, val string) error {
	if err := ValidateRCSArg(kind, val); err != nil {
		return err
	}
	for _, r := range val {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("invalid %s: must not contain whitespace or control characters", kind)
		}
	}

	return nil
}

// ValidateOptionalRCSToken validates val with ValidateRCSToken when non-empty.
func ValidateOptionalRCSToken(kind, val string) error {
	if val == "" {
		return nil
	}

	return ValidateRCSToken(kind, val)
}

// RedactURL removes any embedded userinfo (usernames, passwords, or personal
// access tokens) from a URL before logging or displaying it. Non-URL strings
// and URLs without userinfo are returned unchanged.
func RedactURL(raw string) string {
	if !strings.Contains(raw, "://") || !strings.Contains(raw, "@") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = url.User("REDACTED")

	return u.String()
}

// RedactArgs returns a copy of args with any URL credentials redacted for
// safe debug logging.
func RedactArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	redacted := make([]string, len(args))
	for i, a := range args {
		redacted[i] = RedactURL(a)
	}

	return redacted
}
