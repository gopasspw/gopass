//go:build !windows

package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/gopasspw/gopass/pkg/debug"
)

func (g *GPG) runDecrypt(ctx context.Context, ciphertext []byte) ([]byte, []string, string, []string, error) {
	statusR, statusW, err := os.Pipe()
	if err != nil {
		return nil, nil, g.binary, nil, err
	}

	args := make([]string, 0, len(g.args)+5)
	args = append(args, g.args...)
	args = append(args, "--status-fd", "3", "--decrypt")
	// Useful information may appear there
	if debug.IsEnabled() {
		args = append(args, "--verbose", "--verbose")
	}

	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Stdin = bytes.NewReader(ciphertext)
	buf := g.newOutputBuffer()
	cmd.Stdout = buf
	// Isolate --status-fd on fd 3 so human-readable stderr diagnostics cannot
	// mix with or spoof [GNUPG:] status lines.
	cmd.Stderr = io.MultiWriter(os.Stderr, debug.LogWriter)
	cmd.ExtraFiles = []*os.File{statusW}

	debug.V(1).Log("Running %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Start(); err != nil {
		_ = statusR.Close()
		_ = statusW.Close()

		return nil, nil, cmd.Path, cmd.Args, err
	}
	// Close the parent's write end immediately so statusR observes EOF once the
	// child exits.
	_ = statusW.Close()

	statusCh := make(chan []string, 1)
	go func() {
		defer func() {
			_ = statusR.Close()
		}()
		statusCh <- readStatusLines(statusR)
	}()

	waitErr := cmd.Wait()
	statusLines := <-statusCh
	if buf.exceeded {
		return nil, statusLines, cmd.Path, cmd.Args, fmt.Errorf("refusing to decrypt: %w", buf.err())
	}

	return buf.buf.Bytes(), statusLines, cmd.Path, cmd.Args, waitErr
}

func readStatusLines(r io.Reader) []string {
	var lines []string
	br := bufio.NewReaderSize(r, 8192)
	for {
		line, err := readBoundedLine(br, maxStatusLineLen)
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if rest, ok := strings.CutPrefix(trimmed, gpgStatusPrefix); ok {
				if len(lines) >= maxStatusLines {
					// Fail closed if status output exceeds the cap.
					lines = append(lines, "ERROR status_overflow 1")

					break
				}
				lines = append(lines, rest)
			}
		}
		if err != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, br)

	return lines
}

// readBoundedLine reads a single line up to maxLen bytes, discarding any
// remaining bytes through the newline so an oversized line cannot exhaust memory.
func readBoundedLine(br *bufio.Reader, maxLen int) (string, error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := br.ReadLine()
		if buf.Len() < maxLen {
			rem := maxLen - buf.Len()
			if len(chunk) > rem {
				chunk = chunk[:rem]
			}
			buf.Write(chunk)
		}
		if err != nil {
			return buf.String(), err
		}
		if !isPrefix {
			return buf.String(), nil
		}
	}
}
