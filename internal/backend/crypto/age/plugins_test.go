package age

import (
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPluginName(t *testing.T) {
	t.Parallel()

	native, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	hybrid, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{name: "native", in: native.Recipient().String()},
		{name: "hybrid", in: hybrid.Recipient().String()},
		{name: "ssh", in: "ssh-ed25519 AAAA"},
		{name: "github", in: "github:user"},
		{name: "plugin recipient", in: plugin.EncodeRecipient("yubikey", []byte("data")), want: "yubikey"},
		{name: "plugin identity", in: plugin.EncodeIdentity("se", []byte("data")), want: "se"},
		{name: "broken plugin recipient", in: "age1yubikey1!"},
	} {
		assert.Equal(t, tc.want, pluginName(tc.in), tc.name)
	}
}

func TestCheckPlugins(t *testing.T) {
	t.Parallel()

	yubikey := plugin.EncodeRecipient("yubikey", []byte("data"))
	se := plugin.EncodeIdentity("se", []byte("data"))
	native, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	for _, tc := range []struct {
		name       string
		config     string
		own        []age.Recipient
		yes        bool
		recipients []string
		wantErr    bool
		wantConfig string
	}{
		{name: "no plugin", recipients: []string{native.Recipient().String()}},
		{name: "not allowed", recipients: []string{yubikey}, wantErr: true},
		{name: "listed", config: "se, yubikey", recipients: []string{yubikey, se}, wantConfig: "se, yubikey"},
		{name: "other plugin listed", config: "se", recipients: []string{yubikey}, wantErr: true, wantConfig: "se"},
		{name: "used by own identity", own: []age.Recipient{&wrappedRecipient{encoding: yubikey}}, recipients: []string{yubikey}},
		{name: "confirmed", config: "se", yes: true, recipients: []string{yubikey}, wantConfig: "se,yubikey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := ctxutil.WithInteractive(config.NewContextInMemory(), false)
			ctx = ctxutil.WithAlwaysYes(ctx, tc.yes)
			cfg, _ := config.FromContext(ctx)
			if tc.config != "" {
				require.NoError(t, cfg.Set("", "age.plugins", tc.config))
			}

			err := (&Age{}).checkPlugins(ctx, tc.recipients, tc.own)
			assert.Equal(t, tc.wantErr, err != nil, "checkPlugins error: %v", err)
			assert.Equal(t, tc.wantConfig, cfg.GetUser("age.plugins"))
		})
	}
}
