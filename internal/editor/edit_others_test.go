//go:build !windows

package editor

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestEditor(t *testing.T) {
	// necessary for setting up the env
	u := gptest.NewGUnitTester(t)
	assert.NotNil(t, u)

	ctx := config.NewContextInMemory()
	touch, err := exec.LookPath("touch")
	require.NoError(t, err, os.Getenv("PATH"))

	want := "foobar"
	out, err := Invoke(ctx, touch, []byte(want))
	require.NoError(t, err)
	if string(out) != want {
		t.Errorf("%q != %q", string(out), want)
	}
}

// runWithFlags executes a function inside a cli.Command action so that flags are parsed.
func runWithFlags(flags map[string]string, fn func(context.Context, *cli.Command)) {
	cliFlags := make([]cli.Flag, 0, len(flags))
	args := make([]string, 0, len(flags)+1)
	args = append(args, "test")
	for k, v := range flags {
		cliFlags = append(cliFlags, &cli.StringFlag{Name: k})
		args = append(args, "--"+k+"="+v)
	}
	cmd := &cli.Command{
		Flags: cliFlags,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			fn(ctx, cmd)

			return nil
		},
	}
	_ = cmd.Run(context.Background(), args)
}

func TestGetEditor(t *testing.T) {
	t.Setenv("EDITOR", "")
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	t.Run("--editor=fooed", func(t *testing.T) {
		var got string
		runWithFlags(map[string]string{"editor": "fooed"}, func(ctx context.Context, cmd *cli.Command) {
			got = Path(ctx, cmd)
		})
		assert.Equal(t, "fooed", got)
	})

	t.Run("/usr/bin/editor", func(t *testing.T) {
		var got string
		runWithFlags(nil, func(ctx context.Context, cmd *cli.Command) {
			got = Path(ctx, cmd)
		})
		pathed, err := exec.LookPath("editor")
		if err == nil {
			assert.Equal(t, pathed, got)
		}
	})

	t.Run("EDITOR", func(t *testing.T) {
		t.Setenv("EDITOR", "fooenv")
		var got string
		runWithFlags(nil, func(ctx context.Context, cmd *cli.Command) {
			got = Path(ctx, cmd)
		})
		assert.Equal(t, "fooenv", got)
	})

	t.Run("vi", func(t *testing.T) {
		t.Setenv("PATH", "/tmp")
		var got string
		runWithFlags(nil, func(ctx context.Context, cmd *cli.Command) {
			got = Path(ctx, cmd)
		})
		assert.Equal(t, "vi", got)
	})
}

func writeFakeEditor(t *testing.T, dir, name, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o700))

	return p
}

func TestVimOptions(t *testing.T) {
	td := t.TempDir()

	nvimBin := writeFakeEditor(t, td, "nvim", `echo "NVIM v0.10.2"`)
	nvimExe := writeFakeEditor(t, td, "nvim.exe", `echo "NVIM v0.10.2"`)
	neovimBin := writeFakeEditor(t, td, "neovim", `echo "NVIM v0.10.2"`)
	vimBin := writeFakeEditor(t, td, "vim", `echo "VIM - Vi IMproved 9.1"`)
	vimExe := writeFakeEditor(t, td, "vim.exe", `echo "VIM - Vi IMproved 9.1"`)
	vimBasicBin := writeFakeEditor(t, td, "vim.basic", `echo "VIM - Vi IMproved 9.1"`)
	viWrapperNvim := writeFakeEditor(t, td, "vi", `echo "NVIM v0.10.2"`)

	nviDir := t.TempDir()
	nviBin := writeFakeEditor(t, nviDir, "vi", `echo "Version 1.81.6 (nvi)"`)

	nanoBin := writeFakeEditor(t, td, "nano", `echo "should not be executed" >&2; exit 1`)

	// Symlink chains:
	//   editor -> alt-editor -> vim.basic
	//   vi-to-nvim -> nvim
	altLink := filepath.Join(td, "alt-editor")
	require.NoError(t, os.Symlink(vimBasicBin, altLink))
	editorLink := filepath.Join(td, "editor")
	require.NoError(t, os.Symlink(altLink, editorLink))

	viToNvim := filepath.Join(td, "vi-to-nvim")
	require.NoError(t, os.Symlink(nvimBin, viToNvim))

	wantNvimSet := "silent! set noswapfile nobackup nowritebackup nomodeline | silent! set nomodelineexpr | silent! set noundofile | silent! set shada="
	wantVimSet := "silent! set noswapfile nobackup nowritebackup nomodeline | silent! set nomodelineexpr | silent! set noundofile | silent! set viminfo="
	wantNvim := []string{
		"-n",
		"-i", "NONE",
		"--cmd", wantNvimSet,
		"-c", wantNvimSet,
	}
	wantVim := []string{
		"-n",
		"-i", "NONE",
		"--cmd", wantVimSet,
		"-c", wantVimSet,
	}

	t.Run("nvim", func(t *testing.T) {
		assert.Equal(t, wantNvim, vimOptions(nvimBin))
	})

	t.Run("nvim.exe", func(t *testing.T) {
		assert.Equal(t, wantNvim, vimOptions(nvimExe))
	})

	t.Run("windows path nvim.exe", func(t *testing.T) {
		assert.Equal(t, wantNvim, vimOptions(`C:\Program Files\Neovim\bin\NVIM.EXE`))
	})

	t.Run("neovim", func(t *testing.T) {
		assert.Equal(t, wantNvim, vimOptions(neovimBin))
	})

	t.Run("vim", func(t *testing.T) {
		assert.Equal(t, wantVim, vimOptions(vimBin))
	})

	t.Run("vim.exe", func(t *testing.T) {
		assert.Equal(t, wantVim, vimOptions(vimExe))
	})

	t.Run("symlink chain to vim.basic", func(t *testing.T) {
		assert.Equal(t, wantVim, vimOptions(editorLink))
	})

	t.Run("symlink to nvim", func(t *testing.T) {
		assert.Equal(t, wantNvim, vimOptions(viToNvim))
	})

	t.Run("vi wrapper calling nvim", func(t *testing.T) {
		assert.Equal(t, wantNvim, vimOptions(viWrapperNvim))
	})

	t.Run("nvi is not vim compatible", func(t *testing.T) {
		assert.Empty(t, vimOptions(nviBin))
	})

	t.Run("non-vim editor gets no options", func(t *testing.T) {
		assert.Empty(t, vimOptions(nanoBin))
	})
}

func TestInvokePassesNvimSecurityFlags(t *testing.T) {
	u := gptest.NewGUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	argsFile := filepath.Join(td, "args.txt")
	nvimBin := writeFakeEditor(t, td, "nvim", fmt.Sprintf(`printf '%%s\n' "$@" > %q`, argsFile))

	ctx := config.NewContextInMemory()
	out, err := Invoke(ctx, nvimBin, []byte("secret-value\n"))
	require.NoError(t, err)
	assert.Equal(t, "secret-value\n", string(out))

	rawArgs, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	gotArgs := strings.Split(strings.TrimRight(string(rawArgs), "\n"), "\n")
	require.GreaterOrEqual(t, len(gotArgs), 8)
	assert.Equal(t, "-n", gotArgs[0])
	assert.Equal(t, "-i", gotArgs[1])
	assert.Equal(t, "NONE", gotArgs[2])
	assert.Equal(t, "--cmd", gotArgs[3])
	assert.Contains(t, gotArgs[4], "noswapfile")
	assert.Contains(t, gotArgs[4], "nobackup")
	assert.Contains(t, gotArgs[4], "nowritebackup")
	assert.Contains(t, gotArgs[4], "nomodeline")
	assert.Contains(t, gotArgs[4], "nomodelineexpr")
	assert.Contains(t, gotArgs[4], "noundofile")
	assert.Contains(t, gotArgs[4], "shada=")
	assert.Equal(t, "-c", gotArgs[5])
	assert.Equal(t, gotArgs[4], gotArgs[6])
}

func TestProbeVimVersionTimeout(t *testing.T) {
	origTimeout := vimProbeTimeout
	vimProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() {
		vimProbeTimeout = origTimeout
	})

	td := t.TempDir()
	hangingVi := writeFakeEditor(t, td, "vi", `sleep 10`)

	start := time.Now()
	kind := probeVimVersion(hangingVi)
	elapsed := time.Since(start)

	assert.Equal(t, editorUnknown, kind)
	assert.Less(t, elapsed, 3*time.Second, "probeVimVersion must time out promptly on a hanging binary")
}

func TestInvokeRemovesTempfileOnCancel(t *testing.T) {
	u := gptest.NewGUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	pathFile := filepath.Join(td, "tmpfile.path")
	// Record the tempfile path passed by Invoke, then sleep until killed by context cancel.
	slowEditor := writeFakeEditor(t, td, "slowed", fmt.Sprintf(`printf '%%s' "$1" > %q; sleep 10`, pathFile))

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	go func() {
		// Wait for the editor to write the tempfile path, then cancel. On macOS
		// it only starts after a ramdisk was created, which can take seconds.
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if data, err := os.ReadFile(pathFile); err == nil && len(data) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()

	_, err := Invoke(ctx, slowEditor, []byte("secret-value\n"))
	require.Error(t, err)

	rawPath, readErr := os.ReadFile(pathFile)
	require.NoError(t, readErr)
	tmpPath := strings.TrimSpace(string(rawPath))
	require.NotEmpty(t, tmpPath)

	_, statErr := os.Stat(tmpPath)
	assert.True(t, os.IsNotExist(statErr), "tempfile %s must be removed even when ctx is cancelled", tmpPath)
	_, dirStatErr := os.Stat(filepath.Dir(tmpPath))
	assert.True(t, os.IsNotExist(dirStatErr), "tempdir %s must be removed even when ctx is cancelled", filepath.Dir(tmpPath))
}

func TestInvokeVimDisablesModelines(t *testing.T) {
	vimPath, err := exec.LookPath("vim")
	if err != nil {
		t.Skip("vim not installed")
	}

	u := gptest.NewGUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	outFile := filepath.Join(td, "tabstop.txt")

	origStdout, origStderr := Stdout, Stderr
	Stdout, Stderr = io.Discard, io.Discard
	t.Cleanup(func() {
		Stdout, Stderr = origStdout, origStderr
	})

	// Secret contains an attacker-supplied Vim modeline trying to set tabstop=77.
	secret := "password123\n# vim: set ts=77:\n"
	editorCmd := fmt.Sprintf(`%s -u NONE -c 'call writefile([string(&tabstop), string(&modeline)], %q)' -c q!`, vimPath, outFile)

	ctx := config.NewContextInMemory()
	_, err = Invoke(ctx, editorCmd, []byte(secret))
	require.NoError(t, err)

	got, err := os.ReadFile(outFile)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	require.Len(t, lines, 2)
	assert.NotEqual(t, "77", lines[0], "modeline must not modify buffer options")
	assert.Equal(t, "0", lines[1], "modeline option must be disabled")
}

func TestInvokeVimNoLeakFiles(t *testing.T) {
	vimPath, err := exec.LookPath("vim")
	if err != nil {
		t.Skip("vim not installed")
	}

	u := gptest.NewGUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	swapDir := filepath.Join(td, "swap")
	backupDir := filepath.Join(td, "backup")
	undoDir := filepath.Join(td, "undo")
	for _, d := range []string{swapDir, backupDir, undoDir} {
		require.NoError(t, os.MkdirAll(d, 0o700))
	}

	vimrc := filepath.Join(td, "vimrc")
	vimrcContent := fmt.Sprintf(
		"set swapfile\nset directory=%s//\nset backup\nset backupdir=%s//\nset writebackup\nset undofile\nset undodir=%s//\n",
		swapDir, backupDir, undoDir,
	)
	require.NoError(t, os.WriteFile(vimrc, []byte(vimrcContent), 0o600))

	// Suppress vim's non-TTY terminal warnings and escape sequences in test output.
	origStdout, origStderr := Stdout, Stderr
	Stdout, Stderr = io.Discard, io.Discard
	t.Cleanup(func() {
		Stdout, Stderr = origStdout, origStderr
	})

	// Configure vim to edit and save the file, then quit.
	editorCmd := fmt.Sprintf("%s -u %s -c 'normal oedited' -c wq", vimPath, vimrc)

	ctx := config.NewContextInMemory()
	got, err := Invoke(ctx, editorCmd, []byte("initial\n"))
	require.NoError(t, err)
	assert.Equal(t, "initial\nedited\n", string(got))

	for _, d := range []string{swapDir, backupDir, undoDir} {
		entries, err := os.ReadDir(d)
		require.NoError(t, err)
		assert.Empty(t, entries, "expected no leaked files in %s", d)
	}
}
