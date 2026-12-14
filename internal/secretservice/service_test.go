//go:build linux

package secretservice

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"os/exec"
	"slices"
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

// recordingStore holds a single item and records every item lookup.
type recordingStore struct {
	Store
	item    string
	lookups []string
}

func (r *recordingStore) GetItem(_ context.Context, _, id string) (*ItemData, error) {
	r.lookups = append(r.lookups, id)
	if id != r.item {
		return nil, errors.New("no such item")
	}

	return &ItemData{}, nil
}

func TestResolveCollectionNameItemPath(t *testing.T) {
	encoded := func(item string) dbus.ObjectPath {
		return dbus.ObjectPath(collectionPathPrefix + "default/x" + hex.EncodeToString([]byte(item)))
	}

	for _, tc := range []struct {
		name       string
		path       dbus.ObjectPath
		want       string
		wantErr    bool
		wantLookup []string
	}{
		{
			name:       "plain item",
			path:       collectionPathPrefix + "default/login",
			want:       "default",
			wantLookup: []string{"login"},
		},
		{
			name:       "encoded item",
			path:       encoded("login"),
			want:       "default",
			wantLookup: []string{"login"},
		},
		{
			name:       "missing item",
			path:       collectionPathPrefix + "default/other",
			wantErr:    true,
			wantLookup: []string{"other"},
		},
		{name: "parent directory", path: encoded(".."), wantErr: true},
		{name: "current directory", path: encoded("."), wantErr: true},
		{name: "item outside the collection", path: encoded("../../other/secret"), wantErr: true},
		{name: "nested item", path: encoded("sub/item"), wantErr: true},
		{name: "reserved name", path: encoded("_meta"), wantErr: true},
		{
			name:    "path outside the service",
			path:    "/org/example/default/login",
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingStore{item: "login"}
			s := &Service{store: store}

			got, err := s.resolveCollectionName(context.Background(), tc.path)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("resolveCollectionName(%q) = %q, %v, want %q, error = %t", tc.path, got, err, tc.want, tc.wantErr)
			}
			if !slices.Equal(store.lookups, tc.wantLookup) {
				t.Errorf("resolveCollectionName(%q) looked up items %q, want %q", tc.path, store.lookups, tc.wantLookup)
			}
		})
	}
}
