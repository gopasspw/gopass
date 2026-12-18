package tests

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runPass runs the vanilla pass script against the gopass root store.
func (ts *tester) runPass(passBin string, in string, args ...string) (string, error) {
	ts.t.Helper()

	cmd := exec.CommandContext(context.Background(), passBin, args...)
	cmd.Dir = ts.workDir()
	cmd.Env = append(cmd.Environ(), "PASSWORD_STORE_DIR="+ts.storeDir("root"))
	cmd.Stdin = strings.NewReader(in)

	ts.t.Logf("%+v", cmd.Args)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		return string(out) + stderr.String(), err
	}

	return strings.TrimSpace(string(out)), nil
}

// TestPassCompat checks that a gpg store can be used by gopass and by
// pass (https://www.passwordstore.org/) at the same time.
func TestPassCompat(t *testing.T) {
	passBin, err := exec.LookPath("pass")
	if err != nil {
		t.Skip("pass is not installed")
	}

	ts := newTester(t)
	defer ts.teardown()

	ts.initStore()

	t.Run("gopass insert, pass show", func(t *testing.T) {
		_, err := ts.runCmd([]string{ts.Binary, "insert", "gp/multi"}, []byte("s3cret\nuser: alice\nurl: https://example.org"))
		require.NoError(t, err)

		out, err := ts.runPass(passBin, "", "show", "gp/multi")
		require.NoError(t, err, out)
		assert.Equal(t, "s3cret\nuser: alice\nurl: https://example.org", out)
	})

	t.Run("pass insert, gopass show", func(t *testing.T) {
		out, err := ts.runPass(passBin, "hunter2\nuser: bob\n", "insert", "--multiline", "pass/multi")
		require.NoError(t, err, out)

		out, err = ts.run("show -o pass/multi")
		require.NoError(t, err, out)
		assert.Equal(t, "hunter2", out)

		out, err = ts.run("show pass/multi user")
		require.NoError(t, err, out)
		assert.Equal(t, "bob", out)
	})

	t.Run("pass generate, gopass show", func(t *testing.T) {
		out, err := ts.runPass(passBin, "", "generate", "--no-symbols", "pass/generated", "24")
		require.NoError(t, err, out)

		want, err := ts.runPass(passBin, "", "show", "pass/generated")
		require.NoError(t, err, want)
		assert.Len(t, want, 24)

		out, err = ts.run("show -o pass/generated")
		require.NoError(t, err, out)
		assert.Equal(t, want, out)
	})

	t.Run("gopass generate, pass show", func(t *testing.T) {
		out, err := ts.run("generate -p gp/generated 32")
		require.NoError(t, err, out)

		want, err := ts.run("show -o gp/generated")
		require.NoError(t, err, want)
		assert.Len(t, want, 32)

		out, err = ts.runPass(passBin, "", "show", "gp/generated")
		require.NoError(t, err, out)
		assert.Equal(t, want, out)
	})

	t.Run("gopass adds a key to a pass secret", func(t *testing.T) {
		out, err := ts.runPass(passBin, "p4ss\n", "insert", "--multiline", "pass/edited")
		require.NoError(t, err, out)

		_, err = ts.runCmd([]string{ts.Binary, "insert", "pass/edited", "login"}, []byte("carol"))
		require.NoError(t, err)

		out, err = ts.runPass(passBin, "", "show", "pass/edited")
		require.NoError(t, err, out)
		assert.Equal(t, "p4ss\nlogin: carol", out)
	})

	t.Run("entries moved by one tool are found by the other", func(t *testing.T) {
		out, err := ts.runPass(passBin, "", "mv", "--force", "pass/multi", "moved/by-pass")
		require.NoError(t, err, out)

		out, err = ts.run("show -o moved/by-pass")
		require.NoError(t, err, out)
		assert.Equal(t, "hunter2", out)

		out, err = ts.run("move gp/multi moved/by-gopass")
		require.NoError(t, err, out)

		out, err = ts.runPass(passBin, "", "show", "moved/by-gopass")
		require.NoError(t, err, out)
		assert.Equal(t, "s3cret\nuser: alice\nurl: https://example.org", out)

		out, err = ts.run("ls --flat")
		require.NoError(t, err, out)
		assert.Contains(t, out, "moved/by-pass")
		assert.Contains(t, out, "moved/by-gopass")
		assert.NotContains(t, out, "pass/multi")
	})

	t.Run("entries removed by pass are gone in gopass", func(t *testing.T) {
		out, err := ts.runPass(passBin, "", "rm", "--force", "pass/generated")
		require.NoError(t, err, out)

		out, err = ts.run("show -o pass/generated")
		require.Error(t, err)
		assert.Contains(t, out, "entry is not in the password store")
	})
}
