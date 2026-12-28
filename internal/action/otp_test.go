package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOTP(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	t.Run("display non-otp secret", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.OTP(ctx, gptest.CliCtx(ctx, t, "foo")))
	})

	t.Run("create and display valid OTP", func(t *testing.T) {
		defer buf.Reset()
		sec := secrets.NewAKV()
		sec.SetPassword("foo")
		key, err := totp.Generate(totp.GenerateOpts{
			Issuer:      "gopass",
			AccountName: "foo",
		})
		require.NoError(t, err)
		_, err = sec.Write([]byte(key.URL() + "\n"))
		require.NoError(t, err)
		require.NoError(t, act.Store.Set(ctx, "bar", sec))

		require.NoError(t, act.OTP(ctx, gptest.CliCtx(ctx, t, "bar")))

		// add some unrelated body material, it should still work
		_, err = sec.Write([]byte("more body content, unrelated to otp"))
		require.NoError(t, err)
		require.NoError(t, act.Store.Set(ctx, "bar", sec))

		require.NoError(t, act.OTP(ctx, gptest.CliCtx(ctx, t, "bar")))
	})

	t.Run("copy to clipboard", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.otp(ctx, "bar", "", true, false, false, false, false))
	})

	t.Run("copy to clipboard chained", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.otp(ctx, "bar", "", true, false, false, true, false))
	})

	t.Run("write QR file", func(t *testing.T) {
		defer buf.Reset()
		fn := filepath.Join(u.Dir, "qr.png")
		require.NoError(t, act.OTP(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"qr": fn}, "bar")))
		assert.FileExists(t, fn)
	})
}

func TestOTPHOTPInteractiveGeneratesSingleCode(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	// A short period keeps the test fast if the command waits for the code to "expire".
	sec := secrets.NewAKV()
	require.NoError(t, sec.Set("otpauth", "otpauth://hotp/foo?secret=JBSWY3DPEHPK3PXP&period=1"))
	require.NoError(t, sec.Set("counter", "1"))
	require.NoError(t, act.Store.Set(ctx, "hotp", sec))

	ctx = ctxutil.WithTerminal(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	require.NoError(t, act.otp(ctx, "hotp", "", false, false, false, false, false))
	require.NoError(t, ctx.Err(), "command kept running after printing the HOTP code")

	got, err := act.Store.Get(ctx, "hotp")
	require.NoError(t, err)
	counter, found := got.Get("counter")
	require.True(t, found)
	assert.Equal(t, "2", counter)
}

func TestOTPHOTPUsesURLCounterFallback(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	ctx = out.WithWriter(ctx, buf, buf)

	const secret = "JBSWY3DPEHPK3PXP"
	sec := secrets.NewAKV()
	require.NoError(t, sec.Set("otpauth", "otpauth://hotp/foo?secret="+secret+"&counter=42"))
	require.NoError(t, act.Store.Set(ctx, "hotp-url", sec))

	require.NoError(t, act.otp(ctx, "hotp-url", "", false, false, false, false, false))

	wantCode, err := hotp.GenerateCode(secret, 42)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), wantCode)

	got, err := act.Store.Get(ctx, "hotp-url")
	require.NoError(t, err)
	counter, found := got.Get("counter")
	require.True(t, found)
	assert.Equal(t, "43", counter)

	// Subsequent call must use the persisted counter (43) over the URL counter (42).
	buf.Reset()
	require.NoError(t, act.otp(ctx, "hotp-url", "", false, false, false, false, false))

	wantNextCode, err := hotp.GenerateCode(secret, 43)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), wantNextCode)

	got, err = act.Store.Get(ctx, "hotp-url")
	require.NoError(t, err)
	counter, found = got.Get("counter")
	require.True(t, found)
	assert.Equal(t, "44", counter)
}

func TestOTPHOTPCounterZero(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	ctx = out.WithWriter(ctx, buf, buf)

	const secret = "JBSWY3DPEHPK3PXP"

	// RFC 4226 counters start at 0, so an explicit 0 must not be read as "unset".
	wantCode, err := hotp.GenerateCode(secret, 0)
	require.NoError(t, err)

	fromURL := secrets.NewAKV()
	require.NoError(t, fromURL.Set("otpauth", "otpauth://hotp/foo?secret="+secret+"&counter=0"))

	fromField := secrets.NewAKV()
	require.NoError(t, fromField.Set("otpauth", "otpauth://hotp/foo?secret="+secret+"&counter=42"))
	require.NoError(t, fromField.Set("counter", "0"))

	for name, sec := range map[string]*secrets.AKV{"hotp-url-zero": fromURL, "hotp-field-zero": fromField} {
		require.NoError(t, act.Store.Set(ctx, name, sec))

		buf.Reset()
		require.NoError(t, act.otp(ctx, name, "", false, false, false, false, false))
		assert.Contains(t, buf.String(), wantCode, name)

		got, err := act.Store.Get(ctx, name)
		require.NoError(t, err)
		counter, found := got.Get("counter")
		require.True(t, found, name)
		assert.Equal(t, "1", counter, name)
	}
}
