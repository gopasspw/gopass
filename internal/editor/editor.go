// Package editor provides a simple wrapper around the EDITOR environment variable.
package editor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/tempfile"
	shellquote "github.com/kballard/go-shellquote"
)

const (
	editorCleanupTimeout = 15 * time.Second
)

var (
	// Stdin is exported for tests.
	Stdin io.Reader = os.Stdin
	// Stdout is exported for tests.
	Stdout io.Writer = os.Stdout
	// Stderr is exported for tests.
	Stderr io.Writer = os.Stderr

	vimProbeTimeout = 5 * time.Second
)

// Invoke will start the given editor and return the content.
func Invoke(ctx context.Context, editor string, content []byte) ([]byte, error) {
	if !ctxutil.IsTerminal(ctx) {
		return nil, fmt.Errorf("need terminal")
	}

	tmpfile, err := tempfile.New(ctx, "gopass-edit")
	if err != nil {
		return []byte{}, fmt.Errorf("failed to create tmpfile %s: %w", editor, err)
	}

	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), editorCleanupTimeout)
		defer cancel()

		if err := tmpfile.Remove(cleanupCtx); err != nil {
			color.Red("Failed to remove tempfile at %s: %s", tmpfile.Name(), err)
		}
	}()

	if _, err := tmpfile.Write(content); err != nil {
		return []byte{}, fmt.Errorf("failed to write tmpfile to start with %s %v: %w", editor, tmpfile.Name(), err)
	}

	if err := tmpfile.Close(); err != nil {
		return []byte{}, fmt.Errorf("failed to close tmpfile to start with %s %v: %w", editor, tmpfile.Name(), err)
	}

	edBin, edArgs, err := parseEditorCommand(editor, runtime.GOOS == "windows")
	if err != nil {
		return []byte{}, err
	}

	editor = edBin
	// Validate the editor binary actually exists before attempting to run it.
	if _, err := exec.LookPath(editor); err != nil {
		return []byte{}, fmt.Errorf("editor binary %q not found in PATH: %w", editor, err)
	}

	args := make([]string, 0, 8+len(edArgs))
	args = append(args, vimOptions(editor)...)
	args = append(args, edArgs...)
	args = append(args, tmpfile.Name())

	cmd := exec.CommandContext(ctx, editor, args...)
	cmd.Stdin = Stdin
	cmd.Stdout = Stdout
	cmd.Stderr = Stderr

	if err := cmd.Run(); err != nil {
		debug.Log("cmd: %s %+v - error: %+v", cmd.Path, cmd.Args, err)

		return []byte{}, fmt.Errorf("failed to run %s with %s file: %w", editor, tmpfile.Name(), err)
	}

	nContent, err := os.ReadFile(tmpfile.Name())
	if err != nil {
		return []byte{}, fmt.Errorf("failed to read from tmpfile: %w", err)
	}

	// enforce unix line endings in the password store.
	nContent = bytes.ReplaceAll(nContent, []byte("\r\n"), []byte("\n"))
	nContent = bytes.ReplaceAll(nContent, []byte("\r"), []byte("\n"))

	return nContent, nil
}

func parseEditorCommand(editor string, isWindows bool) (string, []string, error) {
	if isWindows {
		return parseWindowsEditorCommand(editor)
	}

	cmdArgs, err := shellquote.Split(editor)
	if err != nil {
		return "", nil, fmt.Errorf("failed to parse EDITOR command `%s`", editor)
	}

	if len(cmdArgs) == 0 {
		return "", nil, fmt.Errorf("empty EDITOR command")
	}

	return cmdArgs[0], cmdArgs[1:], nil
}

func parseWindowsEditorCommand(editor string) (string, []string, error) {
	trimmed := strings.TrimSpace(editor)
	if trimmed == "" {
		return "", nil, fmt.Errorf("empty EDITOR command")
	}

	// Preserve unquoted Windows executable paths containing spaces (e.g.
	// C:\Program Files\...\vim.exe) when the raw path resolves directly.
	if !strings.ContainsAny(trimmed, `"'`) {
		if _, err := exec.LookPath(trimmed); err == nil {
			return trimmed, []string{}, nil
		}
	}

	cmdArgs, err := splitWindowsArgs(trimmed)
	if err != nil {
		return "", nil, fmt.Errorf("failed to parse EDITOR command %q: %w", editor, err)
	}
	if len(cmdArgs) == 0 {
		return "", nil, fmt.Errorf("empty EDITOR command")
	}

	return cmdArgs[0], cmdArgs[1:], nil
}

// splitWindowsArgs splits a Windows command line following CommandLineToArgvW
// double-quote rules while preserving backslashes in file paths.
func splitWindowsArgs(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inQuotes := false
	inToken := false
	backslashes := 0

	flushBackslashes := func(n int) {
		for range n {
			cur.WriteByte('\\')
		}
	}

	for _, r := range s {
		if r == '\\' {
			backslashes++
			inToken = true

			continue
		}

		if r == '"' {
			flushBackslashes(backslashes / 2)
			if backslashes%2 == 1 {
				cur.WriteByte('"')
			} else {
				inQuotes = !inQuotes
			}
			backslashes = 0
			inToken = true

			continue
		}

		if backslashes > 0 {
			flushBackslashes(backslashes)
			backslashes = 0
		}

		if !inQuotes && unicode.IsSpace(r) {
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}

			continue
		}

		cur.WriteRune(r)
		inToken = true
	}

	if backslashes > 0 {
		flushBackslashes(backslashes)
	}

	if inQuotes {
		return nil, fmt.Errorf("unterminated double quote")
	}

	if inToken {
		args = append(args, cur.String())
	}

	return args, nil
}

type editorKind int

const (
	editorUnknown editorKind = iota
	editorVim
	editorNeovim
)

func vimOptions(editor string) []string {
	kind := detectEditorKind(editor)
	if kind == editorUnknown {
		return []string{}
	}

	stateOpt := "viminfo="
	if kind == editorNeovim {
		stateOpt = "shada="
	}

	setCmd := fmt.Sprintf(
		"silent! set noswapfile nobackup nowritebackup nomodeline | silent! set nomodelineexpr | silent! set noundofile | silent! set %s",
		stateOpt,
	)

	return []string{
		"-n",         // disable swap file
		"-i", "NONE", // disable viminfo / shada
		"--cmd", setCmd, // apply before vimrc and buffer/modeline load
		"-c", setCmd, // re-apply after vimrc in case user config re-enabled them
	}
}

func editorBaseName(p string) string {
	base := filepath.Base(p)
	if idx := strings.LastIndexByte(base, '\\'); idx >= 0 {
		base = base[idx+1:]
	}

	lower := strings.ToLower(base)
	for _, ext := range []string{".exe", ".bat", ".cmd"} {
		if trimmed, ok := strings.CutSuffix(lower, ext); ok {
			return trimmed
		}
	}

	return lower
}

// detectEditorKind tries to identify whether the given editor is Vim or Neovim.
func detectEditorKind(editor string) editorKind {
	resolved := resolveEditorPath(editor)
	base := editorBaseName(resolved)

	switch {
	case base == "nvim" || base == "neovim":
		return editorNeovim
	case base == "vi" || base == "vim" || base == "gvim" || base == "mvim" || strings.HasPrefix(base, "vim."):
		return probeVimVersion(resolved)
	default:
		debug.Log("Editor %s (%s) is not known to be vim compatible", editor, base)

		return editorUnknown
	}
}

func probeVimVersion(editorPath string) editorKind {
	ctx, cancel := context.WithTimeout(context.Background(), vimProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, editorPath, "--version")
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.CombinedOutput()
	if err != nil {
		debug.Log("failed to check %s --version: %s", cmd.Path, err)

		return editorUnknown
	}

	version := string(out)
	debug.Log("%s --version: %s", cmd.Path, version)

	if strings.Contains(version, "NVIM ") {
		return editorNeovim
	}
	if strings.Contains(version, "VIM - Vi IMproved") {
		return editorVim
	}

	return editorUnknown
}

// resolveEditorPath tries to resolve the final symlink destination of the editor binary.
// In practice the actual editor is often hidden behind several layers of indirection
// (e.g. /usr/bin/editor -> /etc/alternatives/editor -> /usr/bin/vim.basic or nvim)
// and we want to know which options are safe and effective to pass.
func resolveEditorPath(editor string) string {
	path, err := exec.LookPath(editor)
	if err != nil {
		debug.Log("failed to look up editor binary: %s", err)

		return editor
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		debug.Log("failed to resolve symlinks for %s: %s", path, err)

		return path
	}

	return resolved
}
