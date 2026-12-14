package clipboard

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gopasspw/clipboard"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/mitchellh/go-ps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	// clearClip starts os.Args[0] as the unclip helper, which is this test
	// binary. Exit at once instead of running the tests again in the background.
	if len(os.Args) > 1 && os.Args[1] == "unclip" {
		os.Exit(0)
	}

	os.Exit(m.Run())
}

func TestNotExistingClipboardCopyCommand(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_CLIPBOARD_COPY_CMD", "not_existing_command")

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	defer cancel()

	maybeErr := CopyTo(ctx, "foo", []byte("bar"), 1)
	require.Error(t, maybeErr)
	assert.Contains(t, maybeErr.Error(), "\"not_existing_command\": executable file not found")
}

func TestClipboardCommandName(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_CLIPBOARD_COPY_CMD", "not_existing_command")
	t.Setenv("GOPASS_CLIPBOARD_CLEAR_CMD", "not_existing_command")

	ctx := config.NewContextInMemory()

	for _, name := range []string{"--option", "-x", "foo\nbar", "foo\x1bbar"} {
		err := CopyTo(ctx, name, []byte("bar"), 1)
		require.ErrorContains(t, err, "starts with a dash", "CopyTo(%q)", name)

		err = Clear(ctx, name, "checksum", false)
		require.ErrorContains(t, err, "starts with a dash", "Clear(%q)", name)
	}
}

func TestUnsupportedCopyToClipboard(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	defer cancel()

	clipboard.ForceUnsupported = true

	buf := &bytes.Buffer{}
	out.Stderr = buf

	require.NoError(t, CopyTo(ctx, "foo", []byte("bar"), 1))
	assert.Contains(t, buf.String(), "WARNING")
}

func TestClearClipboard(t *testing.T) {
	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	require.NoError(t, clearClip(ctx, "foo", []byte("bar"), 0))
	cancel()
	time.Sleep(50 * time.Millisecond)
}

func BenchmarkWalkProc(b *testing.B) {
	for b.Loop() {
		_ = filepath.Walk("/proc", func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if strings.Count(path, "/") != 3 {
				return nil
			}
			if !strings.HasSuffix(path, "/status") {
				return nil
			}
			pid, err := strconv.Atoi(path[6:strings.LastIndex(path, "/")])
			if err != nil {
				return nil
			}
			walkFn(pid, func(int) {})

			return nil
		})
	}
}

func BenchmarkListProc(b *testing.B) {
	for b.Loop() {
		procs, err := ps.Processes()
		if err != nil {
			b.Fatalf("err: %s", err)
		}

		for _, proc := range procs {
			walkFn(proc.Pid(), func(int) {})
		}
	}
}

func TestCopyToStripsFormattingFromName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	// The script reads all of stdin, so the write never hits a closed pipe.
	script := filepath.Join(t.TempDir(), "copy")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o700))
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_CLIPBOARD_COPY_CMD", script)

	stdout := &bytes.Buffer{}
	ctx := out.WithWriter(config.NewContextInMemory(), stdout, &bytes.Buffer{})

	// The copy command refuses control characters, bidi overrides reach the notice.
	require.NoError(t, CopyTo(ctx, "foo\u202ebar%s", []byte("bar"), 0))
	assert.Contains(t, stdout.String(), "foobar%s to clipboard.")
	assert.NotContains(t, stdout.String(), "\u202e")
}
