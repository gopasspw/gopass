package age

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gopasspw/gopass/internal/cache"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pinentry/cli"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/twpayne/go-pinentry/v4"
	"github.com/zalando/go-keyring"
)

type cacher interface {
	Get(string) (string, bool)
	Set(context.Context, string, string)
	Remove(string)
	Purge()
}

type osKeyring struct{}

var osKeyringMu sync.Mutex

func (osKeyring) Get(key string) (string, bool) {
	osKeyringMu.Lock()
	defer osKeyringMu.Unlock()

	sec, err := keyring.Get("gopass", key)
	if err != nil {
		debug.Log("failed to get %s from OS keyring: %v", key, err)

		return "", false
	}

	return sec, true
}

func (osKeyring) Set(ctx context.Context, name, value string) {
	osKeyringMu.Lock()
	defer osKeyringMu.Unlock()

	if err := keyring.Set("gopass", name, value); err != nil {
		debug.Log("failed to set %s: %v", name, err)
		out.Warningf(ctx, "Failed to cache passphrase in OS keyring: %s", err)
	}
}

func (osKeyring) Remove(name string) {
	osKeyringMu.Lock()
	defer osKeyringMu.Unlock()

	if err := keyring.Delete("gopass", name); err != nil {
		debug.Log("failed to remove %s from keyring: %s", name, err)
	}
}

// Purge removes every passphrase gopass stored in the OS keyring, including
// those an earlier process stored.
func (osKeyring) Purge() {
	osKeyringMu.Lock()
	defer osKeyringMu.Unlock()

	if err := keyring.DeleteAll("gopass"); err != nil {
		debug.Log("failed to remove the cached passphrases from the OS keyring: %s", err)
	}
}

type askPass struct {
	testing     bool
	useKeychain bool
	cache       cacher

	mu            sync.Mutex
	pinentryKeys  map[string]struct{}
	clearPinentry func(key string)
}

var keyringWarningOnce sync.Once

func newAskPass(ctx context.Context) *askPass {
	useKeychain := config.UserBool(ctx, "age.usekeychain")
	a := &askPass{
		useKeychain:   useKeychain,
		cache:         cache.NewInMemTTL[string, string](time.Hour, 24*time.Hour),
		pinentryKeys:  make(map[string]struct{}),
		clearPinentry: clearPinentryCache,
	}

	if useKeychain {
		if err := keyring.Set("gopass", "sentinel", "empty"); err == nil {
			// Remove probe entry immediately so no permanent dummy entry lingers.
			_ = keyring.Delete("gopass", "sentinel")
			debug.V(1).Log("using OS keychain to cache age credentials")
			a.cache = osKeyring{}
		} else {
			keyringWarningOnce.Do(func() {
				out.Warningf(ctx, "OS keyring is not available. Passphrase caching will not persist. Disable age.usekeychain or install a keyring provider (e.g. gnome-keyring): %s", err)
			})
		}
	}

	return a
}

// pinentryKeyInfo derives a distinct, collision-free SETKEYINFO identifier for
// each key path (e.g., age keyring vs individual SSH keys).
func pinentryKeyInfo(key string) string {
	sum := sha256.Sum256([]byte(key))

	return "gopass/age-" + hex.EncodeToString(sum[:16])
}

func pinentryPassphraseOptions(key, reason string, repeat, useKeychain bool) []pinentry.ClientOption {
	opts := []pinentry.ClientOption{
		pinentry.WithBinaryNameFromGnuPGAgentConf(),
		pinentry.WithDesc(strings.TrimSuffix(reason, ":") + "."),
		pinentry.WithPrompt("Passphrase:"),
		pinentry.WithTitle("gopass"),
	}
	opts = append(opts, pinentryTTYOptions()...)
	if repeat {
		opts = append(opts, pinentry.WithRepeat("Confirm"))
	} else if useKeychain {
		opts = append(
			opts,
			pinentry.WithOption(pinentry.OptionAllowExternalPasswordCache),
			pinentry.WithKeyInfo(pinentryKeyInfo(key)),
		)
	}

	return opts
}

func clearPinentryCache(key string) {
	opts := append([]pinentry.ClientOption{
		pinentry.WithBinaryNameFromGnuPGAgentConf(),
	}, pinentryTTYOptions()...)
	p, err := pinentry.NewClient(opts...)
	if err != nil {
		debug.Log("pinentry unavailable while clearing cached passphrase: %s", err)

		return
	}
	defer func() {
		_ = p.Close()
	}()
	if err := p.ClearPassphrase(pinentryKeyInfo(key)); err != nil {
		debug.Log("failed to clear pinentry cached passphrase: %s", err)
	}
}

func (a *askPass) Ping(_ context.Context) error {
	return nil
}

func (a *askPass) Passphrase(ctx context.Context, key string, reason string, repeat bool) (string, error) {
	if value, found := a.cache.Get(key); found || a.testing {
		debug.V(1).Log("Read value for %s from cache", key)

		return value, nil
	}
	debug.V(1).Log("Value for %s not found in cache", key)

	pw, err := a.getPassphrase(key, reason, repeat)
	if err != nil {
		return "", fmt.Errorf("pinentry error: %w", err)
	}

	if a.useKeychain && !repeat {
		a.mu.Lock()
		if a.pinentryKeys == nil {
			a.pinentryKeys = make(map[string]struct{})
		}
		a.pinentryKeys[key] = struct{}{}
		a.mu.Unlock()
	}

	debug.V(1).Log("Updated value for %s in cache", key)
	a.cache.Set(ctx, key, pw)

	return pw, nil
}

func (a *askPass) getPassphrase(key, reason string, repeat bool) (string, error) {
	if os.Getenv("GOPASS_AGE_STDIN_PASSPHRASE") != "" {
		debug.Log("GOPASS_AGE_STDIN_PASSPHRASE is set, using CLI fallback")
		pf := cli.New()
		if repeat {
			_ = pf.Set("REPEAT")
		}

		ctx := ctxutil.WithTerminal(context.Background(), false)
		pw, err := termio.AskForPassword(ctx, reason, repeat)
		if err != nil {
			return "", fmt.Errorf("failed to ask for passphrase: %w", err)
		}

		return pw, nil
	}

	opts := pinentryPassphraseOptions(key, reason, repeat, a.useKeychain)

	p, err := pinentry.NewClient(opts...)
	if err != nil {
		debug.Log("Pinentry not found: %q", err)
		// use CLI fallback
		pf := cli.New()
		if repeat {
			_ = pf.Set("REPEAT")
		}

		return pf.GetPIN()
	}
	defer func() {
		_ = p.Close()
	}()

	result, err := p.GetPIN()
	if err != nil {
		return "", fmt.Errorf("pinentry error: %w", err)
	}

	return result.PIN, nil
}

// pluginSecret asks for a secret an age plugin requests, such as a hardware token PIN. Like getPassphrase it uses
// pinentry, so it works without a terminal, and falls back to the terminal; unlike it, the answer is never cached
// and pinentry gets no external cache option, so a token PIN never lands in a desktop keyring.
func pluginSecret(ctx context.Context, name, message string) (string, error) {
	safeName := out.Untrusted(name).String()
	safeMsg := out.Untrusted(message).String()

	if os.Getenv("GOPASS_AGE_STDIN_PASSPHRASE") != "" {
		debug.Log("GOPASS_AGE_STDIN_PASSPHRASE is set, using CLI fallback for age-plugin-%s", safeName)

		// Read from stdin even when it is a pipe, as getPassphrase does for this variable.
		return pluginSecretCLI(ctxutil.WithTerminal(ctx, false), safeName, safeMsg)
	}

	opts := append([]pinentry.ClientOption{
		pinentry.WithBinaryNameFromGnuPGAgentConf(),
		pinentry.WithDesc(fmt.Sprintf("age-plugin-%s: %s", safeName, safeMsg)),
		pinentry.WithPrompt("PIN:"),
		pinentry.WithTitle("gopass"),
	}, pinentryTTYOptions()...)

	p, err := pinentry.NewClient(opts...)
	if err != nil {
		debug.Log("Pinentry not found: %q", err)

		return pluginSecretCLI(ctx, safeName, safeMsg)
	}
	defer func() {
		_ = p.Close()
	}()

	result, err := p.GetPIN()
	if err != nil {
		return "", fmt.Errorf("pinentry error: %w", err)
	}

	return result.PIN, nil
}

// pluginSecretCLI is the terminal fallback of pluginSecret. The CLI pinentry only says "Enter your PIN", so the
// plugin's own text is printed first.
func pluginSecretCLI(ctx context.Context, name, message string) (string, error) {
	out.Printf(out.ToStderr(ctx), "age-plugin-%s: %s", out.Untrusted(name), out.Untrusted(message))

	return cli.New().GetPINContext(ctx)
}

func (a *askPass) Remove(key string) {
	a.cache.Remove(key)
	if a.useKeychain && !a.testing && a.clearPinentry != nil {
		a.clearPinentry(key)
	}
	a.mu.Lock()
	delete(a.pinentryKeys, key)
	a.mu.Unlock()
}

func (a *askPass) Lock() {
	a.cache.Purge()
	if a.useKeychain && !a.testing && a.clearPinentry != nil {
		a.mu.Lock()
		keys := make([]string, 0, len(a.pinentryKeys))
		for k := range a.pinentryKeys {
			keys = append(keys, k)
		}
		clear(a.pinentryKeys)
		a.mu.Unlock()

		for _, k := range keys {
			a.clearPinentry(k)
		}
	}
}

// pinentryTTYOptions returns pinentry client options for configuring the TTY
// (ttyname, ttytype, and lc-ctype) on Unix systems. On Windows it returns nil.
//
// Unlike pinentry.WithGPGTTY() (which only checks the GPG_TTY environment
// variable and sends nothing when it is unset, causing pinentry-curses and
// pinentry-tty to fail with ERR 83918950 Inappropriate ioctl for device on the
// Assuan stdin pipe), this falls back to /dev/tty whenever the process has a
// controlling terminal.
func pinentryTTYOptions() []pinentry.ClientOption {
	if runtime.GOOS == "windows" {
		return nil
	}

	return pinentryTTYOptionsFor(os.Getenv, isCharDevice, hasControllingTTY)
}

func pinentryTTYOptionsFor(getenv func(string) string, isTTY func(string) bool, hasDevTTY func() bool) []pinentry.ClientOption {
	var opts []pinentry.ClientOption

	ttyName := strings.TrimSpace(getenv("GPG_TTY"))
	if ttyName == "" || !isTTY(ttyName) {
		if hasDevTTY() {
			ttyName = "/dev/tty"
		} else {
			ttyName = ""
		}
	}
	if ttyName != "" {
		opts = append(opts, pinentry.WithOption(pinentry.OptionTTYName+"="+ttyName))
	}

	if term := strings.TrimSpace(getenv("TERM")); term != "" {
		opts = append(opts, pinentry.WithOption(pinentry.OptionTTYType+"="+term))
	}

	for _, envKey := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := strings.TrimSpace(getenv(envKey)); v != "" {
			opts = append(opts, pinentry.WithOption(pinentry.OptionLCCType+"="+v))

			break
		}
	}

	return opts
}

func isCharDevice(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}

	return fi.Mode()&os.ModeCharDevice != 0
}

func hasControllingTTY() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()

	return true
}
