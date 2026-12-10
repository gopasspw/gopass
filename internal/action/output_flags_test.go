package action

import (
	"bytes"
	"context"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestOutputFlagPrecedence(t *testing.T) {
	for _, name := range []string{"clip", "alsoclip", "password"} {
		for _, tc := range []struct {
			name string
			args []string
			set  bool
			want bool
		}{
			{name: "unset"},
			{name: "global true", args: []string{"--" + name + "=true"}, set: true, want: true},
			{name: "global false", args: []string{"--" + name + "=false"}, set: true},
			{name: "local false overrides global true", args: []string{"--" + name + "=true", "otp", "--" + name + "=false"}, set: true},
			{name: "local true overrides global false", args: []string{"--" + name + "=false", "otp", "--" + name + "=true"}, set: true, want: true},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				args := append([]string{"gopass"}, tc.args...)
				if len(args) < 3 {
					args = append(args, "otp")
				}
				action := func(_ context.Context, cmd *cli.Command) error {
					assert.Equal(t, tc.set, outputFlagIsSet(cmd, name))
					assert.Equal(t, tc.want, outputFlagBool(cmd, name))

					return nil
				}
				app := &cli.Command{
					Name: "gopass", Flags: ShowFlags(),
					Commands: []*cli.Command{{Name: "otp", Flags: []cli.Flag{&cli.BoolFlag{Name: name}}, Action: action}},
				}
				require.NoError(t, app.Run(t.Context(), args))
			})
		}
	}
}

func TestGlobalOutputFlagsDisableAutoclip(t *testing.T) {
	// Any clipboard access must fail, rather than silently succeeding on a machine without a clipboard. Only synthetic test secrets are used.
	t.Setenv("GOPASS_CLIPBOARD_COPY_CMD", "/bin/false")
	buf := &bytes.Buffer{}
	previousOut, previousStdout := out.Stdout, stdout
	out.Stdout, stdout = buf, buf
	t.Cleanup(func() { out.Stdout, stdout = previousOut, previousStdout })

	for _, name := range []string{"show", "otp", "generate"} {
		for _, local := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/global", true: "/local override"}[local], func(t *testing.T) {
				u := gptest.NewUnitTester(t)
				ctx := config.NewContextInMemory()
				ctx = ctxutil.WithAlwaysYes(ctx, true)
				ctx = ctxutil.WithTerminal(ctx, true)
				ctx = ctxutil.WithInteractive(ctx, false)
				act, err := newMock(ctx, u.StoreDir(""))
				require.NoError(t, err)
				for _, key := range []string{"show.autoclip", "otp.autoclip", "otp.onlyclip", "generate.autoclip"} {
					require.NoError(t, act.cfg.Set("", key, "true"))
				}
				ctx = act.cfg.WithConfig(ctx)
				sec := secrets.NewAKV()
				sec.SetPassword("synthetic-password")
				require.NoError(t, sec.Set("totp", "otpauth://totp/test?secret=JBSWY3DPEHPK3PXP"))
				require.NoError(t, act.Store.Set(ctx, "test", sec))
				buf.Reset()

				cmd := findCommand(act.GetCommands(), name)
				require.NotNil(t, cmd)
				args := []string{"gopass", "--clip=false", "--alsoclip=false", "--password", name}
				if local {
					args = []string{"gopass", "--clip=true", "--alsoclip=true", name, "--clip=false"}
					if name != "generate" {
						args = append(args, "--alsoclip=false", "--password")
					}
				}
				if name == "generate" {
					args = append(args, "--force", "--print", "test", "24")
				} else {
					args = append(args, "test")
				}
				app := &cli.Command{Name: "gopass", Flags: ShowFlags(), Commands: []*cli.Command{cmd}}
				require.NoError(t, app.Run(ctx, args))
				assert.NotContains(t, buf.String(), "Copied")
				if name == "show" {
					assert.Contains(t, buf.String(), "synthetic-password")
					assert.NotContains(t, buf.String(), "otpauth://")
				}
			})
		}
	}
}
