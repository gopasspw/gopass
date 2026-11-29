//go:build linux

package tests

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestShowRenewExpiredTerminal(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()
	ts.initStore()
	const name = "github.com/work"
	const oldToken = "OldSyntheticToken!123456"
	const newToken = "NewSyntheticToken!987654"
	content := oldToken + "\nexpire: 2000-01-01\nissuer: example\n"
	for _, tc := range []struct {
		name   string
		expiry string
		valid  bool
	}{
		{name: "renewal", expiry: "2099-01-01", valid: true},
		{name: "reject expired replacement", expiry: "2000-01-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ts.runCmd([]string{ts.Binary, "insert", "--force", name}, []byte(content))
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, ts.Binary, "show", "--renew-expired", "--password", name)
			cmd.Dir = ts.workDir()
			terminal, err := pty.Start(cmd)
			require.NoError(t, err)
			defer func() { require.NoError(t, terminal.Close()) }()
			var transcript strings.Builder
			readUntil := func(marker string) {
				t.Helper()
				var tail strings.Builder
				for !strings.Contains(tail.String(), marker) {
					var b [1]byte
					_, err := terminal.Read(b[:])
					require.NoError(t, err, "terminal closed before expected prompt")
					tail.WriteByte(b[0])
					transcript.WriteByte(b[0])
				}
			}
			for _, marker := range []string{"Enter replacement token for " + name + ": ", "Retype replacement token for " + name + ": "} {
				readUntil(marker)
				require.Eventually(t, func() bool {
					state, err := unix.IoctlGetTermios(int(terminal.Fd()), unix.TCGETS)

					return err == nil && state.Lflag&unix.ECHO == 0
				}, time.Second, time.Millisecond, "token prompt must disable terminal echo")
				_, err = terminal.WriteString(newToken + "\n")
				require.NoError(t, err)
			}
			readUntil("New provider expiry (YYYY-MM-DD or RFC3339) []: ")
			_, err = terminal.WriteString(tc.expiry + "\n")
			require.NoError(t, err)
			output, readErr := io.ReadAll(terminal)
			if readErr != nil && !errors.Is(readErr, syscall.EIO) {
				require.NoError(t, readErr)
			}
			transcript.Write(output)
			err = cmd.Wait()
			assert.NotContains(t, transcript.String(), oldToken)
			if tc.valid {
				require.NoError(t, err)
				assert.Equal(t, 1, strings.Count(transcript.String(), newToken), "new token is printed once after saving, never echoed as input")
			} else {
				require.Error(t, err)
				assert.NotContains(t, transcript.String(), newToken)
			}
			stored, err := ts.run("show -o " + name)
			require.NoError(t, err)
			if tc.valid {
				assert.Equal(t, newToken, stored)
			} else {
				assert.Equal(t, oldToken, stored)
			}
			issuer, err := ts.run("show " + name + " issuer")
			require.NoError(t, err)
			assert.Equal(t, "example", issuer)
		})
	}
}
