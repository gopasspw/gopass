package age

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureOutput redirects gopass's stdout and stderr and the terminal prompts for one test.
func captureOutput(t *testing.T, stdin string) (*bytes.Buffer, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()

	stdout, stderr, prompts := &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}
	oldOut, oldErr := out.Stdout, out.Stderr
	oldIn, oldPrompts := termio.Stdin, termio.Stderr
	out.Stdout, out.Stderr = stdout, stderr
	termio.Stdin, termio.Stderr = strings.NewReader(stdin), prompts
	t.Cleanup(func() {
		out.Stdout, out.Stderr = oldOut, oldErr
		termio.Stdin, termio.Stderr = oldIn, oldPrompts
	})

	return stdout, stderr, prompts
}

func TestPluginDisplayMessageGoesToStderr(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	stdout, stderr, _ := captureOutput(t, "")

	require.NoError(t, pluginTerminalUI.DisplayMessage("fido2-hmac", "Please touch your token"))

	assert.Empty(t, stdout.String(), "a plugin message on stdout ends up in the output of gopass show")
	assert.Contains(t, stderr.String(), "fido2-hmac plugin: Please touch your token")
}

func TestPluginSecretStdinFallback(t *testing.T) {
	t.Setenv("GOPASS_AGE_STDIN_PASSPHRASE", "true")
	stdout, stderr, _ := captureOutput(t, "123456\n")
	ctx := ctxutil.WithTerminal(context.Background(), false)

	pin, err := pluginSecret(ctx, "fido2-hmac", "Enter the PIN of your token")
	require.NoError(t, err)

	assert.Equal(t, "123456", pin)
	assert.Contains(t, stderr.String(), "age-plugin-fido2-hmac: Enter the PIN of your token")
	assert.Empty(t, stdout.String())
}

func TestPluginRequestValueSecretReadsStdinWhenOverridden(t *testing.T) {
	t.Setenv("GOPASS_AGE_STDIN_PASSPHRASE", "true")
	_, stderr, _ := captureOutput(t, "246810\n")

	// Through the callback itself, which hands pluginSecret a bare context.
	pin, err := pluginTerminalUI.RequestValue("fido2-hmac", "Enter the PIN of your token", true)
	require.NoError(t, err)

	assert.Equal(t, "246810", pin)
	assert.Contains(t, stderr.String(), "age-plugin-fido2-hmac: Enter the PIN of your token")
}

func TestPluginSecretWithoutPinentryFallsBackToTerminal(t *testing.T) {
	// No pinentry on PATH and no gpg-agent.conf naming one; os.UserHomeDir reads USERPROFILE on Windows.
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	_, stderr, _ := captureOutput(t, "654321\n")
	ctx := ctxutil.WithTerminal(context.Background(), false)

	pin, err := pluginSecret(ctx, "fido2-hmac", "Enter the PIN of your token")
	require.NoError(t, err)

	assert.Equal(t, "654321", pin)
	assert.Contains(t, stderr.String(), "age-plugin-fido2-hmac: Enter the PIN of your token")
}

func TestPluginRequestValueNotSecretShowsPluginText(t *testing.T) {
	_, _, prompts := captureOutput(t, "slot-2\n")

	value, err := pluginTerminalUI.RequestValue("example", "Which slot should be used?", false)
	require.NoError(t, err)

	assert.Equal(t, "slot-2", value)
	assert.Contains(t, prompts.String(), "Which slot should be used?")
}
