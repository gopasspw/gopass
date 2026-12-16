package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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

func TestProcess(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		stdout = os.Stdout
	}()

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.New()
	require.NoError(t, sec.Set("username", "admin"))
	sec.SetPassword("hunter2")
	require.NoError(t, act.Store.Set(ctx, "server/local/mysql", sec))

	infile := filepath.Join(u.Dir, "my.cnf.tpl")
	err = os.WriteFile(infile, []byte(`[client]
host=127.0.0.1
port=3306
user={{ getval "server/local/mysql" "username" }}
password={{ getpw "server/local/mysql" }}`), 0o644)
	require.NoError(t, err)

	t.Run("process template requires allow-path or allow-all", func(t *testing.T) {
		defer buf.Reset()

		err := act.Process(ctx, gptest.CliCtx(ctx, t, infile))
		require.Error(t, err)
		assert.NotContains(t, buf.String(), "hunter2")
	})

	t.Run("process template with allow-all", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"allow-all": "true"}, infile)
		err := act.Process(ctx, c)
		require.NoError(t, err)
		assert.Equal(t, `[client]
host=127.0.0.1
port=3306
user=admin
password=hunter2
`, buf.String(), "processed template")
	})

	t.Run("allow-path permits matching prefix", func(t *testing.T) {
		defer buf.Reset()

		c := cliCtxWithAllowPaths(ctx, t, []string{"server/local"}, infile)
		require.NoError(t, act.Process(ctx, c))
		assert.Contains(t, buf.String(), "password=hunter2")
	})

	t.Run("allow-path denies secret outside prefix", func(t *testing.T) {
		defer buf.Reset()

		// Template references server/local/mysql but only other/path is allowed.
		c := cliCtxWithAllowPaths(ctx, t, []string{"other/path"}, infile)
		err := act.Process(ctx, c)
		require.Error(t, err, "template must fail when secret is outside allowed paths")
	})

	t.Run("allow-path denies sibling sharing a string prefix", func(t *testing.T) {
		defer buf.Reset()

		sibling := secrets.New()
		sibling.SetPassword("topsecret")
		require.NoError(t, act.Store.Set(ctx, "server/localhost-admin", sibling))

		sibfile := filepath.Join(u.Dir, "sibling.tpl")
		require.NoError(t, os.WriteFile(sibfile, []byte(`{{ getpw "server/localhost-admin" }}`), 0o644))

		c := cliCtxWithAllowPaths(ctx, t, []string{"server/local"}, sibfile)
		require.Error(t, act.Process(ctx, c), "sibling path must not match the allowed prefix")
		assert.NotContains(t, buf.String(), "topsecret")
	})

	t.Run("allow-path denies dot-dot escape", func(t *testing.T) {
		defer buf.Reset()

		admin := secrets.New()
		admin.SetPassword("topsecret")
		require.NoError(t, act.Store.Set(ctx, "other/admin", admin))

		escfile := filepath.Join(u.Dir, "escape.tpl")
		require.NoError(t, os.WriteFile(escfile, []byte(`{{ getpw "server/local/../../other/admin" }}`), 0o644))

		c := cliCtxWithAllowPaths(ctx, t, []string{"server/local"}, escfile)
		require.Error(t, act.Process(ctx, c), "dot-dot components must not escape the allowed prefix")
		assert.NotContains(t, buf.String(), "topsecret")
	})

	t.Run("allow-path applies to a followed reference", func(t *testing.T) {
		defer buf.Reset()

		target := secrets.New()
		target.SetPassword("topsecret")
		require.NoError(t, act.Store.Set(ctx, "other/target", target))

		ref := secrets.New()
		ref.SetPassword("gopass://other/target")
		require.NoError(t, act.Store.Set(ctx, "server/local/ref", ref))

		reffile := filepath.Join(u.Dir, "ref.tpl")
		require.NoError(t, os.WriteFile(reffile, []byte(`{{ getpw "server/local/ref" }}`), 0o644))

		follow := ctxutil.WithFollowRef(ctx, true)

		c := cliCtxWithAllowPaths(follow, t, []string{"server/local"}, reffile)
		require.Error(t, act.Process(follow, c), "a reference must not leave the allowed prefix")
		assert.NotContains(t, buf.String(), "topsecret")

		c = cliCtxWithAllowPaths(follow, t, []string{"server/local", "other"}, reffile)
		require.NoError(t, act.Process(follow, c))
		assert.Contains(t, buf.String(), "topsecret")
	})

	t.Run("allow-path with trailing slash permits matching prefix", func(t *testing.T) {
		defer buf.Reset()

		c := cliCtxWithAllowPaths(ctx, t, []string{"server/local/"}, infile)
		require.NoError(t, act.Process(ctx, c))
		assert.Contains(t, buf.String(), "password=hunter2")
	})

	t.Run("allow-path permits exact secret match", func(t *testing.T) {
		defer buf.Reset()

		c := cliCtxWithAllowPaths(ctx, t, []string{"server/local/mysql"}, infile)
		require.NoError(t, act.Process(ctx, c))
		assert.Contains(t, buf.String(), "password=hunter2")
	})

	t.Run("allow-path denies empty and root prefixes", func(t *testing.T) {
		defer buf.Reset()

		for _, p := range []string{"", "/"} {
			c := cliCtxWithAllowPaths(ctx, t, []string{p}, infile)
			require.Error(t, act.Process(ctx, c), "prefix %q must not match secrets", p)
			assert.NotContains(t, buf.String(), "hunter2")
		}
	})
}

// cliCtxWithAllowPaths builds a *cli.Command that has the --allow-path
// StringSlice flag populated with the given values and the positional argument
// set to file.
func cliCtxWithAllowPaths(ctx context.Context, t *testing.T, allowPaths []string, file string) *cli.Command {
	t.Helper()

	allArgs := make([]string, 0, len(allowPaths)+2)
	allArgs = append(allArgs, "test")
	for _, p := range allowPaths {
		allArgs = append(allArgs, "--allow-path="+p)
	}
	allArgs = append(allArgs, file)

	var captured *cli.Command

	cmd := &cli.Command{
		Flags: []cli.Flag{
			&cli.StringSliceFlag{Name: "allow-path", Aliases: []string{"p"}},
		},
		Action: func(c context.Context, cmd *cli.Command) error {
			captured = cmd

			return nil
		},
	}

	require.NoError(t, cmd.Run(ctx, allArgs))

	if captured == nil {
		return cmd
	}

	return captured
}
