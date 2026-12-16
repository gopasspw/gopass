package notify

import (
	"html"
	"strings"
	"unicode"
)

func stripControlChars(s string, allowNewline bool) string {
	return strings.Map(func(r rune) rune {
		if allowNewline && r == '\n' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}

		return r
	}, s)
}

func sanitizeDBusText(s string, allowNewline bool) string {
	return html.EscapeString(stripControlChars(s, allowNewline))
}

func escapeTerminalNotifierArg(s string, allowNewline bool) string {
	s = stripControlChars(s, allowNewline)
	if strings.HasPrefix(s, "-") {
		return `\` + s
	}

	return s
}

func buildTerminalNotifierArgs(msg, subj, icon string) []string {
	args := []string{
		"-title", "Gopass",
		"-message", escapeTerminalNotifierArg(msg, true),
		"-subtitle", escapeTerminalNotifierArg(subj, false),
	}
	if icon != "" {
		args = append(args, "-appIcon", icon)
	}

	return args
}

// windowsNotifyTarget validates a Windows username for msg.exe so that
// broadcast targets ("*"), wildcards, flags (leading "-" or "/"), whitespace,
// and control characters are never accepted.
func windowsNotifyTarget(username string) string {
	u := strings.TrimSpace(username)
	if u == "" || u == "*" || strings.HasPrefix(u, "-") || strings.HasPrefix(u, "/") {
		return ""
	}
	for _, r := range u {
		if r == '*' || r == '?' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
	}

	return u
}
