package action

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/mattn/go-tty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindFormatStringAndTerminalSanitization(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true

	// Create secrets whose names contain format verbs (%s, %v).
	for _, name := range []string{"foo/%s/bar", "foo/%s/baz"} {
		sec := secrets.NewAKV()
		sec.SetPassword("pw")
		require.NoError(t, act.Store.Set(ctx, name, sec))
	}

	// Single match via Find (non-TTY): must print verbatim without %!s(MISSING).
	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctxutil.WithTerminal(ctx, false), &outBuf, &errBuf)
	require.NoError(t, act.Find(tctx, gptest.CliCtx(tctx, t, "foo/%s/bar")))
	assert.Equal(t, "foo/%s/bar\n", outBuf.String())
	assert.NotContains(t, outBuf.String(), "MISSING")

	// Multiple matches via Find (non-TTY): must print verbatim without %!s(MISSING).
	outBuf.Reset()
	require.NoError(t, act.Find(tctx, gptest.CliCtx(tctx, t, "foo/%s/")))
	assert.Contains(t, outBuf.String(), "foo/%s/bar")
	assert.Contains(t, outBuf.String(), "foo/%s/baz")
	assert.NotContains(t, outBuf.String(), "MISSING")
}

func TestShowSafeContentCaseInsensitiveAndOTPAuth(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)
	require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))

	sec := secrets.NewAKV()
	sec.SetPassword("super-secret-line1")
	require.NoError(t, sec.Set("Password", "mixed-case-pw"))
	require.NoError(t, sec.Set("TOTP", "totp-secret-val"))
	require.NoError(t, sec.Set("HOTP", "hotp-secret-val"))
	require.NoError(t, sec.Set("Passkey", "passkey-secret-val"))
	require.NoError(t, sec.Set("Otpauth", "otpauth-key-val"))
	require.NoError(t, sec.Set("Username", "alice"))
	_, err = sec.Write([]byte("  OTPAUTH://totp/Example?secret=JBSWY3DPEHPK3PXP\nnormal body line\n"))
	require.NoError(t, err)
	require.NoError(t, act.Store.Set(ctx, "safetest", sec))

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)
	require.NoError(t, act.Show(tctx, gptest.CliCtx(tctx, t, "safetest")))

	got := outBuf.String()
	assert.NotContains(t, got, "super-secret-line1")
	assert.NotContains(t, got, "mixed-case-pw")
	assert.NotContains(t, got, "totp-secret-val")
	assert.NotContains(t, got, "hotp-secret-val")
	assert.NotContains(t, got, "passkey-secret-val")
	assert.NotContains(t, got, "otpauth-key-val")
	assert.NotContains(t, got, "JBSWY3DPEHPK3PXP")
	assert.Contains(t, got, "Username: alice")
	assert.Contains(t, got, "normal body line")
	assert.Contains(t, got, "otpauth://*****")
}

func TestShowSafeFlagDoesNotMutatePersistentConfig(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)
	require.NoError(t, act.cfg.Set("", "show.safecontent", "false"))

	sec := secrets.NewAKV()
	sec.SetPassword("top-secret-pw")
	require.NoError(t, sec.Set("user", "bob"))
	require.NoError(t, act.Store.Set(ctx, "safeflag", sec))

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// Invoke with --safe: password must be hidden.
	require.NoError(t, act.Show(tctx, gptest.CliCtxWithFlags(tctx, t, map[string]string{"safe": "true"}, "safeflag")))
	assert.NotContains(t, outBuf.String(), "top-secret-pw")
	assert.Contains(t, outBuf.String(), "user: bob")

	// Subsequent invocation without --safe must NOT inherit safecontent=true.
	outBuf.Reset()
	require.NoError(t, act.Show(tctx, gptest.CliCtx(tctx, t, "safeflag")))
	assert.Contains(t, outBuf.String(), "top-secret-pw")
	assert.False(t, config.Bool(ctx, "show.safecontent"))
}

func TestShowRevisionInvalidOffsetAndAliasDomainNoPanic(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	// Invalid negative/zero revision offsets must return error without panicking.
	for _, rev := range []string{"-0", "--1", "-abc"} {
		_, err := act.secrets.parseRevision(ctx, "foo", rev)
		require.Error(t, err, "expected error for revision %q", rev)
	}

	// Alias domain lookup: configure a custom domain alias (example.com -> example.org).
	require.NoError(t, act.cfg.Set("", "domain-alias.example.org.insteadof", "example.com"))
	aliases := pwrules.LookupAliases(ctx, "example.com")
	require.Contains(t, aliases, "example.org")

	sec := secrets.NewAKV()
	sec.SetPassword("alias-pw")
	require.NoError(t, act.Store.Set(ctx, "websites/example.org/user", sec))

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)
	// Showing via example.com resolves via hasAliasDomain and must not nil-panic on cmd.
	require.NoError(t, act.Show(tctx, gptest.CliCtx(tctx, t, "websites/example.com/user")))
	assert.Contains(t, outBuf.String(), "alias-pw")
}

func TestShowPrintOutputSanitizesTerminalButPreservesPipe(t *testing.T) {
	evilName := "sec/\x1b]52;c;cHduZWQ=\x07\u202ename"
	evilBody := "line1\tval\n\x1b[31mevil\x07\r\u202espoof\n"

	var termOut, termErr bytes.Buffer
	termCtx := out.WithWriter(ctxutil.WithTerminal(t.Context(), true), &termOut, &termErr)
	showPrintOutput(termCtx, evilName, evilBody)

	assert.NotContains(t, termErr.String(), "\x1b")
	assert.NotContains(t, termErr.String(), "\u202e")
	assert.NotContains(t, termOut.String(), "\x1b")
	assert.NotContains(t, termOut.String(), "\x07")
	assert.NotContains(t, termOut.String(), "\r")
	assert.NotContains(t, termOut.String(), "\u202e")
	assert.Contains(t, termOut.String(), "line1\tval\n")

	var pipeOut, pipeErr bytes.Buffer
	pipeCtx := out.WithWriter(ctxutil.WithTerminal(t.Context(), false), &pipeOut, &pipeErr)
	showPrintOutput(pipeCtx, evilName, evilBody)
	assert.Equal(t, evilBody, pipeOut.String())
}

func TestOTPPeriodBoundsAndTTYOpenFailure(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// Invalid TOTP periods (0 and huge uint64 that would overflow int64 nanoseconds).
	for _, tc := range []struct {
		name string
		uri  string
	}{
		{"zero period", "otpauth://totp/foo?secret=JBSWY3DPEHPK3PXP&period=0"},
		{"overflow period", "otpauth://totp/foo?secret=JBSWY3DPEHPK3PXP&period=18446744073709551615"},
		{"exceeds max period", "otpauth://totp/foo?secret=JBSWY3DPEHPK3PXP&period=86401"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sec := secrets.NewAKV()
			require.NoError(t, sec.Set("otpauth", tc.uri))
			require.NoError(t, act.Store.Set(ctx, "badotp", sec))

			err := act.otp(tctx, "badotp", "", false, true, false, false, false)
			require.Error(t, err)
		})
	}

	// Failed tty.Open() must return safe no-op closures without panicking.
	t.Run("waitForKeyPress handles tty.Open error safely", func(t *testing.T) {
		origOpen := ttyOpen
		ttyOpen = func() (*tty.TTY, error) {
			return nil, errors.New("no tty available")
		}
		defer func() {
			ttyOpen = origOpen
		}()

		cctx, cancel := context.WithCancel(tctx)
		defer cancel()

		runFn, cleanupFn := waitForKeyPress(cctx, cancel)
		assert.NotPanics(t, func() {
			runFn()
			cleanupFn()
		})
		assert.Error(t, cctx.Err(), "context should be cancelled when tty.Open fails")
	})
}

func TestDeleteKeyRequiresConfirmation(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.NewAKV()
	sec.SetPassword("pw")
	require.NoError(t, sec.Set("api_key", "secret-val"))
	require.NoError(t, act.Store.Set(ctx, "mysec", sec))

	// Without --force and with non-interactive confirmation returning false,
	// deleting a YAML key must abort and leave the key intact.
	require.NoError(t, act.Delete(ctx, gptest.CliCtx(ctx, t, "mysec", "api_key")))

	got, err := act.Store.Get(ctx, "mysec")
	require.NoError(t, err)
	val, found := got.Get("api_key")
	assert.True(t, found, "key should not have been deleted without confirmation")
	assert.Equal(t, "secret-val", val)
}

func TestInsertYAMLConfirmationMaskedPromptAndStdinCap(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.NewAKV()
	sec.SetPassword("pw")
	require.NoError(t, sec.Set("token", "original"))
	require.NoError(t, act.Store.Set(ctx, "mysec", sec))

	// Overwriting an existing key without --force / AlwaysYes must abort.
	err = act.insertYAML(ctx, "mysec", "token", []byte("replacement"), nil)
	require.Error(t, err)

	got, err := act.Store.Get(ctx, "mysec")
	require.NoError(t, err)
	val, _ := got.Get("token")
	assert.Equal(t, "original", val)

	// Interactive insertYAML without --echo must invoke PassPromptFunc (masked prompt), not AskForString.
	var promptCalled bool
	promptCtx := ctxutil.WithInteractive(ctx, true)
	promptCtx = ctxutil.WithForce(promptCtx, true)
	promptCtx = termio.WithPassPromptFunc(promptCtx, func(_ context.Context, _ string) (string, error) {
		promptCalled = true

		return "masked-val", nil
	})
	require.NoError(t, act.insertYAML(promptCtx, "mysec", "token", nil, nil))
	assert.True(t, promptCalled, "insertYAML should use masked PassPromptFunc when echo is false")

	got, err = act.Store.Get(ctx, "mysec")
	require.NoError(t, err)
	val, _ = got.Get("token")
	assert.Equal(t, "masked-val", val)
}

func TestGenerateWeakLengthWarningAndKVPsOnNewSecret(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)
	require.NoError(t, act.cfg.Set("", "generate.autoclip", "false"))

	color.NoColor = true
	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// Length < 12 must emit ADR A-06 warning even in non-interactive mode.
	require.NoError(t, act.Generate(tctx, gptest.CliCtx(tctx, t, "shortsec", "8")))
	assert.Contains(t, errBuf.String(), "Generating a password of only 8 characters")

	// Length >= 12 must not emit the warning, and CLI kvps must be preserved on new secret.
	outBuf.Reset()
	errBuf.Reset()
	require.NoError(t, act.Generate(tctx, gptest.CliCtx(tctx, t, "newsec", "16", "user=alice", "url=https://example.com?a=1&b=2")))
	assert.NotContains(t, errBuf.String(), "Generating a password of only")

	got, err := act.Store.Get(ctx, "newsec")
	require.NoError(t, err)
	assert.Len(t, got.Password(), 16)
	uVal, ok := got.Get("user")
	assert.True(t, ok)
	assert.Equal(t, "alice", uVal)

	// Overwriting an existing key via generate without --force must require confirmation.
	noConfirmCtx := ctxutil.WithAlwaysYes(tctx, false)
	err = act.Generate(noConfirmCtx, gptest.CliCtx(noConfirmCtx, t, "newsec", "user", "16"))
	require.Error(t, err)
	got, err = act.Store.Get(ctx, "newsec")
	require.NoError(t, err)
	uVal, _ = got.Get("user")
	assert.Equal(t, "alice", uVal)
}

func TestGeneratePasswordForRuleEmptyLengthAndZeroMaxlen(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// Empty length + rule with Maxlen=0 (like google.com) must succeed without infinite recursion.
	rule := pwrules.Rule{
		Minlen:   8,
		Maxlen:   0,
		Required: []string{"digit", "lower", "upper"},
		Allowed:  []string{"ascii-printable"},
	}
	pw, err := act.generate.generatePasswordForRule(tctx, "", "google.com", rule)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(pw), 8)
}

func TestCopyMoveLinkValidationAndDirOverwrite(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	// Reject invalid destination names in Copy, Move, Link.
	for _, bad := range []string{"../escape", ".git/config", "dir/-flag"} {
		require.Error(t, act.Copy(ctx, gptest.CliCtx(ctx, t, "foo", bad)))
		require.Error(t, act.Move(ctx, gptest.CliCtx(ctx, t, "foo", bad)))
		require.Error(t, act.Link(ctx, gptest.CliCtx(ctx, t, "foo", bad)))
	}

	// Copy/Move into an existing directory where target entry already exists must confirm (abort when declined).
	sec := secrets.NewAKV()
	sec.SetPassword("existing-in-dir")
	require.NoError(t, act.Store.Set(ctx, "dir/foo", sec))

	require.Error(t, act.Copy(ctx, gptest.CliCtx(ctx, t, "foo", "dir")))
	require.Error(t, act.Move(ctx, gptest.CliCtx(ctx, t, "foo", "dir")))

	got, err := act.Store.Get(ctx, "dir/foo")
	require.NoError(t, err)
	assert.Equal(t, "existing-in-dir", got.Password())
}

func TestCopyMoveDirToRootConfirmsRealTarget(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.NewAKV()
	sec.SetPassword("from-folder")
	require.NoError(t, act.Store.Set(ctx, "dir/bar", sec))

	// Nothing at the root is replaced, so there is nothing to confirm.
	require.NoError(t, act.Copy(ctx, gptest.CliCtx(ctx, t, "dir/", ".")))

	got, err := act.Store.Get(ctx, "bar")
	require.NoError(t, err)
	assert.Equal(t, "from-folder", got.Password())

	// Now "bar" exists at the root and must not be replaced without confirmation.
	atRoot := secrets.NewAKV()
	atRoot.SetPassword("at-root")
	require.NoError(t, act.Store.Set(ctx, "bar", atRoot))

	require.Error(t, act.Move(ctx, gptest.CliCtx(ctx, t, "dir/", ".")))

	got, err = act.Store.Get(ctx, "bar")
	require.NoError(t, err)
	assert.Equal(t, "at-root", got.Password())
}

func TestDoctorPermissionsAndGoGitRemote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits not applicable on Windows")
	}

	u := gptest.NewUnitTester(t)
	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// 0o750 triggers a 0o077 warning without hard failure.
	require.NoError(t, os.Chmod(u.StoreDir(""), 0o750))
	require.NoError(t, act.misc.doctorCheckStorePermissions(tctx))
	assert.Contains(t, errBuf.String(), "overly permissive mode")

	// 0o777 triggers a hard failure.
	errBuf.Reset()
	require.NoError(t, os.Chmod(u.StoreDir(""), 0o777))
	err = act.misc.doctorCheckStorePermissions(tctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "world-writable")

	// Restore 0o700 so cleanup and subsequent checks are clean.
	require.NoError(t, os.Chmod(u.StoreDir(""), 0o700))

	// GoGit store without remote emits warning via doctorCheckGitRemote.
	t.Run("gogit remote warning", func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "gogit-store")
		gctx := backend.WithStorageBackend(ctx, backend.GoGit)
		gctx = backend.WithCryptoBackend(gctx, backend.Plain)
		t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
		require.NoError(t, os.MkdirAll(gdir, 0o700))

		st, err := backend.InitStorage(gctx, backend.GoGit, gdir)
		require.NoError(t, err)
		require.NotNil(t, st)
		assert.Equal(t, "gogit", st.Name())

		require.NoError(t, os.WriteFile(filepath.Join(gdir, ".plain-id"), []byte("0xFEEDBEEF\n"), 0o600))
		require.NoError(t, act.Store.AddMount(gctx, "gogitmnt", gdir))

		var gOut, gErr bytes.Buffer
		dctx := out.WithWriter(gctx, &gOut, &gErr)
		act.misc.doctorCheckGitRemote(dctx)
		assert.Contains(t, gErr.String(), "gogitmnt")
		assert.Contains(t, gErr.String(), "no git remote configured")
	})
}

func TestHistorySanitizesTerminalEscapes(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithTerminal(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = backend.WithStorageBackend(ctx, backend.GoGit)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	gdir := filepath.Join(t.TempDir(), "hist-store")
	require.NoError(t, os.MkdirAll(gdir, 0o700))
	st, err := backend.InitStorage(ctx, backend.GoGit, gdir)
	require.NoError(t, err)
	require.NoError(t, st.InitConfig(ctx, "Evil \x1b]52;c;cHduZWQ=\x07User", "evil\u202e@example.com"))
	require.NoError(t, os.WriteFile(filepath.Join(gdir, ".plain-id"), []byte("0xFEEDBEEF\n"), 0o600))
	require.NoError(t, act.Store.AddMount(ctx, "histmnt", gdir))

	sec := secrets.NewAKV()
	sec.SetPassword("pw")
	commitMsg := "subject \x1b]52;c;cHduZWQ=\x07\u202espoof"
	require.NoError(t, act.Store.Set(ctxutil.WithCommitMessage(ctx, commitMsg), "histmnt/histsec", sec))

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)
	require.NoError(t, act.History(tctx, gptest.CliCtx(tctx, t, "histmnt/histsec")))

	got := outBuf.String()
	require.NotEmpty(t, got)
	assert.NotContains(t, got, "\x1b")
	assert.NotContains(t, got, "\x07")
	assert.NotContains(t, got, "\u202e")
	assert.Contains(t, got, "subject")
}
