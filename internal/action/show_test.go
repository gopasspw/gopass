package action

import (
	"bytes"
	"context"
	"errors"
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
		assert.Equal(t, 5, strings.Count(buf.String(), "\n"))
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

func TestShowCharsMultiByte(t *testing.T) {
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

	sec := secrets.NewAKV()
	sec.SetPassword("pässword")
	require.NoError(t, act.Store.Set(ctx, "multibyte", sec))
	buf.Reset()

	c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"chars": "2,8,9"}, "multibyte")
	require.NoError(t, act.Show(ctx, c))
	assert.Contains(t, buf.String(), "2: ä")
	assert.Contains(t, buf.String(), "8: d")
	assert.NotContains(t, buf.String(), "9:")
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

		assert.Equal(t, "# Improvements\n", outBuf.String())
		assert.Equal(t, "Secret: FAST/2.notes/improvements pass-simple.md\n\n", errBuf.String())
		assert.NotContains(t, outBuf.String(), "Secret:")
	})

	t.Run("partial match in terminal sends search status and header to stderr and only secret to stdout", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		tctx := out.WithWriter(ctxutil.WithTerminal(ctx, true), outBuf, errBuf)

		c := gptest.CliCtx(tctx, t, "FAST/2.notes/improvements pass-simp")
		require.NoError(t, act.Show(tctx, c))

		assert.Equal(t, "# Improvements\n", outBuf.String())
		assert.Contains(t, errBuf.String(), `Entry "FAST/2.notes/improvements pass-simp" not found. Starting search...`)
		assert.Contains(t, errBuf.String(), `Found exact match in "FAST/2.notes/improvements pass-simple.md"`)
		assert.Contains(t, errBuf.String(), "Secret: FAST/2.notes/improvements pass-simple.md\n\n")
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
	t.Run("yaml keys and multiline body", func(t *testing.T) {
		sec := &secrets.YAML{}
		sec.SetPassword("test")
		_, err := sec.Write([]byte("This is a body\non two lines"))
		require.NoError(t, err)
		require.NoError(t, sec.Set("k1", "v1"))
		require.NoError(t, sec.Set("k2", "v2"))

		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "k1: v1\nk2: v2\nThis is a body\non two lines", got)
	})

	t.Run("yaml parsed with unsafe-keys and no body", func(t *testing.T) {
		sec, err := secrets.ParseYAML([]byte("supersecret\n---\nage: 27\nsecret: The rabbit\nname: John Smith\nunsafe-keys: age, secret\n"))
		require.NoError(t, err)

		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "age: *****\nname: John Smith\nsecret: *****\nunsafe-keys: age, secret", got)
	})

	t.Run("yaml parsed with body blank lines and otpauth", func(t *testing.T) {
		sec, err := secrets.ParseYAML([]byte("pw\nNote 1\n\notpauth://totp/EX?secret=ABC\nNote 2\n---\nuser: bob\n"))
		require.NoError(t, err)

		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "user: bob\nNote 1\n\notpauth://*****\nNote 2", got)
	})

	t.Run("yaml body with CRLF", func(t *testing.T) {
		sec := &secrets.YAML{}
		sec.SetPassword("pw")
		_, err := sec.Write([]byte("line 1\r\n\r\nline 2\r\n"))
		require.NoError(t, err)
		require.NoError(t, sec.Set("user", "alice"))

		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "user: alice\nline 1\n\nline 2", got)
	})

	t.Run("akv password only returns empty", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("onlypassword\n"))
		assert.Empty(t, showSafeContent(t.Context(), sec))

		secBlank := secrets.ParseAKV([]byte("onlypassword\n\n"))
		assert.Empty(t, showSafeContent(t.Context(), secBlank))
	})

	t.Run("akv keys only with blank lines around keys", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("pw\n\nfoo: bar\nuser: alice\n\n"))
		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "foo: bar\nuser: alice", got)
	})

	t.Run("akv keys and body preserving blank lines", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("pw\nfoo: baz\nhello: world\nunsafe-keys: foo\n\nParagraph 1\n\nParagraph 2\n"))
		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "foo: *****\nhello: world\nunsafe-keys: foo\n\nParagraph 1\n\nParagraph 2", got)
	})

	t.Run("akv body only without keys has no leading newline", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("first line\nsecond line\nthird line\n"))
		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "second line\nthird line", got)
	})

	t.Run("akv body only with leading blank line trims leading blank and keeps internal blank", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("pw\n\nParagraph 1\n\nParagraph 2\n"))
		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "Paragraph 1\n\nParagraph 2", got)
	})

	t.Run("akv body only with otpauth on first body line", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("pw\notpauth://totp/SITE?secret=XYZ\nnotes\n"))
		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "otpauth://*****\nnotes", got)
	})

	t.Run("akv duplicate keys safe and unsafe", func(t *testing.T) {
		sec := secrets.ParseAKV([]byte("pw\nfoo: v1\nfoo: v2\nsec: s1\nsec: s2\nunsafe-keys: sec\n"))
		got := showSafeContent(t.Context(), sec)
		assert.Equal(t, "foo: v1\nfoo: v2\nsec: *****\nunsafe-keys: sec", got)
	})

	t.Run("akv default unsafe keys and hidden-keys config", func(t *testing.T) {
		cfg := config.NewInMemory()
		require.NoError(t, cfg.Set("", "show.hidden-keys", "api_key"))
		ctx := cfg.WithConfig(t.Context())

		sec := secrets.ParseAKV([]byte("pw\npassword: p1\ntotp: t1\nhotp: h1\notpauth: o1\npasskey: pk1\napi_key: ak1\nuser: alice\n"))
		got := showSafeContent(ctx, sec)
		assert.Equal(t, "api_key: *****\nhotp: *****\notpauth: *****\npasskey: *****\npassword: *****\ntotp: *****\nuser: alice", got)
	})
}

func TestShowHeaderKeysAndFlags(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true

	// Helper to run the real "show" CLI command (including short aliases like -f, -u, -n, -s, -o).
	runShow := func(t *testing.T, tctx context.Context, args ...string) (string, string, error) {
		t.Helper()

		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		rctx := out.WithWriter(tctx, outBuf, errBuf)

		var showCmd *cli.Command
		for _, c := range act.GetCommands() {
			if c.Name == "show" {
				showCmd = c

				break
			}
		}
		require.NotNil(t, showCmd)

		// Wrap in a fresh root command so flag state does not leak across invocations.
		app := &cli.Command{
			Name:           "gopass",
			ExitErrHandler: func(context.Context, *cli.Command, error) {},
			Commands: []*cli.Command{
				{
					Name:   "show",
					Flags:  ShowFlags(),
					Action: showCmd.Action,
				},
			},
		}

		err := app.Run(rctx, append([]string{"gopass", "show"}, args...))

		return outBuf.String(), errBuf.String(), err
	}

	// Populate test secrets via insertStdin (so raw bytes go straight to storage without pre-parsing).
	rawEntryWithUnsafe := "supersecret\nNote 1\n\nNote 2\n---\ninvoice: 0123\nfoo: bar\nsecret: hiddenval\nunsafe-keys: secret\n"
	require.NoError(t, act.insertStdin(ctx, "testyaml", []byte(rawEntryWithUnsafe), false))

	rawEntryNoUnsafe := "supersecret\n---\ninvoice: 0123\nfoo: bar\nnote: |\n  line1\n  line2\n"
	require.NoError(t, act.insertStdin(ctx, "testyaml-plain", []byte(rawEntryNoUnsafe), false))

	akvWithUnsafe := "pw123\nfoo: baz\nhello: world\nunsafe-keys: foo\n\nBody line 1\n\nBody line 2\notpauth://totp/EX?secret=ABC\n"
	require.NoError(t, act.insertStdin(ctx, "testakv", []byte(akvWithUnsafe), false))

	akvNoUnsafe := "pw123\nhello: world\nmulti: v1\nmulti: v2\nBody line 1\nBody line 2\n"
	require.NoError(t, act.insertStdin(ctx, "testakv-plain", []byte(akvNoUnsafe), false))

	akvBodyOnly := "pw123\nBody line 1\n\nBody line 2\n"
	require.NoError(t, act.insertStdin(ctx, "testakv-body", []byte(akvBodyOnly), false))

	termCtx := ctxutil.WithTerminal(ctx, true)
	pipeCtx := ctxutil.WithTerminal(ctx, false)

	t.Run("key query header and newline format on terminal and piped", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "false"))

		stdout, stderr, err := runShow(t, termCtx, "testyaml", "foo")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\nKey: foo\n\n", stderr)
		assert.Equal(t, "bar\n", stdout)

		stdout, stderr, err = runShow(t, pipeCtx, "testyaml", "foo")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, "bar", stdout)

		// Multiline YAML block scalar value already ends in \n; terminal must not double it.
		stdout, stderr, err = runShow(t, termCtx, "testyaml-plain", "note")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml-plain\nKey: note\n\n", stderr)
		assert.Equal(t, "line1\nline2\n", stdout)

		// Multi-value AKV key.
		stdout, stderr, err = runShow(t, termCtx, "testakv-plain", "multi")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv-plain\nKey: multi\n\n", stderr)
		assert.Equal(t, "v1\nv2\n", stdout)

		stdout, stderr, err = runShow(t, pipeCtx, "testakv-plain", "multi")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, "v1\nv2", stdout)

		// Querying an unsafe key explicitly still returns its value even with safecontent=true.
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))
		stdout, stderr, err = runShow(t, termCtx, "testyaml", "secret")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\nKey: secret\n\n", stderr)
		assert.Equal(t, "hiddenval\n", stdout)
	})

	t.Run("safecontent=true with unsafe-keys: default, -f, -u, -n (AKV and YAML)", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

		// AKV default (terminal): hides password, unsafe key, otpauth, preserves blank lines, single trailing newline.
		stdout, stderr, err := runShow(t, termCtx, "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, "foo: *****\nhello: world\nunsafe-keys: foo\n\nBody line 1\n\nBody line 2\notpauth://*****\n", stdout)

		// AKV default (piped): no header, no trailing newline.
		stdout, stderr, err = runShow(t, pipeCtx, "testakv")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, "foo: *****\nhello: world\nunsafe-keys: foo\n\nBody line 1\n\nBody line 2\notpauth://*****", stdout)

		// AKV -f (terminal): shows ALL hidden unsafe content, single trailing newline (no \n\n at end).
		stdout, stderr, err = runShow(t, termCtx, "-f", "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, akvWithUnsafe, stdout)

		// AKV -u (terminal): same as -f.
		stdout, stderr, err = runShow(t, termCtx, "-u", "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, akvWithUnsafe, stdout)

		// AKV -n (terminal): disables parsing entirely, shows raw content, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "-n", "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, akvWithUnsafe, stdout)

		// YAML default (terminal): YAML is parsed with scalar formatting preserved (0123 stays 0123), password & secret hidden, blank lines in body preserved.
		stdout, stderr, err = runShow(t, termCtx, "testyaml")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\n\n", stderr)
		assert.Equal(t, "foo: bar\ninvoice: 0123\nsecret: *****\nunsafe-keys: secret\nNote 1\n\nNote 2\n", stdout)

		// YAML -f (terminal): YAML is parsed with scalar formatting and key order preserved, ALL hidden unsafe content shown, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "-f", "testyaml")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\n\n", stderr)
		assert.Equal(t, "supersecret\nNote 1\n\nNote 2\n---\ninvoice: 0123\nfoo: bar\nsecret: hiddenval\nunsafe-keys: secret\n", stdout)

		// YAML -n (terminal): parsing disabled entirely -> raw content with 0123 intact, original key order, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "-n", "testyaml")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\n\n", stderr)
		assert.Equal(t, rawEntryWithUnsafe, stdout)

		// YAML -n with a key argument: disables key lookup, warns on stderr, omits Key: header, outputs raw secret.
		stdout, stderr, err = runShow(t, termCtx, "-n", "testyaml", "foo")
		require.NoError(t, err)
		assert.Contains(t, stderr, "Parsing is disabled but a key was provided.")
		assert.Contains(t, stderr, "Secret: testyaml\n\n")
		assert.NotContains(t, stderr, "Key: foo")
		assert.Equal(t, rawEntryWithUnsafe, stdout)
	})

	t.Run("safecontent=true without unsafe-keys: body-only and KV secrets", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

		// Body-only AKV (terminal): no leading newline, blank line preserved, single trailing newline.
		stdout, stderr, err := runShow(t, termCtx, "testakv-body")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv-body\n\n", stderr)
		assert.Equal(t, "Body line 1\n\nBody line 2\n", stdout)

		// Body-only AKV (piped): no leading newline, no trailing newline.
		stdout, stderr, err = runShow(t, pipeCtx, "testakv-body")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, "Body line 1\n\nBody line 2", stdout)

		// Body-only AKV with -f (terminal): shows password + body, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "-f", "testakv-body")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv-body\n\n", stderr)
		assert.Equal(t, akvBodyOnly, stdout)

		// KV without unsafe-keys (terminal).
		stdout, stderr, err = runShow(t, termCtx, "testakv-plain")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv-plain\n\n", stderr)
		assert.Equal(t, "hello: world\nmulti: v1\nmulti: v2\nBody line 1\nBody line 2\n", stdout)

		// YAML without unsafe-keys (terminal).
		stdout, stderr, err = runShow(t, termCtx, "testyaml-plain")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml-plain\n\n", stderr)
		assert.Equal(t, "foo: bar\ninvoice: 0123\nnote: line1\nline2\n", stdout)
	})

	t.Run("safecontent=false with and without unsafe-keys: default, -f, -n, -s", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "false"))

		// AKV with unsafe-keys, safecontent=false (terminal): full secret, single trailing newline.
		stdout, stderr, err := runShow(t, termCtx, "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, akvWithUnsafe, stdout)

		// AKV with unsafe-keys, safecontent=false (piped): full secret, single trailing newline.
		stdout, stderr, err = runShow(t, pipeCtx, "testakv")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, akvWithUnsafe, stdout)

		// AKV without unsafe-keys, safecontent=false (terminal): full secret, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "testakv-plain")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv-plain\n\n", stderr)
		assert.Equal(t, akvNoUnsafe, stdout)

		// YAML with unsafe-keys, safecontent=false (terminal): parsed YAML with scalar formatting preserved, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "testyaml")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\n\n", stderr)
		assert.Equal(t, "supersecret\nNote 1\n\nNote 2\n---\ninvoice: 0123\nfoo: bar\nsecret: hiddenval\nunsafe-keys: secret\n", stdout)

		// YAML -n with safecontent=false (terminal): unparsed raw YAML (0123 preserved), single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "-n", "testyaml")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\n\n", stderr)
		assert.Equal(t, rawEntryWithUnsafe, stdout)

		// YAML -f with safecontent=false (terminal): parsed YAML with scalar formatting preserved, single trailing newline.
		stdout, stderr, err = runShow(t, termCtx, "-f", "testyaml")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml\n\n", stderr)
		assert.Equal(t, "supersecret\nNote 1\n\nNote 2\n---\ninvoice: 0123\nfoo: bar\nsecret: hiddenval\nunsafe-keys: secret\n", stdout)

		// -s (--safe) overrides safecontent=false for this invocation.
		// Use a fresh in-memory config so SetEnv inside showParseArgs does not pin
		// show.safecontent on act.cfg for subsequent subtests.
		safeCfg := config.NewInMemory()
		require.NoError(t, safeCfg.Set("", "show.safecontent", "false"))
		safeTermCtx := safeCfg.WithConfig(termCtx)

		stdout, stderr, err = runShow(t, safeTermCtx, "-s", "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, "foo: *****\nhello: world\nunsafe-keys: foo\n\nBody line 1\n\nBody line 2\notpauth://*****\n", stdout)

		// -s combined with -f: -f wins and shows unsafe content.
		stdout, stderr, err = runShow(t, safeTermCtx, "-s", "-f", "testakv")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testakv\n\n", stderr)
		assert.Equal(t, akvWithUnsafe, stdout)
	})

	t.Run("password-only -o suppresses header and handles trailing newline", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

		stdout, stderr, err := runShow(t, termCtx, "-o", "testyaml")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, "supersecret\n", stdout)

		stdout, stderr, err = runShow(t, pipeCtx, "-o", "testyaml")
		require.NoError(t, err)
		assert.Empty(t, stderr)
		assert.Equal(t, "supersecret", stdout)
	})

	t.Run("single-line secret with safecontent=true warns unless -f or -n", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "singleline", []byte("onlypw"), false))
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

		stdout, stderr, err := runShow(t, termCtx, "singleline")
		require.Error(t, err)
		assert.Empty(t, stdout)
		assert.Contains(t, stderr, "show.safecontent=true")

		stdout, stderr, err = runShow(t, termCtx, "-f", "singleline")
		require.NoError(t, err)
		assert.Equal(t, "Secret: singleline\n\n", stderr)
		assert.Equal(t, "onlypw\n", stdout)

		stdout, stderr, err = runShow(t, termCtx, "-n", "singleline")
		require.NoError(t, err)
		assert.Equal(t, "Secret: singleline\n\n", stderr)
		assert.Equal(t, "onlypw\n", stdout)
	})

	t.Run("yaml without password line with safecontent=true, -f, -n", func(t *testing.T) {
		rawEntryNoPW := "---\ninvoice: 0123\nfoo: bar\nsecret: hiddenval\nunsafe-keys: secret\n"
		require.NoError(t, act.insertStdin(ctx, "testyaml-nopw", []byte(rawEntryNoPW), false))
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

		stdout, stderr, err := runShow(t, termCtx, "testyaml-nopw")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml-nopw\n\n", stderr)
		assert.Equal(t, "foo: bar\ninvoice: 0123\nsecret: *****\nunsafe-keys: secret\n", stdout)

		stdout, stderr, err = runShow(t, termCtx, "-f", "testyaml-nopw")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml-nopw\n\n", stderr)
		assert.Equal(t, "\n---\ninvoice: 0123\nfoo: bar\nsecret: hiddenval\nunsafe-keys: secret\n", stdout)

		stdout, stderr, err = runShow(t, termCtx, "-n", "testyaml-nopw")
		require.NoError(t, err)
		assert.Equal(t, "Secret: testyaml-nopw\n\n", stderr)
		assert.Equal(t, rawEntryNoPW, stdout)
	})

	t.Run("showGetContent safecontent with alsoclip returns password and redacted body", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))
		sec := secrets.ParseAKV([]byte(akvWithUnsafe))

		acCtx := WithAlsoClip(ctx, true)
		pw, body, err := act.secrets.showGetContent(acCtx, sec)
		require.NoError(t, err)
		assert.Equal(t, "pw123", pw)
		assert.Equal(t, "foo: *****\nhello: world\nunsafe-keys: foo\n\nBody line 1\n\nBody line 2\notpauth://*****", body)

		// Without alsoclip, password is not returned.
		pw, body, err = act.secrets.showGetContent(ctx, sec)
		require.NoError(t, err)
		assert.Empty(t, pw)
		assert.Equal(t, "foo: *****\nhello: world\nunsafe-keys: foo\n\nBody line 1\n\nBody line 2\notpauth://*****", body)
	})
}

func TestStoreConfigCannotUnhideKeys(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	_ = config.New() // records the path of the root store
	cfg := config.New()
	require.NoError(t, cfg.Set("", "show.hidden-keys", "token"))
	require.NoError(t, cfg.Set("", "show.safecontent", "true"))
	require.NoError(t, cfg.Set("<root>", "show.hidden-keys", "pin"))
	require.NoError(t, cfg.Set("<root>", "show.safecontent", "false"))
	ctx := cfg.WithConfig(t.Context())

	sec := secrets.NewAKV()
	for key, want := range map[string]bool{"token": true, "pin": true, "username": false} {
		assert.Equal(t, want, isUnsafeKey(ctx, key, sec), key)
	}
	assert.True(t, config.UserOrStoreBool(ctx, "show.safecontent"))
}

func TestShowParseArgsAutoClip(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mount    string
		autoclip string
		want     bool
	}{
		{name: "unset"},
		{name: "enabled", autoclip: "true", want: true},
		{name: "disabled", autoclip: "false"},
		{name: "enabled in the store config", mount: "<root>", autoclip: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())

			require.NoError(t, config.New().SetPath(t.TempDir()))
			cfg := config.New()
			if tc.autoclip != "" {
				require.NoError(t, cfg.Set(tc.mount, "show.autoclip", tc.autoclip))
			}
			ctx := cfg.WithConfig(t.Context())

			ctx = showParseArgs(ctx, gptest.CliCtx(ctx, t, "secret"))
			assert.Equal(t, tc.want, IsAlsoClip(ctx), "IsAlsoClip with show.autoclip = %q", tc.autoclip)
		})
	}
}

func TestShowHandleErrorNotificationRedactsRawError(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)
	ctx = WithClip(ctx, true)

	var (
		gotSubj string
		gotMsg  string
	)
	origNotify := notifyFn
	notifyFn = func(_ context.Context, subj, msg string) error {
		gotSubj = subj
		gotMsg = msg

		return nil
	}
	t.Cleanup(func() {
		notifyFn = origNotify
	})

	const sentinel = "SENTINEL_DECRYPT_ERROR_PLAINTEXT"

	t.Run("direct error sends generic notification", func(t *testing.T) {
		gotSubj, gotMsg = "", ""
		err := act.secrets.showHandleError(ctx, gptest.CliCtx(ctx, t, "work/prod"), "work/prod", false, errors.New(sentinel))
		require.Error(t, err)
		assert.Equal(t, "gopass - error", gotSubj)
		assert.Equal(t, "Failed to retrieve secret", gotMsg)
		assert.NotContains(t, gotMsg, sentinel)
	})

	t.Run("fuzzy search error sends generic notification", func(t *testing.T) {
		gotSubj, gotMsg = "", ""
		termCtx := ctxutil.WithTerminal(ctx, true)
		origFuzzy := act.secrets.findFuzzyFn
		act.secrets.findFuzzyFn = func(context.Context, *cli.Command) error {
			return errors.New(sentinel)
		}
		t.Cleanup(func() {
			act.secrets.findFuzzyFn = origFuzzy
		})

		err := act.secrets.showHandleError(termCtx, gptest.CliCtx(termCtx, t, "missing/entry"), "missing/entry", true, store.ErrNotFound)
		require.Error(t, err)
		assert.Equal(t, "gopass - error", gotSubj)
		assert.Equal(t, "Failed to retrieve secret", gotMsg)
		assert.NotContains(t, gotMsg, sentinel)
	})
}
