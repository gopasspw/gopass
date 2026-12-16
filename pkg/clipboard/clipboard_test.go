package clipboard

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gopasspw/clipboard"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNotExistingClipboardCopyCommand(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_CLIPBOARD_COPY_CMD", "not_existing_command")

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	defer cancel()

	maybeErr := CopyTo(ctx, "foo", []byte("bar"), 1)
	require.Error(t, maybeErr)
	assert.Contains(t, maybeErr.Error(), "\"not_existing_command\": executable file not found")
}

func TestUnsupportedCopyToClipboard(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	defer cancel()

	orig := clipboard.ForceUnsupported
	clipboard.ForceUnsupported = true
	t.Cleanup(func() {
		clipboard.ForceUnsupported = orig
	})

	buf := &bytes.Buffer{}
	origStderr := out.Stderr
	out.Stderr = buf
	t.Cleanup(func() {
		out.Stderr = origStderr
	})

	require.NoError(t, CopyTo(ctx, "foo", []byte("bar"), 1))
	assert.Contains(t, buf.String(), "WARNING")
}

func waitForSpawnedProcesses(t *testing.T) {
	t.Helper()

	var wg sync.WaitGroup
	origWaitProcess := waitProcess
	waitProcess = func(cmd *exec.Cmd) {
		wg.Go(func() {
			_ = cmd.Wait()
		})
	}
	t.Cleanup(func() {
		wg.Wait()
		waitProcess = origWaitProcess
	})
}

func TestClearClipboard(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	waitForSpawnedProcesses(t)

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	require.NoError(t, clearClip(ctx, "foo", []byte("bar"), 0))
	cancel()
}

func TestRunCommandWithStdinPipeErrorNoPanic(t *testing.T) {
	cmd := exec.Command("true")
	cmd.Stdin = bytes.NewReader(nil)

	err := runCommandWithStdin(cmd, []byte("secret"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create stdin pipe")
}

func TestCallCommandContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	exe, err := os.Executable()
	require.NoError(t, err)

	err = callCommand(ctx, exe, "foo/bar", []byte("data"))
	require.Error(t, err)
}

func TestCallCommandLeadingDashAndEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper")
	}

	dir := t.TempDir()
	outFile := filepath.Join(dir, "captured.txt")
	script := filepath.Join(dir, "clip-helper.sh")
	body := "#!/bin/sh\n" +
		"printf 'ENV=%s\\nARGC=%d\\nARG1=%s\\nARG2=%s\\nSTDIN=' \"$GOPASS_CLIPBOARD_NAME\" \"$#\" \"$1\" \"$2\" > " + outFile + "\n" +
		"cat >> " + outFile + "\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))

	t.Run("normal name", func(t *testing.T) {
		require.NoError(t, callCommand(t.Context(), script, "work/db", []byte("pw123")))
		got, err := os.ReadFile(outFile)
		require.NoError(t, err)
		assert.Equal(t, "ENV=work/db\nARGC=1\nARG1=work/db\nARG2=\nSTDIN=pw123", string(got))
	})

	t.Run("leading dash and control chars rejected", func(t *testing.T) {
		require.Error(t, callCommand(t.Context(), script, "-evil-flag", []byte("pw456")))
		require.Error(t, callCommand(t.Context(), script, "foo\nbar", []byte("pw456")))
	})
}

func TestUnclipEnvFiltering(t *testing.T) {
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "core.notifications", "false"))
	ctx := cfg.WithConfig(t.Context())
	baseEnv := []string{
		"PATH=/usr/bin",
		"HOME=/home/alice",
		"DISPLAY=:0",
		"WAYLAND_DISPLAY=wayland-0",
		"XDG_RUNTIME_DIR=/run/user/1000",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		"GOPASS_HOMEDIR=/tmp/gp",
		"GOPASS_AGE_PASSWORD=super-secret-age-pw",
		"GOPASS_DEBUG_LOG_SECRETS=1",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
		"GOPASS_UNCLIP_CHECKSUM=stale-hash",
		"GOPASS_NO_NOTIFY=",
	}

	env := unclipEnv(ctx, baseEnv, "work/api", "$argon2id$hash", "tok123")

	for _, forbidden := range []string{
		"GOPASS_AGE_PASSWORD=",
		"GOPASS_DEBUG_LOG_SECRETS=",
		"AWS_SECRET_ACCESS_KEY=",
		"GOPASS_UNCLIP_CHECKSUM=stale-hash",
		"GOPASS_NO_NOTIFY=",
	} {
		for _, kv := range env {
			if forbidden == "GOPASS_NO_NOTIFY=" && kv == "GOPASS_NO_NOTIFY=true" {
				continue
			}
			assert.False(t, strings.HasPrefix(kv, forbidden), "env leaked forbidden prefix %q: %q", forbidden, kv)
		}
	}

	assert.Contains(t, env, "PATH=/usr/bin")
	assert.Contains(t, env, "DISPLAY=:0")
	assert.Contains(t, env, "WAYLAND_DISPLAY=wayland-0")
	assert.Contains(t, env, "GOPASS_UNCLIP_NAME=work/api")
	assert.Contains(t, env, "GOPASS_UNCLIP_CHECKSUM=$argon2id$hash")
	assert.Contains(t, env, "GOPASS_UNCLIP_TOKEN=tok123")
	assert.Contains(t, env, "GOPASS_NO_NOTIFY=true")
}

func TestClearClipUsesExecutableFilteredEnvAndPIDFile(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", homeDir)
	t.Setenv("GOPASS_AGE_PASSWORD", "must-not-leak")
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "1")
	waitForSpawnedProcesses(t)

	realExe, err := os.Executable()
	require.NoError(t, err)

	var (
		gotName string
		gotArgs []string
		gotEnv  []string
	)
	origExecCommand := execCommand
	origOSExecutable := osExecutable
	t.Cleanup(func() {
		execCommand = origExecCommand
		osExecutable = origOSExecutable
	})

	osExecutable = func() (string, error) {
		return realExe, nil
	}

	ctx := config.NewContextInMemory()
	var spawnedCmd *exec.Cmd
	execCommand = func(name string, args ...string) *exec.Cmd {
		gotName = name
		gotArgs = append([]string(nil), args...)
		spawnedCmd = exec.Command(realExe, "-test.list=^$")

		return spawnedCmd
	}

	require.NoError(t, clearClip(ctx, "work/secret", []byte("my-password"), 45))
	require.NotNil(t, spawnedCmd)
	gotEnv = spawnedCmd.Env

	assert.Equal(t, realExe, gotName)
	assert.Equal(t, []string{"unclip", "--timeout", "45"}, gotArgs)
	for _, kv := range gotEnv {
		assert.False(t, strings.HasPrefix(kv, "GOPASS_AGE_PASSWORD="))
		assert.False(t, strings.HasPrefix(kv, "GOPASS_DEBUG_LOG_SECRETS="))
	}

	var token string
	for _, kv := range gotEnv {
		if v, ok := strings.CutPrefix(kv, "GOPASS_UNCLIP_TOKEN="); ok {
			token = v
		}
	}
	require.NotEmpty(t, token)
	assert.True(t, IsCurrentUnclipToken(token))
	assert.False(t, IsCurrentUnclipToken("different-token"))

	pidPath := unclipPIDFile()
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Lstat(filepath.Dir(pidPath))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

		fileInfo, err := os.Lstat(pidPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())
	}

	RemoveUnclipPIDFile("different-token")
	assert.True(t, IsCurrentUnclipToken(token), "unrelated token must not remove active pid file")

	RemoveUnclipPIDFile(token)
	_, err = os.Lstat(pidPath)
	assert.True(t, os.IsNotExist(err))
}

func TestUnclipPIDFileRefusesSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}

	t.Run("symlink pid file", func(t *testing.T) {
		homeDir := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", homeDir)

		target := filepath.Join(t.TempDir(), "victim.txt")
		require.NoError(t, os.WriteFile(target, []byte("original"), 0o600))

		pidPath := unclipPIDFile()
		require.NoError(t, os.MkdirAll(filepath.Dir(pidPath), 0o700))
		require.NoError(t, os.Symlink(target, pidPath))

		err := writeUnclipPIDFile(pidPath, 1234, "tok")
		require.Error(t, err)

		got, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "original", string(got))

		_, _, err = readUnclipPIDFile(pidPath)
		require.Error(t, err)
		assert.False(t, IsCurrentUnclipToken("tok"))
	})

	t.Run("symlink runtime dir", func(t *testing.T) {
		homeDir := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", homeDir)

		targetDir := t.TempDir()
		runDir := filepath.Dir(unclipPIDFile())
		require.NoError(t, os.Symlink(targetDir, runDir))

		err := writeUnclipPIDFile(unclipPIDFile(), 1234, "tok")
		require.Error(t, err)

		entries, err := os.ReadDir(targetDir)
		require.NoError(t, err)
		assert.Empty(t, slices.DeleteFunc(entries, func(os.DirEntry) bool { return false }))
	})
}
