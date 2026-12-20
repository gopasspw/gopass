package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPwgenIgnoresStoreConfig(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	ts.initStore()

	// Set a user-level xkcd word count of 8.
	_, err := ts.run("config pwgen.xkcd-len 8")
	require.NoError(t, err)

	// Write a tracked root-store config trying to downgrade xkcd-len to 1.
	storeCfg := filepath.Join(ts.storeDir("root"), "config")
	require.NoError(t, os.WriteFile(storeCfg, []byte("[pwgen]\n\txkcd-len = 1\n"), 0o600))

	out, err := ts.run("pwgen --xkcd-sep |")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 10)
	for _, line := range lines {
		assert.Len(t, strings.Split(line, "|"), 8, "standalone pwgen must ignore store downgrade, got %q", line)
	}

	// Standalone pwgen also ignores a store config trying to raise xkcd-len.
	require.NoError(t, os.WriteFile(storeCfg, []byte("[pwgen]\n\txkcd-len = 9\n"), 0o600))

	out, err = ts.run("pwgen --xkcd-sep |")
	require.NoError(t, err)
	lines = strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 10)
	for _, line := range lines {
		assert.Len(t, strings.Split(line, "|"), 8, "standalone pwgen must ignore store override, got %q", line)
	}

	// Unsetting the user config falls back to the 4-word default, still ignoring store config.
	_, err = ts.run("config --unset pwgen.xkcd-len")
	require.NoError(t, err)

	out, err = ts.run("pwgen --xkcd-sep |")
	require.NoError(t, err)
	lines = strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 10)
	for _, line := range lines {
		assert.Len(t, strings.Split(line, "|"), 4, "standalone pwgen must fall back to default 4 words, got %q", line)
	}
}
