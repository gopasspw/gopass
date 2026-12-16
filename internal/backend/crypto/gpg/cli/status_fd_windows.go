//go:build windows

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/gopasspw/gopass/pkg/debug"
)

func (g *GPG) runDecrypt(ctx context.Context, ciphertext []byte) ([]byte, []string, string, []string, error) {
	args := make([]string, 0, len(g.args)+5)
	args = append(args, g.args...)
	args = append(args, "--status-fd", "2", "--decrypt")
	// Useful information may appear there
	if debug.IsEnabled() {
		args = append(args, "--verbose", "--verbose")
	}

	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Stdin = bytes.NewReader(ciphertext)
	statusFilter := &gpgStatusFilter{dst: os.Stderr}
	cmd.Stderr = io.MultiWriter(debug.LogWriter, statusFilter)
	buf := g.newOutputBuffer()
	cmd.Stdout = buf

	debug.V(1).Log("Running %s %+v", cmd.Path, cmd.Args)
	err := cmd.Run()
	_ = statusFilter.Flush()
	if buf.exceeded {
		return nil, statusFilter.status, cmd.Path, cmd.Args, fmt.Errorf("refusing to decrypt: %w", buf.err())
	}

	return buf.buf.Bytes(), statusFilter.status, cmd.Path, cmd.Args, err
}
