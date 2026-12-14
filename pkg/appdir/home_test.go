package appdir

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHomeIsAbsolute(t *testing.T) {
	for _, tc := range []struct {
		name string
		home string
	}{
		{name: "empty", home: ""},
		{name: "relative", home: "relative/home"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", tc.home)
			t.Setenv("USERPROFILE", tc.home)

			dir, err := home()
			if err != nil {
				return
			}
			assert.True(t, filepath.IsAbs(dir), "home() = %q with HOME=%q, want an absolute path", dir, tc.home)
		})
	}
}
