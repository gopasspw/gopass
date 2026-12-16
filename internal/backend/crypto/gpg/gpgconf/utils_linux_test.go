//go:build linux

package gpgconf

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTTY(t *testing.T) {
	origFD0 := fd0
	origIsTerm := isTerminal
	t.Cleanup(func() {
		fd0 = origFD0
		isTerminal = origIsTerm
	})

	// Non-TTY stdin must return empty string even if fd0 points somewhere.
	isTerminal = func() bool { return false }
	fd0 = "/proc/self/fd/0"
	assert.Empty(t, TTY())

	// Broken symlink returns empty string even when isTerminal is true.
	isTerminal = func() bool { return true }
	fd0 = "/tmp/foobar"
	assert.Empty(t, TTY())
}
