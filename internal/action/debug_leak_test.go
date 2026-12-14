package action

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingWriterSecret struct {
	gopass.Secret
}

func (f *failingWriterSecret) Write([]byte) (int, error) {
	return 0, errors.New("simulated write failure")
}

type genPassphraseCrypto struct {
	*plain.Mocker
	generatedPassphrase string
}

func (c *genPassphraseCrypto) GenerateIdentity(_ context.Context, _, _, passphrase string) (string, error) {
	c.generatedPassphrase = passphrase

	return "0xDEADBEEF", nil
}

func setupDebugLeakLog(t *testing.T) string {
	t.Helper()

	logFile := filepath.Join(t.TempDir(), "debug-leak.log")
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	t.Setenv("GOPASS_DEBUG_VERBOSE", "3")
	require.True(t, debug.Reinit())
	t.Cleanup(func() {
		debug.Reinit()
	})

	return logFile
}

func TestActionDebugLogSentinelLeakPrevention(t *testing.T) {
	u := gptest.NewUnitTester(t)

	for _, k := range []string{"DEBFULLNAME", "DEBEMAIL", "USER", "EMAIL"} {
		t.Setenv(k, "")
	}
	t.Setenv("GIT_AUTHOR_NAME", "tester")
	t.Setenv("GIT_AUTHOR_EMAIL", "tester@example.org")

	logFile := setupDebugLeakLog(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.GitFS)

	cfg := config.NewInMemory()
	require.NoError(t, cfg.SetPath(u.StoreDir("")))

	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf, errBuf bytes.Buffer
	ctx = out.WithWriter(ctx, &outBuf, &errBuf)
	origOut, origErr, origStdout := out.Stdout, out.Stderr, stdout
	out.Stdout = &outBuf
	out.Stderr = &errBuf
	stdout = &outBuf
	t.Cleanup(func() {
		out.Stdout = origOut
		out.Stderr = origErr
		stdout = origStdout
	})

	_, err = act.IsInitialized(ctx, gptest.CliCtx(ctx, t))
	require.NoError(t, err)
	require.NoError(t, act.rcsInit(ctx, "", "tester", "tester@example.org"))

	// 1. insertYAML must not log raw secret values (including otpauth URIs).
	const insertYAMLSentinel = "SENTINEL_INSERT_YAML_VALUE"
	require.NoError(t, act.insertYAML(ctx, "leak/yaml", "api_key", []byte(insertYAMLSentinel), map[string]string{
		"extra": "SENTINEL_INSERT_META_VALUE",
	}))

	// 2. insertStdinAppend must not dump raw content into debug log.
	const stdinAppendSentinel = "SENTINEL_STDIN_APPEND_SECRET"
	appendSec := secrets.NewAKV()
	appendSec.SetPassword("initial")
	require.NoError(t, act.Store.Set(ctx, "leak/append", appendSec))
	_, appendErr := act.secrets.insertStdinAppend(ctx, "leak/append", []byte(stdinAppendSentinel))
	require.NoError(t, appendErr)

	// 3. setMetadata (used by generate & insert) must not log raw KVP values.
	const genMetaSentinel = "SENTINEL_GENERATE_META_VALUE"
	metaSec := secrets.NewAKV()
	setMetadata(metaSec, map[string]string{"token": genMetaSentinel})

	// 4. History --password must print password to stdout but not leak it to debug log.
	const historySentinel = "SENTINEL_HISTORY_PASSWORD"
	histSec := secrets.NewAKV()
	histSec.SetPassword(historySentinel)
	require.NoError(t, act.Store.Set(ctx, "leak/history", histSec))
	outBuf.Reset()
	require.NoError(t, act.History(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"password": "true"}, "leak/history")))
	assert.Contains(t, outBuf.String(), historySentinel)

	// 5. otp --chained must print chained password+token to stdout but not leak to debug log.
	const otpPwSentinel = "SENTINEL_OTP_CHAINED_PW"
	otpSec := secrets.NewAKV()
	otpSec.SetPassword(otpPwSentinel)
	_, err = otpSec.Write([]byte("otpauth://totp/Example:alice@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Example\n"))
	require.NoError(t, err)
	require.NoError(t, act.Store.Set(ctx, "leak/otp", otpSec))
	outBuf.Reset()
	require.NoError(t, act.otp(ctx, "leak/otp", "", false, true, false, true, false))
	chainedOutput := strings.TrimSpace(outBuf.String())
	assert.True(t, strings.HasPrefix(chainedOutput, otpPwSentinel), "expected chained output to start with password, got %q", chainedOutput)

	// 6. Process must print rendered template to stdout but not leak secrets to debug log.
	const processSentinel = "SENTINEL_PROCESS_SECRET_VALUE"
	procSec := secrets.NewAKV()
	procSec.SetPassword(processSentinel)
	require.NoError(t, act.Store.Set(ctx, "leak/proc", procSec))
	tplFile := filepath.Join(t.TempDir(), "tpl.txt")
	require.NoError(t, os.WriteFile(tplFile, []byte(`secret={{ getpw "leak/proc" }}`), 0o600))
	outBuf.Reset()
	require.NoError(t, act.Process(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"allow-all": "true"}, tplFile)))
	assert.Contains(t, outBuf.String(), processSentinel)

	// 7. fsmove must not dump raw binary contents into debug log.
	const fsmoveSentinel = "SENTINEL_FSMOVE_RAW_PAYLOAD"
	srcFile := filepath.Join(t.TempDir(), "payload.bin")
	require.NoError(t, os.WriteFile(srcFile, []byte(fsmoveSentinel), 0o600))
	require.NoError(t, act.binaryCopy(ctx, gptest.CliCtx(ctx, t), srcFile, "leak/bin", true))
	dstFile := filepath.Join(t.TempDir(), "out.bin")
	require.NoError(t, act.binaryCopy(ctx, gptest.CliCtx(ctx, t), "leak/bin", dstFile, true))

	// 8. setup initGenerateIdentity must print generated passphrase to stdout but not leak to debug log.
	genCrypto := &genPassphraseCrypto{Mocker: plain.New()}
	outBuf.Reset()
	setupCtx := ctxutil.WithInteractive(ctx, false)
	setupCtx = ctxutil.WithAlwaysYes(setupCtx, false)
	require.NoError(t, act.initGenerateIdentity(setupCtx, genCrypto, "Alice", "alice@example.org"))
	require.NotEmpty(t, genCrypto.generatedPassphrase)
	assert.Contains(t, outBuf.String(), genCrypto.generatedPassphrase)

	// Verify ZERO occurrences of any secret sentinel in the debug log.
	logBytes, err := os.ReadFile(logFile)
	require.NoError(t, err)
	logStr := string(logBytes)

	for _, sentinel := range []string{
		insertYAMLSentinel,
		"SENTINEL_INSERT_META_VALUE",
		stdinAppendSentinel,
		genMetaSentinel,
		historySentinel,
		otpPwSentinel,
		chainedOutput,
		processSentinel,
		fsmoveSentinel,
		genCrypto.generatedPassphrase,
	} {
		assert.NotContains(t, logStr, sentinel, "debug log leaked sentinel %q", sentinel)
	}
}
