package pwgen

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMaxConsec(t *testing.T) {
	t.Parallel()

	// good (at most n identical consecutive characters)
	for _, tc := range []struct {
		pw string
		n  int
	}{
		{"abcd", 1},
		{"AaAa", 1},
		{"foobar", 2},
		{"nope", 2},
		{"aabbcc", 2},
		{"aaabbbaaa", 3},
	} {
		assert.True(t, containsMaxConsecutive(tc.pw, tc.n), "pw=%q n=%d", tc.pw, tc.n)
	}

	// bad (more than n identical consecutive characters)
	for _, tc := range []struct {
		pw string
		n  int
	}{
		{"aa", 1},
		{"foobar", 1},
		{"bbb", 2},
		{"fooobar", 2},
		{"AaaaA", 2},
		{"aaaa", 3},
	} {
		assert.False(t, containsMaxConsecutive(tc.pw, tc.n), "pw=%q n=%d", tc.pw, tc.n)
	}
}
