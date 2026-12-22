package api_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/passkey"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type part2Fixture struct {
	rootDir   string
	strictDir string
	roDir     string
}

func setupPart2Store(t *testing.T) (context.Context, *api.Gopass, part2Fixture) {
	t.Helper()

	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	rootDir := filepath.Join(td, "root")
	strictDir := filepath.Join(td, "strict-mount")
	roDir := filepath.Join(td, "ro-mount")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.MkdirAll(strictDir, 0o700))
	require.NoError(t, os.MkdirAll(roDir, 0o700))

	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(strictDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(roDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	// Per-mount policy tightening for GeneratePassword tests.
	strictCfg := "[generate]\n\tlength = 40\n\tstrict = true\n\tsymbols = true\n[pwgen]\n\txkcd-len = 6\n"
	require.NoError(t, os.WriteFile(filepath.Join(strictDir, "config"), []byte(strictCfg), 0o600))

	// Read-only mount for HOTP read-only test.
	require.NoError(t, os.WriteFile(filepath.Join(roDir, "config"), []byte("[core]\n\treadonly = true\n"), 0o600))
	require.NoError(t, os.WriteFile(
		filepath.Join(roDir, "ro-hotp.txt"),
		[]byte("pw\notpauth: otpauth://hotp/RO:user@example.com?secret=JBSWY3DPEHPK3PXP&issuer=RO\ncounter: 7\n"),
		0o600,
	))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))
	require.NoError(t, cfg.SetMountPath("strict", strictDir))
	require.NoError(t, cfg.SetMountPath("readonly", roDir))
	require.NoError(t, cfg.SetMountPath("broken", filepath.Join(td, "missing-mount")))

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.NewWithOptions(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = gp.Close(ctx)
	})

	return ctx, gp, part2Fixture{
		rootDir:   rootDir,
		strictDir: strictDir,
		roDir:     roDir,
	}
}

func TestAPIOTPCode(t *testing.T) {
	ctx, gp, _ := setupPart2Store(t)

	// 1. Valid TOTP via otpauth:// URL.
	totpSec := secrets.New()
	totpSec.SetPassword("my-login-pw")
	require.NoError(t, totpSec.Set("otpauth", "otpauth://totp/Example:alice@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Example&period=30&digits=6"))
	require.NoError(t, gp.Set(ctx, "otp/totp-url", totpSec))

	code, err := gp.OTPCode(ctx, "otp/totp-url")
	require.NoError(t, err)
	assert.Equal(t, "totp", code.Type)
	assert.Len(t, code.Code, 6)
	assert.Equal(t, 6, code.Digits)
	assert.Equal(t, 30, code.Period)
	assert.GreaterOrEqual(t, code.Remaining, 1)
	assert.LessOrEqual(t, code.Remaining, 30)
	require.NotNil(t, code.ExpiresAt)
	assert.Equal(t, "Example", code.Issuer)
	assert.Equal(t, "alice@example.com", code.Label)
	assert.Zero(t, code.Counter)

	// SafeStr must redact the code value.
	assert.NotContains(t, code.SafeStr(), code.Code)

	// JSON serialization omits raw seed/URI and includes structured fields.
	rawJSON, err := json.Marshal(code)
	require.NoError(t, err)
	assert.Contains(t, string(rawJSON), `"type":"totp"`)
	assert.NotContains(t, string(rawJSON), "JBSWY3DPEHPK3PXP")

	// 2. Valid TOTP via totp: KV field with spaced secret.
	totpKV := secrets.New()
	totpKV.SetPassword("pw")
	require.NoError(t, totpKV.Set("totp", "JBSW Y3DP EHPK 3PXP"))
	require.NoError(t, gp.Set(ctx, "otp/totp-kv", totpKV))

	kvCode, err := gp.OTPCode(ctx, "otp/totp-kv")
	require.NoError(t, err)
	assert.Equal(t, "totp", kvCode.Type)
	assert.Len(t, kvCode.Code, 6)

	// 3. Valid HOTP persists incremented counter across calls.
	hotpSec := secrets.New()
	hotpSec.SetPassword("pw")
	require.NoError(t, hotpSec.Set("otpauth", "otpauth://hotp/Corp:bob@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Corp"))
	require.NoError(t, hotpSec.Set("counter", "1"))
	require.NoError(t, gp.Set(ctx, "otp/hotp", hotpSec))

	hotp1, err := gp.OTPCode(ctx, "otp/hotp")
	require.NoError(t, err)
	assert.Equal(t, "hotp", hotp1.Type)
	assert.Equal(t, uint64(1), hotp1.Counter)
	assert.Nil(t, hotp1.ExpiresAt)
	assert.Zero(t, hotp1.Period)
	assert.Equal(t, "Corp", hotp1.Issuer)
	assert.Equal(t, "bob@example.com", hotp1.Label)

	hotp2, err := gp.OTPCode(ctx, "otp/hotp")
	require.NoError(t, err)
	assert.Equal(t, "hotp", hotp2.Type)
	assert.Equal(t, uint64(2), hotp2.Counter)
	assert.NotEqual(t, hotp1.Code, hotp2.Code)

	// 4. HOTP on core.readonly mount still computes code without mutating the store.
	roHotp1, err := gp.OTPCode(ctx, "readonly/ro-hotp")
	require.NoError(t, err)
	assert.Equal(t, "hotp", roHotp1.Type)
	assert.Equal(t, uint64(7), roHotp1.Counter)

	roHotp2, err := gp.OTPCode(ctx, "readonly/ro-hotp")
	require.NoError(t, err)
	assert.Equal(t, uint64(7), roHotp2.Counter)
	assert.Equal(t, roHotp1.Code, roHotp2.Code)

	// 5. Invalid/missing OTP secrets return errors without leaking the seed or URI.
	const sensitiveSeed = "SUPERSECRETSEEDVALUE999"
	badCases := []struct {
		name string
		sec  func() gopass.Secret
	}{
		{
			name: "otp/bad-url",
			sec: func() gopass.Secret {
				s := secrets.New()
				s.SetPassword("pw")
				_ = s.Set("otpauth", "otpauth://totp/x?secret="+sensitiveSeed+"\x7f%zz")

				return s
			},
		},
		{
			name: "otp/bad-totp-kv",
			sec: func() gopass.Secret {
				s := secrets.New()
				s.SetPassword("pw")
				_ = s.Set("totp", sensitiveSeed+"!@#$")

				return s
			},
		},
		{
			name: "otp/no-otp",
			sec: func() gopass.Secret {
				s := secrets.New()
				s.SetPassword(sensitiveSeed + "-not-base32!")

				return s
			},
		},
	}

	for _, tc := range badCases {
		require.NoError(t, gp.Set(ctx, tc.name, tc.sec()))
		_, err := gp.OTPCode(ctx, tc.name)
		require.Error(t, err, "expected error for %s", tc.name)
		assert.NotContains(t, err.Error(), sensitiveSeed, "error for %s leaked OTP seed", tc.name)
	}

	// 6. store.ValidateSecretName rejects unsafe paths before touching storage.
	for _, badName := range []string{"", "../escape", ".git/config", "-leading", "a//b", "a\\b"} {
		_, err := gp.OTPCode(ctx, badName)
		require.Error(t, err, "OTPCode(%q) must reject invalid secret name", badName)
	}
}

func TestAPIGeneratePasswordAndMonotonicPolicyFloors(t *testing.T) {
	ctx, gp, f := setupPart2Store(t)
	rootDir := f.rootDir

	// 1. Standard generation without mount floors honors caller length & symbols.
	pw, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mode:    api.PasswordGenStandard,
		Length:  16,
		Symbols: false,
	})
	require.NoError(t, err)
	assert.Len(t, pw, 16)
	assert.False(t, strings.ContainsAny(pw, pwgen.Syms), "symbols=false must not emit symbols")

	// Default length (0 -> 24) and strict with symbols.
	strictPW, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Strict:  true,
		Symbols: true,
	})
	require.NoError(t, err)
	assert.Len(t, strictPW, config.DefaultPasswordLength)
	assert.True(t, strings.ContainsAny(strictPW, pwgen.Lower))
	assert.True(t, strings.ContainsAny(strictPW, pwgen.Upper))
	assert.True(t, strings.ContainsAny(strictPW, pwgen.Digits))
	assert.True(t, strings.ContainsAny(strictPW, pwgen.Syms))

	// Custom charset (strict).
	customPW, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Length:  12,
		Strict:  true,
		Charset: "abcABC123",
	})
	require.NoError(t, err)
	assert.Len(t, customPW, 12)
	assert.True(t, strings.ContainsAny(customPW, "abc"))
	assert.True(t, strings.ContainsAny(customPW, "ABC"))
	assert.True(t, strings.ContainsAny(customPW, "123"))

	// 2. Memorable mode.
	memPW, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mode:    api.PasswordGenMemorable,
		Length:  20,
		Symbols: true,
		Strict:  true,
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(memPW), 20)
	assert.True(t, strings.ContainsAny(memPW, pwgen.Syms))

	// 3. XKCD mode (custom delimiter & word count).
	// Use "_" rather than "-" because the EFF wordlist includes hyphenated words (e.g. "drop-down").
	xkcdPW, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mode:          api.PasswordGenXKCD,
		Length:        5,
		XKCDDelimiter: "_",
		XKCDLang:      "en",
	})
	require.NoError(t, err)
	assert.Len(t, strings.Split(xkcdPW, "_"), 5)

	// 4. Monotonic mount EffectivePolicy floors enforced when opts.Mount is set.
	// Mount "strict" enforces generate.length=40, strict=true, symbols=true, pwgen.xkcd-len=6.
	flooredPW, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mount:   "strict",
		Length:  8,
		Strict:  false,
		Symbols: false,
	})
	require.NoError(t, err)
	assert.Len(t, flooredPW, 40, "mount generate.length floor must clamp caller length")
	assert.True(t, strings.ContainsAny(flooredPW, pwgen.Lower))
	assert.True(t, strings.ContainsAny(flooredPW, pwgen.Upper))
	assert.True(t, strings.ContainsAny(flooredPW, pwgen.Digits))
	assert.True(t, strings.ContainsAny(flooredPW, pwgen.Syms), "mount generate.symbols floor must be enforced")

	// Caller MAY tighten beyond the floor (e.g. 52 > 40).
	tighterPW, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mount:  "strict",
		Length: 52,
	})
	require.NoError(t, err)
	assert.Len(t, tighterPW, 52)

	// Custom charset lacking symbols MUST be rejected when mount policy requires symbols.
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mount:   "strict",
		Charset: "abcABC123",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symbol")

	// XKCD word count floor enforced for mount "strict" (6 words even when caller asks for 2).
	// Use "_" rather than "-" because the EFF wordlist includes hyphenated words (e.g. "drop-down").
	flooredXKCD, err := gp.GeneratePassword(ctx, api.PasswordGenOptions{
		Mount:         "strict",
		Mode:          api.PasswordGenXKCD,
		Length:        2,
		XKCDDelimiter: "_",
	})
	require.NoError(t, err)
	assert.Len(t, strings.Split(flooredXKCD, "_"), 6)

	// "<root>" enforces root store config floors as well.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "config"), []byte("[generate]\n\tlength = 30\n"), 0o600))
	gpReload, err := api.NewWithOptions(ctx)
	require.NoError(t, err)
	defer func() { _ = gpReload.Close(ctx) }()

	rootFlooredPW, err := gpReload.GeneratePassword(ctx, api.PasswordGenOptions{
		Mount:  "<root>",
		Length: 10,
	})
	require.NoError(t, err)
	assert.Len(t, rootFlooredPW, 30)

	// 5. Validation errors.
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{Length: -1})
	require.Error(t, err)
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{Length: 10000})
	require.Error(t, err)
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{Mode: api.PasswordGenXKCD, Length: 100})
	require.Error(t, err)
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{Mode: "invalid-mode"})
	require.Error(t, err)
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{Mount: "unknown-mount"})
	require.Error(t, err)
	_, err = gp.GeneratePassword(ctx, api.PasswordGenOptions{Mount: "../escape"})
	require.Error(t, err)
}

func TestAPIAudit(t *testing.T) {
	ctx, _, f := setupPart2Store(t)
	rootDir := f.rootDir

	// Enable audit.hibp-use-api in user config to prove api.Audit STILL makes
	// zero HIBP network calls unless opts.CheckHIBP is explicitly true!
	cfg := config.New()
	require.NoError(t, cfg.Set("", "audit.hibp-use-api", "true"))

	gpAudit, err := api.NewWithOptions(ctx)
	require.NoError(t, err)
	defer func() { _ = gpAudit.Close(ctx) }()

	const (
		strongPW  = "X9!vQ2#mK8$pL5@nR3^wZ7&bT4"
		dupPW     = "SharedDupPass!9#kM2$vN7@qW"
		weakPW    = "12345"
		ignoredPW = "abc"
	)

	setPW := func(name, pw string, extra map[string]string) {
		sec := secrets.New()
		sec.SetPassword(pw)
		for k, v := range extra {
			require.NoError(t, sec.Set(k, v))
		}
		require.NoError(t, gpAudit.Set(ctx, name, sec))
	}

	setPW("app/strong", strongPW, nil)
	setPW("app/weak", weakPW, nil)
	setPW("app/same-name", "same-name", nil)
	setPW("app/dup-a", dupPW, nil)
	setPW("app/dup-b", dupPW, nil)
	setPW("app/expired-tok", strongPW+"-exp", map[string]string{"expire": "2020-01-01"})
	setPW("ignored/weak-skip", ignoredPW, nil)

	// Exclude ignored/* via .gopass-audit-ignore.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gopass-audit-ignore"), []byte("^ignored/\n"), 0o600))

	expiryDays := 30
	report, err := gpAudit.Audit(ctx, api.AuditOptions{
		Filter:     "app",
		ExpiryDays: &expiryDays,
	})
	require.NoError(t, err)
	assert.Equal(t, 6, report.Checked)
	assert.Equal(t, 0, report.Excluded)

	byName := make(map[string]api.AuditSecretReport, len(report.Secrets))
	for _, sr := range report.Secrets {
		byName[sr.Name] = sr
		for _, f := range sr.Findings {
			assert.NotEqual(t, "hibp", f.Analyzer, "HIBP must never run unless CheckHIBP is explicitly enabled")
		}
	}

	// Weak password flagged by crunchy.
	assert.True(t, hasAnalyzerFinding(byName["app/weak"], "crunchy"))
	// Equals-name flagged.
	assert.True(t, hasAnalyzerFinding(byName["app/same-name"], "equals-name"))
	// Duplicate/shared passwords flagged on both entries.
	assert.True(t, hasAnalyzerFinding(byName["app/dup-a"], "duplicates"))
	assert.True(t, hasAnalyzerFinding(byName["app/dup-b"], "duplicates"))
	// Expired token flagged.
	assert.True(t, hasAnalyzerFinding(byName["app/expired-tok"], "expiry"))

	// Full audit honors .gopass-audit-ignore and excludes ignored/weak-skip.
	fullReport, err := gpAudit.Audit(ctx, api.AuditOptions{})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, fullReport.Excluded, 1)
	for _, sr := range fullReport.Secrets {
		assert.NotEqual(t, "ignored/weak-skip", sr.Name)
	}

	// JSON output must never leak any plaintext password values.
	rawJSON, err := json.Marshal(report)
	require.NoError(t, err)
	for _, secretVal := range []string{strongPW, dupPW, weakPW, ignoredPW} {
		assert.NotContains(t, string(rawJSON), secretVal, "AuditReport JSON leaked plaintext password")
	}

	// Filtering an unavailable mount fails closed.
	_, err = gpAudit.Audit(ctx, api.AuditOptions{Filter: "broken"})
	require.Error(t, err)
}

func hasAnalyzerFinding(sr api.AuditSecretReport, analyzer string) bool {
	for _, f := range sr.Findings {
		if f.Analyzer == analyzer {
			return true
		}
	}

	return false
}

func TestAPIPasskeysMetadataAndAuthenticator(t *testing.T) {
	ctx, gp, _ := setupPart2Store(t)

	consent := func(_ context.Context, _ passkey.ConsentRequest) (passkey.Consent, error) {
		return passkey.Consent{Present: true, Verified: true}, nil
	}

	auth, err := gp.PasskeyAuthenticator(ctx, consent)
	require.NoError(t, err)
	require.NotNil(t, auth)

	// Register two passkeys under different Relying Parties.
	_, entry1, err := auth.Register(ctx, passkey.Origin{Origin: "https://example.com"}, &passkey.CreationOptions{
		Challenge: []byte("challenge-example-1"),
		RP:        passkey.RelyingParty{Name: "Example"},
		User: passkey.User{
			ID:          []byte("user-alice-1"),
			Name:        "alice@example.com",
			DisplayName: "Alice",
		},
		PubKeyCredParams: []passkey.CredentialParameter{{Type: "public-key", Alg: passkey.ES256}},
	})
	require.NoError(t, err)
	require.NotNil(t, entry1)

	_, entry2, err := auth.Register(ctx, passkey.Origin{Origin: "https://other.org"}, &passkey.CreationOptions{
		Challenge: []byte("challenge-other-2"),
		RP:        passkey.RelyingParty{Name: "Other"},
		User: passkey.User{
			ID:          []byte("user-bob-2"),
			Name:        "bob@other.org",
			DisplayName: "Bob",
		},
		PubKeyCredParams: []passkey.CredentialParameter{{Type: "public-key", Alg: passkey.EdDSA}},
	})
	require.NoError(t, err)
	require.NotNil(t, entry2)

	// List all passkeys via gp.Passkeys(ctx).
	all, err := gp.Passkeys(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)

	assert.Equal(t, "example.com", all[0].RPID)
	assert.Equal(t, "alice@example.com", all[0].UserName)
	assert.Equal(t, "Alice", all[0].UserDisplayName)
	assert.Equal(t, "ES256", all[0].Algorithm)
	assert.Equal(t, passkey.Base64URL(entry1.Credential.ID).String(), all[0].CredentialID)
	assert.True(t, all[0].BackupEligible)
	assert.True(t, all[0].BackupState)
	assert.NotNil(t, all[0].Created)

	assert.Equal(t, "other.org", all[1].RPID)
	assert.Equal(t, "EdDSA", all[1].Algorithm)

	// Filter by RP ID.
	filtered, err := gp.Passkeys(ctx, "example.com")
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	assert.Equal(t, "example.com", filtered[0].RPID)

	// Verify serialized JSON contains zero private key fields/material.
	rawJSON, err := json.Marshal(all)
	require.NoError(t, err)
	jsonStr := string(rawJSON)
	assert.NotContains(t, jsonStr, `"key"`)
	assert.NotContains(t, jsonStr, `"private"`)
	assert.NotContains(t, jsonStr, "BEGIN PRIVATE KEY")

	// Zero-value Gopass fails closed with ErrNotInitialized.
	var uninit api.Gopass
	_, err = uninit.Passkeys(ctx)
	require.ErrorIs(t, err, api.ErrNotInitialized)
	_, err = uninit.PasskeyStore(ctx)
	require.ErrorIs(t, err, api.ErrNotInitialized)
	_, err = uninit.PasskeyAuthenticator(ctx, consent)
	require.ErrorIs(t, err, api.ErrNotInitialized)
}

type apiCompatContract interface {
	gopass.Store
	Mounts(ctx context.Context) ([]api.MountInfo, error)
	AddMount(ctx context.Context, alias, path string, keys ...string) error
	RemoveMount(ctx context.Context, alias string) error
	CloneMount(ctx context.Context, alias, repoURL, path string) error
	ListTree(ctx context.Context) (*api.TreeNode, error)
	Search(ctx context.Context, query string) ([]api.SearchResult, error)
	Copy(ctx context.Context, src, dest string) error
	Link(ctx context.Context, src, dest string) error
	RawGet(ctx context.Context, name, revision string) ([]byte, error)
	ListConflicts(ctx context.Context) ([]api.Conflict, error)
	ResolveConflict(ctx context.Context, name, conflictPath string, choice api.ConflictChoice) error
	EffectivePolicy(ctx context.Context, mount string) (api.Policy, error)
	Recipients(ctx context.Context, mount string) (*api.RecipientList, error)
	AddRecipient(ctx context.Context, mount, id string) error
	RemoveRecipient(ctx context.Context, mount, id string) error
	DiagnoseRecipients(ctx context.Context, mount string) ([]api.RecipientDiagnostic, error)
	RecipientPinStatuses(ctx context.Context, mount string) ([]api.RecipientPinStatus, error)
	AckRecipients(ctx context.Context, mount string, expected ...api.RecipientPinStatus) error
	OTPCode(ctx context.Context, name string) (*api.OTPCode, error)
	GeneratePassword(ctx context.Context, opts api.PasswordGenOptions) (string, error)
	Audit(ctx context.Context, opts api.AuditOptions) (*api.AuditReport, error)
	Passkeys(ctx context.Context, rpID ...string) ([]api.PasskeyInfo, error)
	PasskeyStore(ctx context.Context) (*passkey.Store, error)
	PasskeyAuthenticator(ctx context.Context, consent passkey.ConsentFunc) (*passkey.Authenticator, error)
	Sync(ctx context.Context) error
	SyncMount(ctx context.Context, mount string) error
	Revisions(ctx context.Context, name string) ([]string, error)
	ListRevisions(ctx context.Context, name string) ([]api.Revision, error)
	Lock() error
	Close(ctx context.Context) error
}

func TestAPIADRA12BackwardCompatibility(t *testing.T) {
	// Compile-time assertions that gopass.Store, api.New, NewWithOptions, and
	// all G0-7 / G0-8 exported method signatures remain 100% backward compatible (ADR A-12).
	var _ apiCompatContract = (*api.Gopass)(nil)

	newFn := api.New
	newWithOptsFn := api.NewWithOptions
	optCB := api.WithHostCallbacks(api.HostCallbacks{})
	optReq := api.WithRequireKeyProviders(false)
	optDepth := api.WithCloneDepth(0)
	require.NotNil(t, newFn)
	require.NotNil(t, newWithOptsFn)
	require.NotNil(t, optCB)
	require.NotNil(t, optReq)
	require.NotNil(t, optDepth)

	// Runtime verification that legacy api.New(ctx) continues to work identically.
	ctx, _, _ := setupPart2Store(t)
	legacy, err := newFn(ctx)
	require.NoError(t, err)
	defer func() { _ = legacy.Close(ctx) }()

	list, err := legacy.List(ctx)
	require.NoError(t, err)
	assert.Contains(t, list, "readonly/ro-hotp")
}

func TestAPIPart2ConcurrentRaceSafety(t *testing.T) {
	ctx, gp, _ := setupPart2Store(t)

	totpSec := secrets.New()
	totpSec.SetPassword("StrongPass!123#XYZ")
	require.NoError(t, totpSec.Set("otpauth", "otpauth://totp/Race:u@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Race"))
	require.NoError(t, gp.Set(ctx, "race/totp", totpSec))

	hotpSec := secrets.New()
	hotpSec.SetPassword("StrongPass!456#XYZ")
	require.NoError(t, hotpSec.Set("otpauth", "otpauth://hotp/Race:h@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Race"))
	require.NoError(t, hotpSec.Set("counter", "1"))
	require.NoError(t, gp.Set(ctx, "race/hotp", hotpSec))

	consent := func(_ context.Context, _ passkey.ConsentRequest) (passkey.Consent, error) {
		return passkey.Consent{Present: true, Verified: true}, nil
	}
	auth, err := gp.PasskeyAuthenticator(ctx, consent)
	require.NoError(t, err)
	_, _, err = auth.Register(ctx, passkey.Origin{Origin: "https://race.example.com"}, &passkey.CreationOptions{
		Challenge: []byte("race-challenge"),
		RP:        passkey.RelyingParty{Name: "Race"},
		User:      passkey.User{ID: []byte("race-user"), Name: "race@example.com"},
	})
	require.NoError(t, err)

	var (
		wg          sync.WaitGroup
		errMu       sync.Mutex
		errs        []error
		hotpMu      sync.Mutex
		hotpCounter = make(map[uint64]bool)
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		errs = append(errs, err)
		errMu.Unlock()
	}

	for range 4 {
		wg.Go(func() {
			for range 5 {
				_, rErr := gp.Recipients(ctx, "")
				recordErr(rErr)

				_, dErr := gp.DiagnoseRecipients(ctx, "")
				recordErr(dErr)

				statuses, pErr := gp.RecipientPinStatuses(ctx, "")
				recordErr(pErr)
				if len(statuses) > 0 {
					_ = gp.AckRecipients(ctx, "", statuses...)
				}

				c, oErr := gp.OTPCode(ctx, "race/totp")
				recordErr(oErr)
				if c != nil {
					assert.Equal(t, "totp", c.Type)
				}

				hc, hErr := gp.OTPCode(ctx, "race/hotp")
				recordErr(hErr)
				if hc != nil {
					hotpMu.Lock()
					assert.False(t, hotpCounter[hc.Counter], "duplicate HOTP counter %d under concurrent access", hc.Counter)
					hotpCounter[hc.Counter] = true
					hotpMu.Unlock()
				}

				pw, gErr := gp.GeneratePassword(ctx, api.PasswordGenOptions{Mount: "strict", Length: 12})
				recordErr(gErr)
				assert.Len(t, pw, 40)

				rep, aErr := gp.Audit(ctx, api.AuditOptions{Filter: "race"})
				recordErr(aErr)
				assert.NotNil(t, rep)

				pks, pkErr := gp.Passkeys(ctx)
				recordErr(pkErr)
				assert.NotEmpty(t, pks)
			}
		})
	}

	// Concurrent writer modifying recipients while readers run.
	wg.Go(func() {
		for range 3 {
			recordErr(gp.AddRecipient(ctx, "", "0xFEEDBEEF"))
			recordErr(gp.RemoveRecipient(ctx, "", "0xFEEDBEEF"))
		}
	})

	wg.Wait()

	require.Empty(t, errs)
	// Verify all 20 concurrent HOTP calls received unique monotonic counters.
	assert.Len(t, hotpCounter, 20)
}
