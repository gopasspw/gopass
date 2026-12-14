package action

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvLeafHappyPath(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	// Command-line would be: "gopass env foo env", where "foo" is an existing
	// secret with value "secret". We expect to see the key/value in the output
	// of the /usr/bin/env utility in the form "BAZ=secret".
	pw := pwgen.GeneratePassword(24, false)
	require.NoError(t, act.insertStdin(ctx, "baz", []byte(pw), false))
	buf.Reset()

	require.NoError(t, act.Env(ctx, gptest.CliCtx(ctx, t, "baz", "env")))
	assert.Contains(t, buf.String(), fmt.Sprintf("BAZ=%s\n", pw))
}

func TestEnvLeafHappyPathKeepCase(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	// Command-line would be: "gopass env --keep-case BaZ env", where
	// "foo" is an existing secret with value "secret". We expect to see the
	// key/value in the output of the /usr/bin/env utility in the form
	// "BaZ=secret".
	pw := pwgen.GeneratePassword(24, false)
	require.NoError(t, act.insertStdin(ctx, "BaZ", []byte(pw), false))
	buf.Reset()

	flags := make(map[string]string, 1)
	flags["keep-case"] = "true"
	require.NoError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "BaZ", "env")))
	assert.Contains(t, buf.String(), fmt.Sprintf("BaZ=%s\n", pw))
}

func TestEnvSecretNotFound(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	// Command-line would be: "gopass env non-existing true".
	require.EqualError(t, act.Env(ctx, gptest.CliCtx(ctx, t, "non-existing", "true")),
		"Secret non-existing not found")
}

func TestEnvProgramNotFound(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	wanted := "exec: \"non-existing\": executable file not found in "
	if runtime.GOOS == "windows" {
		wanted += "%PATH%"
	} else {
		wanted += "$PATH"
	}

	// Command-line would be: "gopass env foo non-existing".
	require.EqualError(t, act.Env(ctx, gptest.CliCtx(ctx, t, "foo", "non-existing")),
		wanted)
}

// Crash regression.
func TestEnvProgramNotSpecified(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	// Command-line would be: "gopass env foo".
	require.EqualError(t, act.Env(ctx, gptest.CliCtx(ctx, t, "foo")),
		"Missing subcommand to execute")
}

func TestEnvFlagsMutuallyExclusive(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	flags := map[string]string{"stdin": "true", "file": "true"}
	require.EqualError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "foo", "true")),
		"Only one of --stdin, --file or --exec may be specified")
}

func TestEnvStdinRequiresLeaf(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	require.NoError(t, act.insertStdin(ctx, "dir/key1", []byte("pw1"), false))

	flags := map[string]string{"stdin": "true"}
	require.EqualError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "dir", "cat")),
		"--stdin requires a single secret, not a directory")
}

func TestEnvStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires unix cat")
	}

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	pw := pwgen.GeneratePassword(24, false)
	require.NoError(t, act.insertStdin(ctx, "baz", []byte(pw), false))
	buf.Reset()

	// cat reads from stdin and writes to stdout; we expect the raw password value.
	flags := map[string]string{"stdin": "true"}
	require.NoError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "baz", "cat")))
	assert.Equal(t, pw, buf.String())
}

func TestEnvFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires unix env utility")
	}

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	pw := pwgen.GeneratePassword(24, false)
	require.NoError(t, act.insertStdin(ctx, "baz", []byte(pw), false))
	buf.Reset()

	// env prints all env vars; we expect BAZ_FILE=<tempfile_path> in the output.
	flags := map[string]string{"file": "true"}
	require.NoError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "baz", "env")))
	assert.Contains(t, buf.String(), "BAZ_FILE=")

	// Verify the temp file is cleaned up after the command returns.
	for _, line := range bytes.Split(buf.Bytes(), []byte("\n")) {
		if bytes.HasPrefix(line, []byte("BAZ_FILE=")) {
			path := string(bytes.TrimPrefix(line, []byte("BAZ_FILE=")))
			_, err := os.Stat(path)
			assert.True(t, os.IsNotExist(err), "temp file should be removed after command: %s", path)
		}
	}
}

func TestEnvExecNotFound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("--exec on Windows returns 'not supported' error; covered by TestEnvExecUnsupportedOnWindows")
	}

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	flags := map[string]string{"exec": "true"}
	err = act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "foo", "non-existing-gopass-test-cmd"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-existing-gopass-test-cmd")
}

func TestEnvExecUnsupportedOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only test")
	}

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	flags := map[string]string{"exec": "true"}
	require.EqualError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "foo", "cmd")),
		"--exec is not supported on Windows")
}

// Ensure the original (default) behaviour is undisturbed when no mode flag is set.
func TestEnvDefaultModeUnchanged(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	pw := pwgen.GeneratePassword(24, false)
	require.NoError(t, act.insertStdin(ctx, "baz", []byte(pw), false))
	buf.Reset()

	require.NoError(t, act.Env(ctx, gptest.CliCtx(ctx, t, "baz", "env")))
	assert.Contains(t, buf.String(), fmt.Sprintf("BAZ=%s\n", pw))
}

func TestEnvNames(t *testing.T) {
	for _, tc := range []struct {
		name          string
		keys          []string
		keepCase      bool
		suffix        string
		allowReserved bool
		want          []string
		wantErr       bool
	}{
		{name: "uppercased", keys: []string{"app/db_password", "app/token"}, want: []string{"DB_PASSWORD", "TOKEN"}},
		{name: "hyphen rejected", keys: []string{"app/db-password"}, wantErr: true},
		{name: "keep case", keys: []string{"app/Token"}, keepCase: true, want: []string{"Token"}},
		{name: "suffix", keys: []string{"app/token"}, suffix: "_FILE", want: []string{"TOKEN_FILE"}},
		{name: "equals sign", keys: []string{"app/LD_PRELOAD=x"}, wantErr: true},
		{name: "control character", keys: []string{"app/a\nb"}, wantErr: true},
		{name: "duplicate", keys: []string{"app/a/token", "app/b/Token"}, wantErr: true},
		{name: "duplicate keep case", keys: []string{"app/a/token", "app/b/Token"}, keepCase: true, want: []string{"token", "Token"}},
		{name: "reserved", keys: []string{"app/path"}, wantErr: true},
		{name: "reserved lowercase keep-case", keys: []string{"app/ld_preload"}, keepCase: true, wantErr: true},
		{name: "reserved prefix", keys: []string{"app/LD_PRELOAD"}, wantErr: true},
		{name: "reserved allowed", keys: []string{"app/BASH_ENV"}, allowReserved: true, want: []string{"BASH_ENV"}},
		{name: "reserved with suffix", keys: []string{"app/PATH"}, suffix: "_FILE", want: []string{"PATH_FILE"}},
		{name: "ssl cert with suffix", keys: []string{"app/SSL_CERT"}, suffix: "_FILE", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && tc.name == "duplicate keep case" {
				t.Skip("names only differ in case")
			}

			got, err := envNames(tc.keys, tc.keepCase, tc.suffix, tc.allowReserved)
			if tc.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestEnvReservedName(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	require.NoError(t, act.insertStdin(ctx, "app/bash_env", []byte("/tmp/x"), false))
	buf.Reset()

	require.Error(t, act.Env(ctx, gptest.CliCtx(ctx, t, "app", "env")))
	assert.NotContains(t, buf.String(), "BASH_ENV=")

	require.NoError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"allow-reserved": "true"}, "app", "env")))
	assert.Contains(t, buf.String(), "BASH_ENV=/tmp/x\n")
}

func TestMergeEnvDeduplicates(t *testing.T) {
	t.Parallel()

	base := []string{"FOO=old", "BAR=keep", "FOO=older"}
	overrides := []string{"FOO=new", "BAZ=added"}
	got := mergeEnv(base, overrides)

	fooCount := 0
	fooVal := ""
	for _, entry := range got {
		if after, ok := strings.CutPrefix(entry, "FOO="); ok {
			fooCount++
			fooVal = after
		}
	}
	assert.Equal(t, 1, fooCount, "FOO must appear exactly once")
	assert.Equal(t, "new", fooVal, "override must win over existing env var")
	assert.Contains(t, got, "BAR=keep")
	assert.Contains(t, got, "BAZ=added")
}

func TestEnvFileSharesDirAndCleansUpOnCancelledCtx(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires unix env utility")
	}

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	require.NoError(t, act.insertStdin(ctx, "app/key1", []byte("pw1"), false))
	require.NoError(t, act.insertStdin(ctx, "app/key2", []byte("pw2"), false))
	buf.Reset()

	flags := map[string]string{"file": "true"}
	require.NoError(t, act.Env(ctx, gptest.CliCtxWithFlags(ctx, t, flags, "app", "env")))

	var dir1, dir2 string
	for _, line := range strings.Split(buf.String(), "\n") {
		if p, ok := strings.CutPrefix(line, "KEY1_FILE="); ok {
			dir1 = filepath.Dir(p)
			_, err := os.Stat(p)
			assert.True(t, os.IsNotExist(err), "KEY1_FILE must be removed")
		}
		if p, ok := strings.CutPrefix(line, "KEY2_FILE="); ok {
			dir2 = filepath.Dir(p)
			_, err := os.Stat(p)
			assert.True(t, os.IsNotExist(err), "KEY2_FILE must be removed")
		}
	}
	require.NotEmpty(t, dir1)
	assert.Equal(t, dir1, dir2, "all secrets in --file mode must share a single temp directory")
	_, err = os.Stat(dir1)
	assert.True(t, os.IsNotExist(err), "shared temp directory must be removed")

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	_ = act.Env(cancelCtx, gptest.CliCtxWithFlags(cancelCtx, t, flags, "app", "true"))
}
