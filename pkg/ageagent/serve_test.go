package ageagent

import (
	"bytes"
	"os"
	"testing"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/stretchr/testify/require"
)

func TestServeStartupFailure(t *testing.T) {
	// Block creation of the runtime directory so Serve returns before listening.
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	require.NoError(t, os.WriteFile(appdir.UserRuntime(), nil, 0o600))

	var stdout, stderr bytes.Buffer
	err := Serve(out.WithWriter(t.Context(), &stdout, &stderr))
	require.ErrorContains(t, err, "failed to create age agent")
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "Starting age agent")
}
