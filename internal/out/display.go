package out

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Untrusted marks a single-line string from an untrusted origin, e.g. a
// third-party age agent answering on the agent socket, or a name read from a
// store. Rendering it strips terminal control characters (C0/C1, including
// ESC and OSC introducers) that fmt's %s would otherwise pass through
// verbatim, and bidirectional formatting characters that reorder the text
// around them. To mark the rendering of an existing Stringer as untrusted,
// wrap its String() result: Untrusted(x.String()).
type Untrusted string

// String implements fmt.Stringer by stripping control and bidi characters.
func (u Untrusted) String() string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}

		return r
	}, string(u))
}

// UntrustedText is Untrusted for multi-line text such as the content of a
// secret: it keeps newlines and tabs and strips other control and bidi characters.
type UntrustedText string

// String implements fmt.Stringer by stripping control and bidi characters.
func (u UntrustedText) String() string {
	return strings.Map(func(r rune) rune {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}

		return r
	}, string(u))
}

// Truncated bounds the rendered display length of V, mirroring
// io.LimitedReader's shape: V renders first, then the output is cut at the
// last rune boundary at or before N bytes and suffixed with "...". N <= 0
// disables truncation; a nil V renders as the empty string.
type Truncated struct {
	V fmt.Stringer
	N int
}

// String implements fmt.Stringer by bounding the rendered length of V.
func (t Truncated) String() string {
	if t.V == nil {
		return ""
	}

	s := t.V.String()
	if t.N <= 0 || len(s) <= t.N {
		return s
	}

	var b strings.Builder
	for _, r := range s {
		if b.Len()+utf8.RuneLen(r) > t.N {
			break
		}
		b.WriteRune(r)
	}

	return b.String() + "..."
}
