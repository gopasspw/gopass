package age

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"filippo.io/age/plugin"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/identityfile"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
)

var idRecpCacheKey = "identity"

// wrappedIdentity is a struct that allows us to wrap an `age.Identity` (typically
// a `plugin.Identity` in order to keep track of its corresponding `age.Recipient`
// and its bech32 encoding, since the `age`  plugin system doesn't provide a way
// to easily derive a plugin `Recipient` from a given `Identity`.
// It is very important to instantiate the recipient when instantiating a
// wrappedIdentity.
type wrappedIdentity struct {
	id       age.Identity
	rec      age.Recipient
	encoding string
}

func (w *wrappedIdentity) Recipient() age.Recipient { return w.rec }
func (w *wrappedIdentity) String() string           { return w.encoding }

// SafeStr is implemented in order to avoid logging potentially sensitive data,
// since an `age.Identity` typically contains secret key material.
func (w *wrappedIdentity) SafeStr() string {
	if len(w.encoding) < 12 {
		return "(elided)"
	} else {
		// we return the first 12 char which are typically "AGE-PLUGIN-x" where
		// x is the first letter of the plugin name
		return w.encoding[:12]
	}
}

// Unwrap simply delegates the unwrapping process to its wrapped identity.
func (w *wrappedIdentity) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	return w.id.Unwrap(stanzas)
}

// wrappedRecipient is meant to wrap an `age.Recipient`, typically a plugin one,
// in order to keep track of its corresponding bech32 encoding since plugins don't
// support deriving a recipient and its encoding from a given identity.
type wrappedRecipient struct {
	rec      age.Recipient
	encoding string
}

func (w *wrappedRecipient) String() string { return w.encoding }

// SafeStr avoids leaking secret material when a plugin identity string
// (AGE-...) is stored as a wrapped recipient.
func (w *wrappedRecipient) SafeStr() string {
	if strings.HasPrefix(w.encoding, "AGE-") {
		if len(w.encoding) < 12 {
			return "(elided)"
		}

		return w.encoding[:12] + "..."
	}

	return w.encoding
}

// Wrap simply delegates the wrapping process to its wrapped recipient.
func (w *wrappedRecipient) Wrap(fileKey []byte) ([]*age.Stanza, error) {
	return w.rec.Wrap(fileKey)
}

// WrapWithLabels preserves age.RecipientWithLabels compatibility labels from
// the wrapped recipient (for example post-quantum or authenticated plugin labels).
func (w *wrappedRecipient) WrapWithLabels(fileKey []byte) ([]*age.Stanza, []string, error) {
	if rl, ok := w.rec.(age.RecipientWithLabels); ok {
		return rl.WrapWithLabels(fileKey)
	}
	stanzas, err := w.rec.Wrap(fileKey)

	return stanzas, nil, err
}

// safeRecipientList wraps a recipient slice for debug logging so elements
// implementing SafeStr (such as wrappedRecipient holding AGE-PLUGIN-...) are
// never logged verbatim when GOPASS_DEBUG_LOG_SECRETS is not enabled.
type safeRecipientList []age.Recipient

func (s safeRecipientList) SafeStr() string {
	parts := make([]string, 0, len(s))
	for _, r := range s {
		switch x := r.(type) {
		case interface{ SafeStr() string }:
			parts = append(parts, x.SafeStr())
		case fmt.Stringer:
			v := x.String()
			if strings.HasPrefix(v, "AGE-") {
				if len(v) < 12 {
					parts = append(parts, "(elided)")
				} else {
					parts = append(parts, v[:12]+"...")
				}
			} else {
				parts = append(parts, v)
			}
		default:
			parts = append(parts, fmt.Sprintf("%T", r))
		}
	}

	return "[" + strings.Join(parts, " ") + "]"
}

// Identities returns all identities, used for decryption.
func (a *Age) Identities(ctx context.Context) ([]age.Identity, error) {
	if p := a.identityProvider(ctx); p != nil {
		return p.Identities(ctx)
	}

	if ids, ok := a.inProcessSessionIdentities(ctx); ok {
		debug.V(1).Log("using %d unlocked in-process age identities", len(ids))

		return ids, nil
	}

	pwcb := a.effectivePwCallback(ctx, fmt.Sprintf("to read the age keyring from %s", a.identity))
	ppcb := a.effectivePwPurgeCallback()

	debug.V(1).Log("reading native identities from %s", a.identity)
	buf, err := a.decryptFile(ctx, a.identity, pwcb, ppcb)
	if err != nil {
		debug.Log("failed to decrypt existing identities from %s: %s", a.identity, err)
		if !missingIdentityFile(a.identity, err) {
			return nil, fmt.Errorf("failed to decrypt %s: %w", a.identity, err)
		}

		return nil, nil
	}

	defer clear(buf)
	ids, err := identityfile.Parse(bytes.NewReader(buf), parseIdentity)
	if err != nil {
		return nil, err
	}

	debug.V(1).Log("read %d native identities from %s", len(ids), a.identity)

	return ids, nil
}

// readIdentityFile reads a single age identity from the file at path, or from
// stdin if path is "-". It accepts the format written by age-keygen: blank
// lines and lines starting with # are ignored, and exactly one identity line
// must remain.
func readIdentityFile(path string, stdin io.Reader) (string, error) {
	var (
		buf []byte
		err error
	)
	if path == "-" {
		buf, err = io.ReadAll(stdin)
	} else {
		buf, err = os.ReadFile(path)
	}
	if err != nil {
		return "", err
	}

	var ids []string
	for line := range strings.Lines(string(buf)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ids = append(ids, line)
	}

	switch len(ids) {
	case 0:
		return "", errors.New("no age identity found")
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("found %d identities, expected exactly one", len(ids))
	}
}

// parseIdentity is mostly like `age` parseIdentity, except that it implements
// our custom format we use with wrapped identities to store the encoding of
// both the plugin identity and its corresponding recipient.
// Custom format: `<age identity>"|"<age recipient>`
// This custom format allows us to keep track of a given identity's recipient
// and prevents us from storing secret identity data in our recipient cache.
func parseIdentity(s string) (age.Identity, error) {
	switch {
	case strings.HasPrefix(s, "AGE-PLUGIN-"):
		// sp will have a length at least 1 and will contain either the full string
		// or the first part before | and the second part will be in sp[1].
		sp := strings.Split(s, "|")
		id, err := plugin.NewIdentity(sp[0], pluginTerminalUI)
		if err != nil {
			return nil, fmt.Errorf("unable to parse plugin identity: %w", err)
		}
		var rec age.Recipient
		if len(sp) == 2 {
			rec = &wrappedRecipient{
				rec:      id.Recipient(),
				encoding: sp[1],
			}
		} else {
			rec = id.Recipient()
		}

		return &wrappedIdentity{
			id:       id,
			encoding: s,
			rec:      rec,
		}, nil
	case strings.HasPrefix(s, "AGE-SECRET-KEY-PQ-1"):
		sp := strings.Split(s, "|")

		return age.ParseHybridIdentity(sp[0])
	case strings.HasPrefix(s, "AGE-SECRET-KEY-1"):
		sp := strings.Split(s, "|")

		return age.ParseX25519Identity(sp[0])
	default:
		return nil, fmt.Errorf("unknown identity type")
	}
}

// IdentityRecipients returns a slice of recipients derived from our identities.
// Since the identity file is encrypted we try to use a cached copy of the recipients
// derived from the identities.
func (a *Age) IdentityRecipients(ctx context.Context) ([]age.Recipient, error) {
	if p := a.identityProvider(ctx); p != nil {
		recps, err := p.Recipients(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to get recipients from provider: %w", err)
		}
		if len(recps) == 0 {
			return nil, nil
		}

		return a.parseRecipients(ctx, recps)
	}

	if ids := a.cachedIDRecipients(); len(ids) > 0 {
		debug.Log("successfully retrieved identities from cache")

		return ids, nil
	}

	ids, err := a.Identities(ctx)
	if err != nil {
		if missingIdentityFile(a.identity, err) {
			return nil, nil
		}

		return nil, err
	}

	return a.cacheIDRecipients(ids), nil
}

// identityToString returns the portable string encoding of a natively
// serializable age identity. It returns ok=false for types that cannot be
// round-tripped through a string — notably SSH identities from
// filippo.io/age/agessh, whose private-key types implement no String() method
// and therefore format as an unparseable Go struct (e.g. "&{[185 .. 233]}").
func identityToString(id age.Identity) (string, bool) {
	switch id := id.(type) {
	case *age.X25519Identity:
		return id.String(), true
	case *age.HybridIdentity:
		return id.String(), true
	case *wrappedIdentity:
		return id.String(), true
	case *plugin.Identity:
		// Raw plugin identities are normally wrapped in wrappedIdentity at parse
		// time, but handle them explicitly so this switch stays aligned with
		// IdentityToRecipient and an unwrapped one is never silently dropped.
		return id.String(), true
	default:
		return "", false
	}
}

func IdentityToRecipient(id age.Identity) age.Recipient {
	switch id := id.(type) {
	case *age.X25519Identity:
		debug.Log("parsed age identity as X25519Identity")

		return id.Recipient()
	case *age.HybridIdentity:
		debug.Log("parsed age identity as HybridIdentity")

		return id.Recipient()
	case *wrappedIdentity:
		debug.Log("parsed age identity as wrappedIdentity")

		return id.Recipient()
	case *plugin.Identity:
		debug.Log("parsed age identity as plugin.Identity")

		return id.Recipient()
	case *agessh.RSAIdentity:
		debug.Log("parsed age identity as RSAIdentity")

		return id.Recipient()
	case *agessh.Ed25519Identity:
		debug.Log("parsed age identity as Ed25519Identity")

		return id.Recipient()
	case *agessh.EncryptedSSHIdentity:
		debug.Log("parsed age identity as encrypted SSHIdentity")

		return id.Recipient()
	case *agentSSHIdentity:
		debug.Log("parsed age identity as agent-capable encrypted SSHIdentity")

		return id.Recipient()
	case interface{ Recipient() age.Recipient }:
		debug.Log("parsed age identity as custom Recipient provider %T", id)

		return id.Recipient()
	default:
		debug.Log("unexpected age identity type: %T", id)

		return nil
	}
}

// GenerateIdentity creates a new MLKEM768-X25519 post-quantum hybrid identity.
func (a *Age) GenerateIdentity(ctx context.Context, _ string, _ string, pw string) (string, error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", err
	}

	return a.saveGeneratedIdentity(ctx, id, id.Recipient().String(), pw)
}

// GenerateHybridIdentity creates a new MLKEM768-X25519 post-quantum hybrid identity.
func (a *Age) GenerateHybridIdentity(ctx context.Context, pw string) (string, error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", err
	}

	return a.saveGeneratedIdentity(ctx, id, id.Recipient().String(), pw)
}

func (a *Age) saveGeneratedIdentity(ctx context.Context, id age.Identity, recipient, pw string) (string, error) {
	if pw != "" {
		debug.Log("age GenerateIdentity using provided pw")
		// Temporarily override the password callback for the duration of this
		// call so that addIdentity → saveIdentities → encryptFile use the
		// supplied passphrase instead of prompting via askPass.
		old := a.pwCallback
		a.pwCallback = func(_ string, _ bool) ([]byte, error) { return []byte(pw), nil }
		defer func() { a.pwCallback = old }()
	}

	if err := a.addIdentity(ctx, id); err != nil {
		return "", err
	}

	return recipient, nil
}

// ListIdentities lists all identities.
func (a *Age) ListIdentities(ctx context.Context) ([]string, error) {
	if p := a.identityProvider(ctx); p != nil {
		recps, err := p.Recipients(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to get recipients from provider: %w", err)
		}
		out := slices.Clone(recps)
		sort.Strings(out)

		return out, nil
	}

	debug.Log("checking existing identities")
	ids, err := a.getAllIdentities(ctx)
	if err != nil {
		return nil, err
	}

	idStr := make([]string, 0, len(ids))
	for k, id := range ids {
		if _, ok := id.(*wrappedIdentity); ok {
			k = recipientOf(id)
		}
		idStr = append(idStr, k)
	}

	sort.Strings(idStr)

	return idStr, nil
}

// FindIdentities returns all usable identities (native only).
func (a *Age) FindIdentities(ctx context.Context, keys ...string) ([]string, error) {
	ids, err := a.IdentityRecipients(ctx)
	if err != nil {
		return nil, err
	}
	matches := make([]string, 0, len(ids))
OUTER:
	for _, k := range keys {
		for _, r := range recipientsToString(ids) {
			if r == k {
				matches = append(matches, k)
				debug.Log("found matching recipient %s", k)

				continue OUTER
			}
		}
		debug.Log("%s not found in %s", k, safeRecipientList(ids))
	}

	sort.Strings(matches)

	return matches, nil
}

func (a *Age) cachedIDRecipients() []age.Recipient {
	if a.recpCache.ModTime(idRecpCacheKey).Before(modTime(a.identity)) {
		debug.Log("identity cache expired")
		if err := a.recpCache.Remove(idRecpCacheKey); err != nil {
			debug.Log("error invalidating age id recipient cache: %s", err)
		}

		return nil
	}

	recps, err := a.recpCache.Get(idRecpCacheKey)
	if err != nil {
		debug.Log("failed to get recipients from cache: %s", err)

		return nil
	}

	if slices.ContainsFunc(recps, isIdentityEncoding) {
		debug.Log("dropping an identity recipient cache that holds an identity")
		if err := a.recpCache.Remove(idRecpCacheKey); err != nil {
			debug.Log("error invalidating age id recipient cache: %s", err)
		}

		return nil
	}

	rs, err := a.parseRecipients(context.Background(), recps)
	if err != nil {
		debug.Log("cachedIDRecipients failed to parse cached age recipients: %s", err)

		return nil
	}

	return rs
}

func (a *Age) cacheIDRecipients(ids []age.Identity) []age.Recipient {
	var r []age.Recipient
	for _, id := range ids {
		if rec := IdentityToRecipient(id); rec != nil {
			r = append(r, rec)
		}
	}
	debug.Log("got %d recipients from %d age identities", len(r), len(ids))

	encoded := recipientsToString(r)
	// A plugin identity can stand in for its own recipient. Such a string
	// belongs in the encrypted keyring only, so the set is not cached.
	if slices.ContainsFunc(encoded, isIdentityEncoding) {
		debug.Log("not caching identity recipients: an identity is used as a recipient")

		return r
	}

	if err := a.recpCache.Set(idRecpCacheKey, encoded); err != nil {
		debug.Log("failed to cache identity recipients: %s", err)
	}

	return r
}

func isIdentityEncoding(s string) bool {
	return strings.HasPrefix(s, "AGE-")
}

func (a *Age) addIdentity(ctx context.Context, id age.Identity) error {
	if a.identityProvider(ctx) != nil {
		return fmt.Errorf("cannot modify local age identity file while an identity provider is active: %w", backend.ErrNotSupported)
	}

	// we invalidate our recipient id cache when we add a new identity
	if err := a.recpCache.Remove(idRecpCacheKey); err != nil {
		debug.Log("error invalidating age id recipient cache: %s", err)
	}

	// Read existing identity file as raw text without parsing it.
	// This avoids re-invoking external age plugins (e.g. age-plugin-yubikey) for
	// identities already in the file, which would fail if the hardware token is
	// unavailable or the plugin binary is missing.
	existing, err := a.loadIdentityFile(ctx)
	newFile := false
	if err != nil {
		if !missingIdentityFile(a.identity, err) {
			return fmt.Errorf("failed to read identity file: %w", err)
		}
		newFile = true
	}

	// Append the new identity as a raw line, preserving all existing content.
	newLine := fmt.Sprintf("%s", id)
	var lines []string
	if existing == "" {
		lines = []string{newLine}
	} else {
		lines = append(strings.Split(strings.TrimRight(existing, "\n"), "\n"), newLine)
	}

	return a.saveIdentities(ctx, lines, newFile)
}

// loadIdentityFile decrypts and returns the raw text content of the identity file
// without parsing individual identity lines. This avoids invoking external age
// plugins (e.g. age-plugin-yubikey) merely to read existing file contents.
func (a *Age) loadIdentityFile(ctx context.Context) (string, error) {
	pwcb := a.effectivePwCallback(ctx, fmt.Sprintf("to read the age keyring from %s", a.identity))
	ppcb := a.effectivePwPurgeCallback()

	buf, err := a.decryptFile(ctx, a.identity, pwcb, ppcb)
	if err != nil {
		return "", err
	}

	defer clear(buf)

	return string(buf), nil
}

func (a *Age) saveIdentities(ctx context.Context, ids []string, newFile bool) error {
	pwcb := a.effectivePwCallback(ctx, fmt.Sprintf("to save the age keyring to %s", a.identity))

	// ensure directory exists.
	if err := os.MkdirAll(filepath.Dir(a.identity), 0o700); err != nil {
		debug.Log("failed to create directory for the keyring at %s: %s", a.identity, err)

		return fmt.Errorf("failed to create directory for %s: %w", a.identity, err)
	}

	plaintext := []byte(strings.Join(ids, "\n"))
	defer clear(plaintext)
	if err := a.encryptFile(ctx, a.identity, plaintext, newFile, pwcb); err != nil {
		return fmt.Errorf("failed to write encrypted identity to %s: %w", a.identity, err)
	}

	// Clear any cached in-process session and lock a running agent so subsequent
	// decrypt/encrypt calls reload the updated identity set.
	a.clearInProcessSession()
	_ = lockKeyringAgent()

	debug.Log("saved %d identities to %s", len(ids), a.identity)

	return nil
}

func (a *Age) getAllIdentities(ctx context.Context) (map[string]age.Identity, error) {
	if p := a.identityProvider(ctx); p != nil {
		ids, err := p.Identities(ctx)
		if err != nil {
			return nil, err
		}

		return idMap(ids), nil
	}

	debug.V(1).Log("checking native identities")
	native, err := a.getNativeIdentities(ctx)
	if err != nil {
		return nil, err
	}
	debug.V(1).Log("got %d native identities", len(native))

	if IsOnlyNative(ctx) {
		debug.V(1).Log("returning only native identities")

		return native, nil
	}

	debug.V(1).Log("checking ssh identities")
	ssh, err := a.getSSHIdentities(ctx)
	if err != nil {
		if errors.Is(err, ErrNoSSHDir) {
			return native, nil
		}

		return nil, err
	}

	debug.V(1).Log("got %d ssh identities", len(ssh))

	// merge both.
	maps.Copy(native, ssh)
	debug.V(1).Log("got %d merged identities", len(native))

	ps, err := a.getPassageIdentities(ctx)
	if err != nil {
		debug.V(1).Log("unable to load passage identities: %s", err)
	}

	// merge
	maps.Copy(native, ps)

	return native, nil
}

func (a *Age) getPassageIdentities(_ context.Context) (map[string]age.Identity, error) {
	fn := PassageIDFile()
	fh, err := os.Open(fn)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w", fn, err)
	}
	defer func() { _ = fh.Close() }()

	ids, err := age.ParseIdentities(fh)
	if err != nil {
		return nil, err
	}

	// TODO(gh/2059) support encrypted passage identities

	return idMap(ids), nil
}

// PassageIDFile returns the location of the passage identities file.
func PassageIDFile() string {
	return filepath.Join(appdir.UserHome(), ".passage", "identities")
}

func (a *Age) getNativeIdentities(ctx context.Context) (map[string]age.Identity, error) {
	ids, err := a.Identities(ctx)
	if err != nil {
		return nil, err
	}

	// Unlocking the agent ends up here, refreshing the recipient cache lets
	// processes without a terminal (e.g. the secret service) encrypt until it expires.
	a.cacheIDRecipients(ids)

	return idMap(ids), nil
}

func idMap(ids []age.Identity) map[string]age.Identity {
	m := make(map[string]age.Identity)
	for _, id := range ids {
		switch i := id.(type) {
		// Identity interface type doesn't implement Recipient, have to break it out like this
		case *age.X25519Identity:
			m[i.Recipient().String()] = id

			continue
		case *age.HybridIdentity:
			m[i.Recipient().String()] = id

			continue
		case *wrappedIdentity:
			m[i.String()] = id
		case interface{ Recipient() age.Recipient }:
			if s, ok := i.Recipient().(fmt.Stringer); ok {
				m[s.String()] = id
			} else {
				debug.Log("identity recipient does not implement fmt.Stringer: %T", id)
			}

		default:
			debug.Log("unknown Identity type: %T", id)
		}
	}

	return m
}

func recipientsToString(recps []age.Recipient) []string {
	r := make([]string, 0, len(recps))
	for _, recp := range recps {
		r = append(r, fmt.Sprintf("%s", recp))
	}

	return r
}

func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		debug.Log("failed to stat %s: %s", path, err)

		return time.Time{}
	}

	return fi.ModTime()
}
