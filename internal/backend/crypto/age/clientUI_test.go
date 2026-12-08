package age

import (
	"bytes"
	"testing"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPluginDisplayMessageGoesToStderr(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	oldOut, oldErr := out.Stdout, out.Stderr
	out.Stdout, out.Stderr = stdout, stderr
	t.Cleanup(func() { out.Stdout, out.Stderr = oldOut, oldErr })

	require.NoError(t, pluginTerminalUI.DisplayMessage("fido2-hmac", "Please touch your token"))

	assert.Empty(t, stdout.String(), "a plugin message on stdout ends up in the output of gopass show")
	assert.Contains(t, stderr.String(), "fido2-hmac plugin: Please touch your token")
}
