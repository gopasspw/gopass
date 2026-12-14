//go:build linux

package notify

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBody(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"plain text", "✔ Copied foo/bar to clipboard.", "✔ Copied foo/bar to clipboard."},
		{"markup", `Copied <a href="https://example.org">x</a> & <img src="y"/>`, `Copied &lt;a href="https://example.org"&gt;x&lt;/a&gt; &amp; &lt;img src="y"/&gt;`},
		{"entity", "a&lt;b", "a&amp;lt;b"},
		{"control characters", "a\x1b[1mb\nc", "a[1mb\nc"},
	} {
		assert.Equal(t, tc.want, body(tc.in), tc.name)
	}
}
