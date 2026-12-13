//go:build linux

package secretservice

import (
	"bufio"
	"os/exec"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// privateBus starts a throwaway D-Bus session bus and returns its address.
func privateBus(t *testing.T) string {
	t.Helper()

	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skipf("dbus-daemon not available: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "dbus-daemon", "--session", "--nofork", "--print-address")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	addr, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)

	return strings.TrimSpace(addr)
}

func TestStartNameTaken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		want    string
	}{
		{name: "without replace", replace: false, want: "use --replace to take it over"},
		{name: "replace refused", replace: true, want: "does not allow replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := privateBus(t)

			// The current owner does not set NameFlagAllowReplacement.
			owner, err := dbus.Connect(addr)
			require.NoError(t, err)
			t.Cleanup(func() { _ = owner.Close() })

			reply, err := owner.RequestName(ServiceName, dbus.NameFlagDoNotQueue)
			require.NoError(t, err)
			require.Equal(t, dbus.RequestNameReplyPrimaryOwner, reply)

			conn, err := dbus.Connect(addr)
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })

			svc := &Service{
				conn:         conn,
				store:        newTestStore(),
				sessionStore: newKeyringStore(),
				cfg:          Config{Prefix: "secret-service", Replace: tc.replace},
				m:            mapper{prefix: "secret-service"},
				sessions:     newSessionManager(conn),
				collections:  make(map[string]*Collection),
				items:        make(map[string]*Item),
			}

			err = svc.Start(t.Context())
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}
