package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"text/template"

	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg/colons"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

func (g *GPG) cloneArgs(extra ...string) []string {
	args := make([]string, 0, len(g.args)+len(extra))
	args = append(args, g.args...)
	args = append(args, extra...)

	return args
}

func cLocaleEnv() []string {
	orig := os.Environ()
	env := make([]string, 0, len(orig)+2)
	for _, e := range orig {
		if strings.HasPrefix(e, "LANGUAGE=") || strings.HasPrefix(e, "LC_ALL=") || strings.HasPrefix(e, "LC_MESSAGES=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "LANGUAGE=C", "LC_ALL=C")

	return env
}

// listKey lists all keys of the given type and matching the search strings.
func (g *GPG) listKeys(ctx context.Context, typ string, search ...string) (gpg.KeyList, error) {
	debug.Log("listing %s keys for %v", typ, search)
	ctx, cancel := withTimeout(ctx, timeoutFromContext(ctx))
	defer cancel()

	// Omit defaultArgs so --no-auto-check-trustdb does not suppress key validity refresh.
	args := make([]string, 0, len(g.userArgs)+5+len(search))
	args = append(args, g.userArgs...)
	args = append(args, "--with-colons", "--with-fingerprint", "--fixed-list-mode", "--list-"+typ+"-keys")
	if len(search) > 0 {
		args = append(args, "--")
		args = append(args, search...)
	}
	cacheKey := strings.Join(args, "\x00")
	if e, found := g.listCache.Get(cacheKey); found && gpg.UseCache(ctx) {
		cloned := slices.Clone(e)
		debug.Log("listed cached keys: %q", strings.Join(cloned.Recipients(), ","))

		return cloned, nil
	}

	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Env = cLocaleEnv()
	errBuf := bytes.Buffer{}
	cmd.Stderr = &errBuf

	debug.V(1).Log("%s %+v\n", cmd.Path, cmd.Args)
	cmdout, err := cmd.Output()
	if err != nil {
		if bytes.Contains(cmdout, []byte("secret key not available")) || bytes.Contains(errBuf.Bytes(), []byte("No secret key")) {
			debug.Log("secret key not available for %v", search)

			return gpg.KeyList{}, nil
		}
		errStr := fmt.Errorf("%w: %s|%s", err, cmdout, errBuf.String())
		debug.Log("cmd error listing %s keys: %q", typ, errStr)

		return gpg.KeyList{}, errStr
	}

	kl := colons.Parse(bytes.NewBuffer(cmdout))
	g.listCache.Add(cacheKey, slices.Clone(kl))

	debug.Log("listed non-cached keys: %q", strings.Join(kl.Recipients(), ","))

	return kl, nil
}

// Fingerprint returns the fingerprint. If id ends with "!" and matches a
// subkey, the subkey's fingerprint with the trailing "!" is returned so
// callers can distinguish forced subkeys from the primary key.
func (g *GPG) Fingerprint(ctx context.Context, id string) string {
	k, found := g.findKey(ctx, id)
	if !found {
		return ""
	}

	if strings.HasSuffix(id, "!") {
		if sk, ok := k.MatchSubKey(id); ok && sk.Fingerprint != "" {
			return sk.Fingerprint + "!"
		}
	}

	return k.Fingerprint
}

// FormatKey formats the details of a key id
// Examples:
// - NameFromKey: {{ .Name }}
// - EmailFromKey: {{ .Email }}.
func (g *GPG) FormatKey(ctx context.Context, id, tpl string) string {
	if tpl == "" {
		k, found := g.findKey(ctx, id)
		if !found {
			return ""
		}

		return k.OneLine()
	}

	tmpl, err := template.New(tpl).Parse(tpl)
	if err != nil {
		return ""
	}

	var gid gpg.Identity
	k, found := g.findKey(ctx, id)
	if found {
		gid = k.Identity()
	}

	buf := &bytes.Buffer{}
	if err := tmpl.Execute(buf, gid); err != nil {
		debug.Log("Failed to render template %q: %s", tpl, err)

		return ""
	}

	return buf.String()
}

func (g *GPG) cachedPubKeys(ctx context.Context) (gpg.KeyList, error) {
	g.keysMu.RLock()
	if g.pubKeys != nil {
		kl := slices.Clone(g.pubKeys)
		g.keysMu.RUnlock()

		return kl, nil
	}
	g.keysMu.RUnlock()

	kl, err := g.listKeys(ctx, "public")
	if err != nil {
		return nil, err
	}

	g.keysMu.Lock()
	g.pubKeys = slices.Clone(kl)
	g.keysMu.Unlock()

	return kl, nil
}

func (g *GPG) cachedPrivKeys(ctx context.Context) (gpg.KeyList, error) {
	g.keysMu.RLock()
	if g.privKeys != nil {
		kl := slices.Clone(g.privKeys)
		g.keysMu.RUnlock()

		return kl, nil
	}
	g.keysMu.RUnlock()

	kl, err := g.listKeys(ctx, "secret")
	if err != nil {
		return nil, err
	}

	g.keysMu.Lock()
	g.privKeys = slices.Clone(kl)
	g.keysMu.Unlock()

	return kl, nil
}

func (g *GPG) invalidateKeyCache() {
	g.keysMu.Lock()
	g.privKeys = nil
	g.pubKeys = nil
	if g.listCache != nil {
		g.listCache.Purge()
	}
	g.keysMu.Unlock()
}

// FormatKeys formats multiple key IDs using bulk keyring lookups.
func (g *GPG) FormatKeys(ctx context.Context, ids []string) map[string]string {
	formatted := make(map[string]string, len(ids))
	privKeys, _ := g.cachedPrivKeys(ctx)
	pubKeys, _ := g.cachedPubKeys(ctx)

	for _, id := range ids {
		matches := privKeys.FindKeys(id)
		matches = append(matches, pubKeys.FindKeys(id)...)
		if desc := describeKeys(matches); desc != "" {
			formatted[id] = desc
		}
	}

	return formatted
}

// describeKeys formats the keys that match one recipient ID. It lists all of
// them if there are several, since GPG picks one by rules of its own.
func describeKeys(kl gpg.KeyList) string {
	seen := make(map[string]bool, len(kl))
	lines := make([]string, 0, len(kl))
	for _, k := range kl {
		if seen[k.Fingerprint] {
			continue
		}
		seen[k.Fingerprint] = true
		lines = append(lines, k.OneLine())
	}

	if len(lines) < 2 {
		return strings.Join(lines, "")
	}

	return fmt.Sprintf("ambiguous, matches %d keys: %s", len(lines), strings.Join(lines, "; "))
}

// maxKeySize is the largest key file gopass hands to gpg.
const maxKeySize = 1 << 20

// showKey parses a key file without importing it. The file must hold exactly
// one public key.
func (g *GPG) showKey(ctx context.Context, buf []byte) (gpg.Key, error) {
	if len(buf) < 1 {
		return gpg.Key{}, fmt.Errorf("empty input")
	}
	if len(buf) > maxKeySize {
		return gpg.Key{}, fmt.Errorf("key is larger than %d bytes", maxKeySize)
	}

	ctx, cancel := withTimeout(ctx, timeoutFromContext(ctx))
	defer cancel()

	args := g.cloneArgs("--with-colons", "--show-keys")
	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Env = cLocaleEnv()
	cmd.Stdin = bytes.NewReader(buf)
	errBuf := &bytes.Buffer{}
	cmd.Stderr = errBuf
	outBuf := g.newOutputBuffer()
	cmd.Stdout = outBuf

	if err := cmd.Run(); err != nil {
		return gpg.Key{}, fmt.Errorf("failed to run command '%s %+v': %w - %s", cmd.Path, cmd.Args, err, out.Untrusted(errBuf.String()))
	}

	kl := colons.Parse(&outBuf.buf)
	if len(kl) != 1 {
		return gpg.Key{}, fmt.Errorf("public Key must contain exactly one Entity")
	}
	if kl[0].KeyType != "pub" {
		return gpg.Key{}, fmt.Errorf("not a public key")
	}

	return kl[0], nil
}

// VerifyPublicKey inspects an untrusted key blob, verifies it contains exactly
// one public key (never a secret key or multi-key bundle), and verifies that
// the key's fingerprint, subkey, or identity matches recipient.
func (g *GPG) VerifyPublicKey(ctx context.Context, recipient string, buf []byte) (string, []string, error) {
	k, err := g.showKey(ctx, buf)
	if err != nil {
		return "", nil, err
	}

	fp := strings.ToUpper(strings.TrimSpace(k.Fingerprint))
	names := make([]string, 0, len(k.Identities))
	for _, v := range k.Identities {
		names = append(names, v.ID())
	}
	sort.Strings(names)

	r := strings.TrimSpace(recipient)
	if r == "" {
		return "", nil, fmt.Errorf("empty recipient")
	}

	if hexID := normalizeHexKeyID(r); len(hexID) >= 8 {
		if keyMatchesHex(fp, r) {
			return fp, names, nil
		}
		if _, ok := k.MatchSubKey(r); ok {
			return fp, names, nil
		}

		return "", nil, fmt.Errorf("public key fingerprint %s does not match recipient %q", fp, out.Untrusted(r))
	}

	if len(gpg.KeyList{k}.FindKeys(r)) > 0 {
		return fp, names, nil
	}

	return "", nil, fmt.Errorf("public key %s identities do not match recipient %q", fp, out.Untrusted(r))
}

// ReadNamesFromKey unmarshals and returns the names associated with the given public key.
func (g *GPG) ReadNamesFromKey(ctx context.Context, buf []byte) ([]string, error) {
	k, err := g.showKey(ctx, buf)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(k.Identities))
	for _, v := range k.Identities {
		names = append(names, v.ID())
	}
	sort.Strings(names)

	return names, nil
}

// ImportPublicKey imports the single public key in buf into the keyring.
func (g *GPG) ImportPublicKey(ctx context.Context, buf []byte) error {
	if _, err := g.showKey(ctx, buf); err != nil {
		return fmt.Errorf("refusing to import key: %w", err)
	}

	ctx, cancel := withTimeout(ctx, timeoutFromContext(ctx))
	defer cancel()

	outBuf := &bytes.Buffer{}

	args := g.cloneArgs("--import-options", "import-minimal,import-clean", "--import")
	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Env = cLocaleEnv()
	cmd.Stdin = bytes.NewReader(buf)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	debug.Log("gpg.ImportPublicKey: %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Run(); err != nil {
		safeOut := out.Untrusted(outBuf.String()).String()
		out.Printf(ctx, "GPG import failed: %s", safeOut)

		return fmt.Errorf("failed to run command: '%s %+v': %w - %q", cmd.Path, cmd.Args, err, safeOut)
	}

	// clear key cache
	g.invalidateKeyCache()

	return nil
}

// GetFingerprint returns the fingerprint of a key.
func (g *GPG) GetFingerprint(ctx context.Context, buf []byte) (string, error) {
	k, err := g.showKey(ctx, buf)
	if err != nil {
		return "", err
	}

	return strings.ToUpper(k.Fingerprint), nil
}

// KeyMatches reports whether the single public key in buf is a key GPG could
// select for id, by fingerprint, key ID or user ID.
func (g *GPG) KeyMatches(ctx context.Context, buf []byte, id string) (bool, error) {
	k, err := g.showKey(ctx, buf)
	if err != nil {
		return false, err
	}

	return len(gpg.KeyList{k}.FindKeys(id)) > 0, nil
}

// KeyRevoked reports whether the single public key in buf carries a revocation.
func (g *GPG) KeyRevoked(ctx context.Context, buf []byte) (bool, error) {
	k, err := g.showKey(ctx, buf)
	if err != nil {
		return false, err
	}

	return k.Validity == "r", nil
}

// ExportPublicKey will export the named public key to the location given.
func (g *GPG) ExportPublicKey(ctx context.Context, id string) ([]byte, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("id is empty")
	}
	if strings.HasPrefix(id, "-") {
		return nil, fmt.Errorf("invalid key id")
	}

	ctx, cancel := withTimeout(ctx, timeoutFromContext(ctx))
	defer cancel()

	args := g.cloneArgs("--armor", "--export", "--", id)
	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)

	debug.Log("%s %+v", cmd.Path, cmd.Args)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to run command '%s %+v': %w", cmd.Path, cmd.Args, err)
	}

	if len(out) < 1 {
		return nil, fmt.Errorf("key not found")
	}

	return out, nil
}
