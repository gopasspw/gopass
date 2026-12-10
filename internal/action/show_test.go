package action

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/clipboard"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestShowPasswordConfig(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	// two-liner: password on the first line, a key-value pair below
	sec := secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, sec.Set("bar", "zab"))
	require.NoError(t, act.Store.Set(ctx, "bar/baz", sec))
	buf.Reset()

	t.Run("default is full output", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "123")
		assert.Contains(t, buf.String(), "bar: zab")
	})

	require.NoError(t, act.cfg.Set("", "show.password", "true"))
	defer func() {
		require.NoError(t, act.cfg.Set("", "show.password", "false"))
	}()

	t.Run("password-only by default", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Equal(t, "123", buf.String())
		assert.NotContains(t, buf.String(), "Secret:")
	})

	t.Run("explicit -o=false restores full output", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"password": "false"}, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "123")
		assert.Contains(t, buf.String(), "bar: zab")
	})

	t.Run("clip flag overrides the config default", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "123")
		assert.NotContains(t, buf.String(), "bar: zab")
	})

	t.Run("alsoclip flag overrides the config default", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"alsoclip": "true"}, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "123")
		assert.Contains(t, buf.String(), "bar: zab")
	})

	t.Run("qr flag overrides the config default", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"qr": "true"}, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "123")
		assert.NotContains(t, buf.String(), "bar: zab")
	})

	t.Run("qrbody flag overrides the config default", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"qrbody": "true"}, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "bar: zab")
	})

	t.Run("key lookup still works", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "bar/baz", "bar")
		require.NoError(t, act.Show(ctx, c))
		assert.Equal(t, "zab", buf.String())
	})

	t.Run("password-only wins over safecontent", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))
		defer func() {
			require.NoError(t, act.cfg.Set("", "show.safecontent", "false"))
		}()

		c := gptest.CliCtx(ctx, t, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "123")
		assert.NotContains(t, buf.String(), "bar: zab")
	})

	t.Run("passwordless entry errors like -o", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.insertStdin(ctx, "nopw", []byte("---\nkey: val"), false))

		c := gptest.CliCtx(ctx, t, "nopw")
		require.Error(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "key: val")
	})

	t.Run("autoclip copies and prints password only", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.cfg.Set("", "show.autoclip", "true"))
		defer func() {
			require.NoError(t, act.cfg.Set("", "show.autoclip", "false"))
		}()

		c := gptest.CliCtx(ctx, t, "bar/baz")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "123")
		assert.NotContains(t, buf.String(), "bar: zab")
	})
}

func TestShowMulti(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	// first add another entry in a subdir
	sec := secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, sec.Set("bar", "zab"))
	require.NoError(t, act.Store.Set(ctx, "bar/baz", sec))
	buf.Reset()

	t.Run("show foo", func(t *testing.T) {
		defer buf.Reset()
		c := gptest.CliCtx(ctx, t, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "secret")
	})

	t.Run("show --sync foo", func(t *testing.T) {
		defer buf.Reset()
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"sync": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "secret")
	})

	t.Run("show dir", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "bar")
		require.NoError(t, act.Show(ctx, c))
		assert.Equal(t, "bar/\n└── baz\n\n", buf.String())
		buf.Reset()
	})

	require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

	t.Run("show twoliner with safecontent enabled", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "bar/baz")

		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "bar: zab")
		assert.NotContains(t, buf.String(), "password: ***")
		assert.NotContains(t, buf.String(), "123")
		buf.Reset()
	})

	t.Run("show foo with safecontent enabled, should error out", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "secret")
		buf.Reset()
	})

	t.Run("show foo with safecontent enabled, with the force flag", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"unsafe": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "secret")
		buf.Reset()
	})

	t.Run("show twoliner with safecontent enabled, but with the clip flag, which should copy just the secret", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "bar/baz")

		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "123")
		buf.Reset()
	})

	t.Run("show entry with unsafe keys", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("123")
		require.NoError(t, sec.Set("bar", "zab"))
		require.NoError(t, sec.Set("foo", "baz"))
		require.NoError(t, sec.Set("hello", "world"))
		require.NoError(t, sec.Set("unsafe-keys", "foo, bar"))
		require.NoError(t, act.Store.Set(ctx, "unsafe/keys", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "unsafe/keys")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "*****")
		assert.NotContains(t, buf.String(), "zab")
		assert.NotContains(t, buf.String(), "baz")
		buf.Reset()
	})

	t.Run("show entry with body with unsafe keys", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("123")
		require.NoError(t, sec.Set("foo", "baz"))
		require.NoError(t, sec.Set("hello", "world"))
		require.NoError(t, sec.Set("unsafe-keys", "foo"))
		_, err := sec.Write([]byte("This is a body entry\nwith a new line\nand a second"))
		require.NoError(t, err)
		require.NoError(t, act.Store.Set(ctx, "unsafe/keys", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "unsafe/keys")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "*****")
		assert.NotContains(t, buf.String(), "baz")
		// make sure we got our extra new lines from our body
		assert.Equal(t, strings.Count(buf.String(), "\n"), 5)
		buf.Reset()
	})

	t.Run("copy a key with the clip flag without showing any output", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("123")
		require.NoError(t, sec.Set("bar", "zab"))
		require.NoError(t, act.Store.Set(ctx, "clipped/keys", sec))
		buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "clipped/keys")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "bar")
		assert.NotContains(t, buf.String(), "zab")
		buf.Reset()
	})

	t.Run("show entry with otpauth field with safecontent enabled", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "otpauth", []byte("123\n---\notpauth://totp/WEBSITE:@USER?secret=SECRET&issuer=GoPass"), false))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "otpauth")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "otpauth://*****")
		buf.Reset()
	})

	t.Run("show entry with otp as keys field with safecontent enabled", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("123")
		require.NoError(t, sec.Set("otpauth", "otpauth://totp/WEBSITE:@USER?secret=SECRET&issuer=GoPass"))
		require.NoError(t, sec.Set("totp", "otpauth://totp/WEBSITE:@USER?secret=SECRET&issuer=GoPass"))
		require.NoError(t, sec.Set("hotp", "otpauth://totp/WEBSITE:@USER?secret=SECRET&issuer=GoPass"))
		require.NoError(t, act.Store.Set(ctx, "otpauthKeys", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "otpauthKeys")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "otpauth: *****")
		assert.Contains(t, buf.String(), "hotp: *****")
		assert.Contains(t, buf.String(), "totp: *****")
		buf.Reset()
	})

	t.Run("show twoliner with safecontent enabled", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "bar/baz")

		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "bar: zab")
		assert.NotContains(t, buf.String(), "password: ***")
		assert.NotContains(t, buf.String(), "123")
		buf.Reset()
	})

	t.Run("show twoliner with safecontent enabled", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "bar/baz")

		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "bar: zab")
		// password should not show up neither be obstructed
		assert.NotContains(t, buf.String(), "123")
		assert.NotContains(t, buf.String(), "***")
		buf.Reset()
	})

	require.NoError(t, act.cfg.Set("", "show.safecontent", "false"))

	t.Run("show key ", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "bar/baz", "bar")

		require.NoError(t, act.Show(ctx, c))
		assert.Equal(t, "zab", buf.String())
		buf.Reset()
	})

	t.Run("show nonexisting key", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "bar/baz", "nonexisting")

		require.Error(t, act.Show(ctx, c))
		buf.Reset()
	})

	t.Run("show keys with mixed case", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "baz2", []byte("foobar\nOther: meh\nuser: name\nbody text"), false))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "baz2", "Other")
		require.NoError(t, act.Show(ctx, c))
		assert.Equal(t, "meh", buf.String())
		buf.Reset()
	})

	t.Run("show value with format strings", func(t *testing.T) {
		pw := "some-chars-are-odd-%s-%p-%q"

		require.NoError(t, act.insertStdin(ctx, "printf", []byte(pw), false))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "printf")
		require.NoError(t, act.Show(ctx, c))
		assert.Equal(t, pw+"\n", buf.String())
		assert.NotContains(t, buf.String(), "MISSING")
		buf.Reset()
	})

	// show.hidden-keys tests — re-enable safecontent for these
	require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

	t.Run("show.hidden-keys hides configured key", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.hidden-keys", "api_token"))
		defer func() { _ = act.cfg.Set("", "show.hidden-keys", "") }()

		sec := secrets.NewAKV()
		sec.SetPassword("pw123")
		require.NoError(t, sec.Set("api_token", "supersecret"))
		require.NoError(t, sec.Set("username", "alice"))
		require.NoError(t, act.Store.Set(ctx, "hidden/custom", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "hidden/custom")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "api_token: *****")
		assert.NotContains(t, buf.String(), "supersecret")
		assert.Contains(t, buf.String(), "username: alice")
		buf.Reset()
	})

	t.Run("show.hidden-keys is case-insensitive", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.hidden-keys", "Secret_Field"))
		defer func() { _ = act.cfg.Set("", "show.hidden-keys", "") }()

		sec := secrets.NewAKV()
		sec.SetPassword("pw123")
		require.NoError(t, sec.Set("secret_field", "topsecret"))
		require.NoError(t, act.Store.Set(ctx, "hidden/case", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "hidden/case")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "*****")
		assert.NotContains(t, buf.String(), "topsecret")
		buf.Reset()
	})

	t.Run("show.hidden-keys absent key is shown", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.hidden-keys", "other_key"))
		defer func() { _ = act.cfg.Set("", "show.hidden-keys", "") }()

		sec := secrets.NewAKV()
		sec.SetPassword("pw123")
		require.NoError(t, sec.Set("visible_field", "plaintext"))
		require.NoError(t, act.Store.Set(ctx, "hidden/visible", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "hidden/visible")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, buf.String(), "visible_field: plaintext")
		buf.Reset()
	})

	t.Run("show.hidden-keys and per-secret unsafe-keys both work", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.hidden-keys", "config_hidden"))
		defer func() { _ = act.cfg.Set("", "show.hidden-keys", "") }()

		sec := secrets.NewAKV()
		sec.SetPassword("pw123")
		require.NoError(t, sec.Set("config_hidden", "val1"))
		require.NoError(t, sec.Set("per_secret_hidden", "val2"))
		require.NoError(t, sec.Set("unsafe-keys", "per_secret_hidden"))
		require.NoError(t, act.Store.Set(ctx, "hidden/both", sec))
		buf.Reset()

		c := gptest.CliCtx(ctx, t, "hidden/both")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "val1")
		assert.NotContains(t, buf.String(), "val2")
		buf.Reset()
	})
}

func TestShowClipLine(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	// Create a multiline secret.
	sec := secrets.NewAKV()
	sec.SetPassword("password0")
	require.NoError(t, sec.Set("user", "admin"))
	require.NoError(t, act.Store.Set(ctx, "multiline", sec))
	buf.Reset()

	t.Run("show -c=0 copies line 0 (password)", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "0"}, "multiline")
		require.NoError(t, act.Show(ctx, c))
		// OnlyClip suppresses output.
		assert.NotContains(t, buf.String(), "password0")
		buf.Reset()
	})

	t.Run("show -c=1 copies line 1", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "1"}, "multiline")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "user")
		buf.Reset()
	})

	t.Run("show -c=99 out of range returns error", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "99"}, "multiline")
		require.Error(t, act.Show(ctx, c))
		buf.Reset()
	})

	t.Run("show -c (no line number) copies password", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "multiline")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, buf.String(), "password0")
		buf.Reset()
	})
}

func TestShowParseArgsClipLine(t *testing.T) {
	_ = gptest.NewUnitTester(t)

	t.Run("clip flag with line number sets ClipLine", func(t *testing.T) {
		ctx := config.NewContextInMemory()
		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "2"}, "secret")
		ctx = showParseArgs(ctx, cmd)
		assert.True(t, IsOnlyClip(ctx), "OnlyClip should be true when -c=N is given")
		assert.True(t, IsClip(ctx), "Clip should be true when -c=N is given")
		assert.Equal(t, 2, GetClipLine(ctx), "ClipLine should be 2 for -c=2")
	})

	t.Run("clip flag without value sets OnlyClip but not ClipLine", func(t *testing.T) {
		ctx := config.NewContextInMemory()
		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "secret")
		ctx = showParseArgs(ctx, cmd)
		assert.True(t, IsOnlyClip(ctx), "OnlyClip should be true when -c is given")
		assert.True(t, IsClip(ctx), "Clip should be true when -c is given")
		assert.Equal(t, -1, GetClipLine(ctx), "ClipLine should be -1 (unset) for plain -c")
	})

	t.Run("clip flag with zero sets ClipLine to 0", func(t *testing.T) {
		ctx := config.NewContextInMemory()
		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "0"}, "secret")
		ctx = showParseArgs(ctx, cmd)
		assert.True(t, IsOnlyClip(ctx))
		assert.Equal(t, 0, GetClipLine(ctx), "ClipLine should be 0 for -c=0")
	})

	t.Run("no clip flag leaves defaults", func(t *testing.T) {
		ctx := config.NewContextInMemory()
		cmd := gptest.CliCtxWithFlags(ctx, t, nil, "secret")
		ctx = showParseArgs(ctx, cmd)
		assert.False(t, IsOnlyClip(ctx), "OnlyClip should be false without -c")
		assert.False(t, IsClip(ctx), "Clip should be false without -c")
		assert.Equal(t, -1, GetClipLine(ctx), "ClipLine should be -1 without -c")
	})
}

func TestShowAutoClip(t *testing.T) {
	// make sure we consistently get the unsupported error message
	ov := clipboard.ForceUnsupported
	defer func() {
		clipboard.ForceUnsupported = ov
	}()
	clipboard.ForceUnsupported = true

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	stdoutBuf := &bytes.Buffer{}
	stderrBuf := &bytes.Buffer{}
	out.Stdout = stdoutBuf
	stdout = stdoutBuf
	out.Stderr = stderrBuf
	stderr = stderrBuf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
		stderr = os.Stderr
		out.Stderr = os.Stderr
	}()

	// terminal=false
	ctx = ctxutil.WithTerminal(ctx, false)

	// gopass show foo
	// -> w/o terminal
	// -> Print password
	// for use in scripts
	t.Run("gopass show foo", func(t *testing.T) {
		// terminal=false
		ctx = ctxutil.WithTerminal(ctx, false)
		// initialize context with config values, also detects if we're running in a terminal
		ctx = act.Store.WithStoreConfig(ctx)

		c := gptest.CliCtx(ctx, t, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, stderrBuf.String(), "WARNING")
		assert.Contains(t, stdoutBuf.String(), "secret")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show -c foo
	// -> Copy to clipboard
	t.Run("gopass show -c foo", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, stderrBuf.String(), "WARNING")
		assert.NotContains(t, stdoutBuf.String(), "secret")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show -C foo
	// -> Copy to clipboard AND print
	t.Run("gopass show -C foo", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"alsoclip": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, stderrBuf.String(), "WARNING")
		assert.Contains(t, stdoutBuf.String(), "secret")
		assert.Contains(t, stdoutBuf.String(), "second")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show -f foo
	// -> ONLY print
	t.Run("gopass show -f foo", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"unsafe": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, stderrBuf.String(), "WARNING")
		assert.Contains(t, stdoutBuf.String(), "secret")
		assert.Contains(t, stdoutBuf.String(), "second")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show foo
	// -> Copy to clipboard
	t.Run("gopass show foo", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, stderrBuf.String(), "WARNING")
		assert.Contains(t, stdoutBuf.String(), "secret")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show -c foo
	// -> Copy to clipboard and DO NOT print
	t.Run("gopass show -c foo", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"clip": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, stderrBuf.String(), "WARNING")
		assert.NotContains(t, stdoutBuf.String(), "secret")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show -C foo
	// -> Copy to clipboard AND print
	t.Run("gopass show -C foo", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"alsoclip": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, stderrBuf.String(), "WARNING")
		assert.Contains(t, stdoutBuf.String(), "secret")
		assert.Contains(t, stdoutBuf.String(), "second")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show -f foo
	// -> ONLY Print
	t.Run("gopass show -f foo", func(t *testing.T) {
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"unsafe": "true"}, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.NotContains(t, stderrBuf.String(), "WARNING")
		assert.Contains(t, stdoutBuf.String(), "secret")
		assert.Contains(t, stdoutBuf.String(), "second")
		stdoutBuf.Reset()
		stderrBuf.Reset()
	})

	// gopass show foo with show.autoclip and show.safecontent true
	// -> ONLY Copy to clipboard
	t.Run("show foo with safecontent and autoclip enabled", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.autoclip", "true"))
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))
		c := gptest.CliCtx(ctx, t, "foo")
		require.NoError(t, act.Show(ctx, c))
		assert.Contains(t, stderrBuf.String(), "WARNING")
		assert.NotContains(t, stdoutBuf.String(), "secret")
		stdoutBuf.Reset()
	})
}

func TestShowHandleRevision(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	t.Run("show foo", func(t *testing.T) {
		defer buf.Reset()
		c := gptest.CliCtx(ctx, t)
		require.NoError(t, act.showHandleRevision(ctx, c, "foo", "HEAD"))
	})
}

func TestShowHandleError(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	// show foo
	c := gptest.CliCtx(ctx, t)
	require.Error(t, act.showHandleError(ctx, c, "foo", false, fmt.Errorf("test")))
	buf.Reset()
}

func TestShowHandleErrorFuzzySearchToggle(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, true)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	called := false
	act.secrets.findFuzzyFn = func(context.Context, *cli.Command) error {
		called = true

		return nil
	}

	t.Run("default config enables fuzzy search", func(t *testing.T) {
		called = false
		c := gptest.CliCtx(ctx, t)

		require.NoError(t, act.showHandleError(ctx, c, "missing", true, store.ErrNotFound))
		assert.True(t, called)
	})

	t.Run("show.fuzzysearch=false disables fuzzy search", func(t *testing.T) {
		called = false
		require.NoError(t, act.cfg.Set("", "show.fuzzysearch", "false"))
		c := gptest.CliCtx(ctx, t)

		require.Error(t, act.showHandleError(ctx, c, "missing", true, store.ErrNotFound))
		assert.False(t, called)
	})

	t.Run("--nofuzzysearch disables fuzzy search for one invocation", func(t *testing.T) {
		called = false
		require.NoError(t, act.cfg.Set("", "show.fuzzysearch", "true"))
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"nofuzzysearch": "true"})

		require.Error(t, act.showHandleError(ctx, c, "missing", true, store.ErrNotFound))
		assert.False(t, called)
	})
}

func TestShowPrintQR(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx) //nolint:ineffassign,staticcheck

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	require.NoError(t, act.showPrintQR("foo", "bar"))
	buf.Reset()
}

func TestShowHasAliasDomain(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.NewAKV()
	sec.SetPassword("foo")
	require.NoError(t, act.Store.Set(ctx, "websites/foo.de/user", sec))

	require.NoError(t, act.cfg.Set("", "domain-alias.foo.de.insteadof", "foo.com"))

	alias := act.hasAliasDomain(ctx, "websites/foo.com/user")
	assert.Equal(t, "websites/foo.de/user", alias)
}

func TestShowOutputStreams(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.NewAKV()
	sec.SetPassword("# Improvements")
	require.NoError(t, act.Store.Set(ctx, "FAST/2.notes/improvements pass-simple.md", sec))

	color.NoColor = true

	t.Run("exact match in terminal sends header to stderr and secret to stdout", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		tctx := out.WithWriter(ctxutil.WithTerminal(ctx, true), outBuf, errBuf)

		c := gptest.CliCtx(tctx, t, "FAST/2.notes/improvements pass-simple.md")
		require.NoError(t, act.Show(tctx, c))

		assert.Equal(t, "# Improvements\n\n", outBuf.String())
		assert.Contains(t, errBuf.String(), "Secret: FAST/2.notes/improvements pass-simple.md")
		assert.NotContains(t, outBuf.String(), "Secret:")
	})

	t.Run("partial match in terminal sends search status and header to stderr and only secret to stdout", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		tctx := out.WithWriter(ctxutil.WithTerminal(ctx, true), outBuf, errBuf)

		c := gptest.CliCtx(tctx, t, "FAST/2.notes/improvements pass-simp")
		require.NoError(t, act.Show(tctx, c))

		assert.Equal(t, "# Improvements\n\n", outBuf.String())
		assert.Contains(t, errBuf.String(), `Entry "FAST/2.notes/improvements pass-simp" not found. Starting search...`)
		assert.Contains(t, errBuf.String(), `Found exact match in "FAST/2.notes/improvements pass-simple.md"`)
		assert.Contains(t, errBuf.String(), "Secret: FAST/2.notes/improvements pass-simple.md")
		assert.NotContains(t, outBuf.String(), "Starting search")
		assert.NotContains(t, outBuf.String(), "Found exact match")
		assert.NotContains(t, outBuf.String(), "Secret:")
	})

	t.Run("partial match when piped returns error and writes nothing to stdout", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		tctx := out.WithWriter(ctxutil.WithTerminal(ctx, false), outBuf, errBuf)

		c := gptest.CliCtx(tctx, t, "FAST/2.notes/improvements pass-simp")
		err := act.Show(tctx, c)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "entry is not in the password store")
		assert.Empty(t, outBuf.String())
	})
}

func TestShowSafeContent(t *testing.T) {
	sec := &secrets.YAML{}
	sec.SetPassword("test")
	sec.Write([]byte("This is a body\non two lines"))
	sec.Set("k1", "v1")
	sec.Set("k2", "v2")

	got := showSafeContent(t.Context(), sec)
	assert.Equal(t, got, "k1: v1\nk2: v2\nThis is a body\non two lines")
}
