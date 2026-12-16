package colons

import (
	"strconv"
	"strings"
	"time"
)

const isoTimestampLayout = "20060102T150405"

// expiredSentinel is returned by parseExpiryTS when a non-empty expiration
// field cannot be parsed, ensuring callers fail closed (treat as expired)
// instead of treating the key as never-expiring.
var expiredSentinel = time.Unix(1, 0).UTC()

// parseTS parses the passed string as an Epoch int or GnuPG ISO 8601 UTC
// timestamp (YYYYMMDDTHHMMSS) and returns the time struct or the zero time
// struct if empty or invalid.
func parseTS(str string) time.Time {
	str = strings.TrimSpace(str)
	if str == "" {
		return time.Time{}
	}

	if sec, err := strconv.ParseInt(str, 10, 64); err == nil {
		return time.Unix(sec, 0)
	}

	if t, err := time.Parse(isoTimestampLayout, str); err == nil {
		return t
	}

	return time.Time{}
}

// parseExpiryTS parses an expiration timestamp. An empty string means no
// expiration (zero time.Time); any non-empty unparseable string fails closed
// to a past timestamp so the key/subkey is treated as expired.
func parseExpiryTS(str string) time.Time {
	str = strings.TrimSpace(str)
	if str == "" {
		return time.Time{}
	}

	if t := parseTS(str); !t.IsZero() {
		return t
	}

	return expiredSentinel
}

// parseInt parses the passed string as an int and returns it
// or 0 on errors.
func parseInt(str string) int {
	i := 0

	if iv, err := strconv.ParseInt(str, 10, 32); err == nil {
		i = int(iv)
	}

	return i
}

// unescapeColonField decodes GnuPG --with-colons C-style \xHH hex escape
// sequences (e.g. \x3a -> ':', \x5c -> '\', \x25 -> '%') in a single pass.
func unescapeColonField(s string) string {
	if !strings.Contains(s, `\x`) {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3

				continue
			}
		}
		b.WriteByte(s[i])
	}

	return b.String()
}
