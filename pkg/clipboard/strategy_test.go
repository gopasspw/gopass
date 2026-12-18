package clipboard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/pwschemes/argon2id"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithUnclipStrategyReplacesSelfExec(t *testing.T) {
	origExec := execCommand
	origExe := osExecutable
	t.Cleanup(func() {
		execCommand = origExec
		osExecutable = origExe
	})

	execCalled := false
	exeCalled := false
	execCommand = func(name string, args ...string) *exec.Cmd {
		execCalled = true

		return origExec(name, args...)
	}
	osExecutable = func() (string, error) {
		exeCalled = true

		return origExe()
	}

	var gotReq UnclipRequest
	strategy := UnclipStrategyFunc(func(_ context.Context, req UnclipRequest) error {
		gotReq = req

		return nil
	})

	ctx := WithUnclipStrategy(config.NewContextInMemory(), strategy)
	const secret = "s3cr3t-password-value"
	require.NoError(t, clearClip(ctx, "work/prod", []byte(secret), 30))

	assert.False(t, execCalled, "custom UnclipStrategy must not spawn subprocess")
	assert.False(t, exeCalled, "custom UnclipStrategy must not resolve os.Executable")
	assert.Equal(t, "work/prod", gotReq.Name)
	assert.Equal(t, 30, gotReq.Timeout)
	assert.NotEqual(t, secret, gotReq.Checksum)
	assert.NotContains(t, gotReq.Checksum, secret)

	match, err := argon2id.Validate(secret, gotReq.Checksum)
	require.NoError(t, err)
	assert.True(t, match, "checksum must validate against copied secret")

	safe := gotReq.SafeStr()
	assert.NotContains(t, safe, gotReq.Checksum)
	assert.NotContains(t, safe, secret)
	assert.Contains(t, safe, "(elided)")
}

func TestWithUnclipStrategyErrorAndCopyToTimeoutSemantics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper")
	}

	script := filepath.Join(t.TempDir(), "copy-noop.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o700))
	t.Setenv("GOPASS_CLIPBOARD_COPY_CMD", script)
	t.Setenv("GOPASS_NO_NOTIFY", "true")

	buf := &bytes.Buffer{}
	ctx := out.WithWriter(config.NewContextInMemory(), buf, buf)

	t.Run("timeout < 1 skips strategy", func(t *testing.T) {
		called := false
		sCtx := WithUnclipStrategy(ctx, UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
			called = true

			return nil
		}))

		require.NoError(t, CopyTo(sCtx, "work/db", []byte("pw"), 0))
		assert.False(t, called)
	})

	t.Run("strategy error propagates", func(t *testing.T) {
		boom := errors.New("scheduler unavailable")
		sCtx := WithUnclipStrategy(ctx, UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
			return boom
		}))

		err := CopyTo(sCtx, "work/db", []byte("pw"), 15)
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
	})
}

func TestSetDefaultUnclipStrategyPrecedence(t *testing.T) {
	t.Cleanup(func() {
		SetDefaultUnclipStrategy(nil)
	})

	var (
		defaultCalls int
		ctxCalls     int
	)
	SetDefaultUnclipStrategy(UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
		defaultCalls++

		return nil
	}))

	baseCtx := config.NewContextInMemory()
	require.NoError(t, clearClip(baseCtx, "a", []byte("pw"), 10))
	assert.Equal(t, 1, defaultCalls)
	assert.Equal(t, 0, ctxCalls)

	overrideCtx := WithUnclipStrategy(baseCtx, UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
		ctxCalls++

		return nil
	}))
	require.NoError(t, clearClip(overrideCtx, "b", []byte("pw"), 10))
	assert.Equal(t, 1, defaultCalls)
	assert.Equal(t, 1, ctxCalls)

	// Passing nil clears context override and falls back to package default.
	clearedCtx := WithUnclipStrategy(overrideCtx, nil)
	require.NoError(t, clearClip(clearedCtx, "c", []byte("pw"), 10))
	assert.Equal(t, 2, defaultCalls)
	assert.Equal(t, 1, ctxCalls)
}

func TestWithUnclipArgsCustomizesDetachedExec(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", homeDir)
	t.Setenv("GOPASS_AGE_PASSWORD", "must-not-leak")
	waitForSpawnedProcesses(t)

	realExe, err := os.Executable()
	require.NoError(t, err)

	origExec := execCommand
	origExe := osExecutable
	t.Cleanup(func() {
		execCommand = origExec
		osExecutable = origExe
	})

	osExecutable = func() (string, error) {
		return realExe, nil
	}

	var (
		gotName    string
		gotArgs    []string
		spawnedCmd *exec.Cmd
	)
	execCommand = func(name string, args ...string) *exec.Cmd {
		gotName = name
		gotArgs = append([]string(nil), args...)
		spawnedCmd = exec.Command(realExe, "-test.list=^$")

		return spawnedCmd
	}

	ctx := WithUnclipArgs(config.NewContextInMemory(), func(timeout int) ([]string, error) {
		return []string{"--unclip", "--timeout", strconv.Itoa(timeout)}, nil
	})

	require.NoError(t, clearClip(ctx, "gui/secret", []byte("gui-pw"), 25))
	require.NotNil(t, spawnedCmd)

	assert.Equal(t, realExe, gotName)
	assert.Equal(t, []string{"--unclip", "--timeout", "25"}, gotArgs)
	assert.Contains(t, spawnedCmd.Env, "GOPASS_UNCLIP_NAME=gui/secret")

	var hasChecksum, hasToken bool
	for _, kv := range spawnedCmd.Env {
		assert.False(t, strings.HasPrefix(kv, "GOPASS_AGE_PASSWORD="))
		if strings.HasPrefix(kv, "GOPASS_UNCLIP_CHECKSUM=") {
			hasChecksum = true
			assert.NotContains(t, kv, "gui-pw")
		}
		if tok, ok := strings.CutPrefix(kv, "GOPASS_UNCLIP_TOKEN="); ok && tok != "" {
			hasToken = true
			assert.True(t, IsCurrentUnclipToken(tok))
			RemoveUnclipPIDFile(tok)
		}
	}
	assert.True(t, hasChecksum)
	assert.True(t, hasToken)
}

func TestScheduleDetachedUnclipValidationAndCancellation(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", homeDir)

	origExec := execCommand
	t.Cleanup(func() {
		execCommand = origExec
	})
	execCalled := false
	execCommand = func(name string, args ...string) *exec.Cmd {
		execCalled = true

		return origExec(name, args...)
	}

	hash, err := argon2id.Generate("secret", 0)
	require.NoError(t, err)

	t.Run("canceled context in clearClip", func(t *testing.T) {
		ctx, cancel := context.WithCancel(config.NewContextInMemory())
		cancel()

		strategyCalled := false
		ctx = WithUnclipStrategy(ctx, UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
			strategyCalled = true

			return nil
		}))

		err := clearClip(ctx, "work/a", []byte("pw"), 10)
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, strategyCalled)
		assert.False(t, execCalled)
	})

	t.Run("canceled context in ScheduleDetachedUnclip", func(t *testing.T) {
		ctx, cancel := context.WithCancel(config.NewContextInMemory())
		cancel()

		err := ScheduleDetachedUnclip(ctx, UnclipRequest{Name: "a", Checksum: hash, Timeout: 10})
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, execCalled)
	})

	t.Run("negative timeout rejected", func(t *testing.T) {
		err := ScheduleDetachedUnclip(config.NewContextInMemory(), UnclipRequest{
			Name:     "a",
			Checksum: hash,
			Timeout:  -1,
		})
		require.Error(t, err)
		assert.False(t, execCalled)
	})

	t.Run("empty checksum rejected", func(t *testing.T) {
		err := ScheduleDetachedUnclip(config.NewContextInMemory(), UnclipRequest{
			Name:     "a",
			Checksum: "",
			Timeout:  10,
		})
		require.Error(t, err)
		assert.False(t, execCalled)
	})

	t.Run("WithUnclipArgs error aborts before pidfile or spawn", func(t *testing.T) {
		boom := errors.New("bad args")
		ctx := WithUnclipArgs(config.NewContextInMemory(), func(int) ([]string, error) {
			return nil, boom
		})

		err := ScheduleDetachedUnclip(ctx, UnclipRequest{Name: "a", Checksum: hash, Timeout: 10})
		require.ErrorIs(t, err, boom)
		assert.False(t, execCalled)
		_, statErr := os.Lstat(unclipPIDFile())
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("WithUnclipArgs empty slice rejected", func(t *testing.T) {
		ctx := WithUnclipArgs(config.NewContextInMemory(), func(int) ([]string, error) {
			return nil, nil
		})

		err := ScheduleDetachedUnclip(ctx, UnclipRequest{Name: "a", Checksum: hash, Timeout: 10})
		require.Error(t, err)
		assert.False(t, execCalled)
	})

	t.Run("WithUnclipArgs control char rejected", func(t *testing.T) {
		ctx := WithUnclipArgs(config.NewContextInMemory(), func(int) ([]string, error) {
			return []string{"--unclip", "--timeout", "10\x00evil"}, nil
		})

		err := ScheduleDetachedUnclip(ctx, UnclipRequest{Name: "a", Checksum: hash, Timeout: 10})
		require.Error(t, err)
		assert.False(t, execCalled)
	})
}

func TestUnclipStrategyConcurrent(t *testing.T) {
	t.Cleanup(func() {
		SetDefaultUnclipStrategy(nil)
	})

	var count atomic.Int64
	noop := UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
		count.Add(1)

		return nil
	})
	SetDefaultUnclipStrategy(noop)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 50 {
				if i%2 == 0 {
					SetDefaultUnclipStrategy(noop)
				} else {
					SetDefaultUnclipStrategy(UnclipStrategyFunc(func(context.Context, UnclipRequest) error {
						count.Add(1)

						return nil
					}))
				}
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			ctx := config.NewContextInMemory()
			for i := range 25 {
				callCtx := ctx
				if i%2 == 0 {
					callCtx = WithUnclipStrategy(ctx, noop)
				}
				assert.NoError(t, clearClip(callCtx, "concurrent/secret", []byte("pw"), 10))
			}
		})
	}
	wg.Wait()

	assert.Equal(t, int64(100), count.Load())
}
