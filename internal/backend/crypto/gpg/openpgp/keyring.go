package openpgp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strings"
	"text/template"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

// ListRecipients returns the sorted fingerprints of all usable public keys.
func (o *OpenPGP) ListRecipients(ctx context.Context) ([]string, error) {
	kl, err := o.publicKeyList(ctx)
	if err != nil {
		return nil, err
	}

	return kl.UseableKeys(gpg.IsAlwaysTrust(ctx)).Fingerprints(), nil
}

// PublicKeys returns unfiltered public key metadata matching needle, or all
// public keys when needle is empty. Used for ADR A-13 diagnostics to
// distinguish expired, revoked, disabled, and non-encrypting keys from missing
// keys.
func (o *OpenPGP) PublicKeys(ctx context.Context, needle string) (gpg.KeyList, error) {
	kl, err := o.publicKeyList(ctx)
	if err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(needle)
	if trimmed == "" {
		return kl, nil
	}
	if strings.HasPrefix(trimmed, "-") {
		return nil, nil
	}

	return kl.FindKeys(trimmed), nil
}

// FindRecipients searches for usable public keys matching needles and returns
// their full uppercase fingerprints (or forced "!" subkey identifiers). A single
// needle matching more than one usable key is rejected with
// backend.ErrAmbiguousRecipient.
func (o *OpenPGP) FindRecipients(ctx context.Context, needles ...string) ([]string, error) {
	alwaysTrust := gpg.IsAlwaysTrust(ctx)

	kl, err := o.publicKeyList(ctx)
	if err != nil {
		return nil, err
	}

	if len(needles) == 0 {
		return kl.UseableKeys(alwaysTrust).Fingerprints(), nil
	}

	recp := make([]string, 0, len(needles))
	for _, val := range needles {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") {
			continue
		}

		matched := kl.FindKeys(trimmed)
		if strings.HasSuffix(trimmed, "!") {
			forced, err := findForcedSubkeyMatches(matched, trimmed, alwaysTrust)
			if err != nil {
				return nil, err
			}
			if len(forced) == 1 && !slices.Contains(recp, trimmed) {
				recp = append(recp, trimmed)
			}

			continue
		}

		useable := matched.UseableKeys(alwaysTrust)
		fps := useable.Fingerprints()
		if len(fps) > 1 {
			return nil, fmt.Errorf("recipient %q matched %d keys (%s): %w", trimmed, len(fps), strings.Join(fps, ", "), backend.ErrAmbiguousRecipient)
		}
		if len(fps) == 1 && !slices.Contains(recp, fps[0]) {
			recp = append(recp, fps[0])
		}
	}

	return recp, nil
}

// ListIdentities returns the sorted key IDs ("0x<16-hex>") of all usable secret
// keys available via the active OpenPGPKeyProvider or local secring.gpg.
func (o *OpenPGP) ListIdentities(ctx context.Context) ([]string, error) {
	kl, err := o.secretKeyList(ctx)
	if err != nil {
		return nil, err
	}

	return kl.UseableKeys(gpg.IsAlwaysTrust(ctx)).Recipients(), nil
}

// FindIdentities searches available secret keys matching needles and returns
// their key IDs ("0x<16-hex>").
func (o *OpenPGP) FindIdentities(ctx context.Context, needles ...string) ([]string, error) {
	kl, err := o.secretKeyList(ctx)
	if err != nil {
		return nil, err
	}

	alwaysTrust := gpg.IsAlwaysTrust(ctx)
	if len(needles) == 0 {
		return kl.UseableKeys(alwaysTrust).Recipients(), nil
	}

	matched := make(gpg.KeyList, 0, len(needles))
	seen := make(map[string]struct{}, len(needles))
	for _, needle := range needles {
		trimmed := strings.TrimSpace(needle)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") {
			continue
		}
		for _, k := range kl.FindKeys(trimmed) {
			if _, ok := seen[k.Fingerprint]; ok {
				continue
			}
			seen[k.Fingerprint] = struct{}{}
			matched = append(matched, k)
		}
	}

	return matched.UseableKeys(alwaysTrust).Recipients(), nil
}

// Fingerprint returns the fingerprint matching id. If id ends with "!" and
// matches a subkey, the subkey's fingerprint with the trailing "!" is returned.
func (o *OpenPGP) Fingerprint(ctx context.Context, id string) string {
	k, found := o.findKey(ctx, id)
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

// FormatKey formats details of a key matching id using tpl (or OneLine if tpl
// is empty).
func (o *OpenPGP) FormatKey(ctx context.Context, id, tpl string) string {
	if tpl == "" {
		k, found := o.findKey(ctx, id)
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
	if k, found := o.findKey(ctx, id); found {
		gid = k.Identity()
	}

	buf := &bytes.Buffer{}
	if err := tmpl.Execute(buf, gid); err != nil {
		debug.Log("openpgp: failed to render template %q: %s", tpl, err)

		return ""
	}

	return buf.String()
}

// FormatKeys formats multiple key IDs in bulk.
func (o *OpenPGP) FormatKeys(ctx context.Context, ids []string) map[string]string {
	formatted := make(map[string]string, len(ids))
	privKeys, _ := o.secretKeyList(ctx)
	pubKeys, _ := o.publicKeyList(ctx)

	for _, id := range ids {
		matches := privKeys.FindKeys(id)
		matches = append(matches, pubKeys.FindKeys(id)...)
		if desc := describeKeys(matches); desc != "" {
			formatted[id] = desc
		}
	}

	return formatted
}

// ReadNamesFromKey parses a single public key blob and returns its sorted
// non-revoked identity strings.
func (o *OpenPGP) ReadNamesFromKey(_ context.Context, buf []byte) ([]string, error) {
	entity, err := parseSinglePublicKey(buf)
	if err != nil {
		return nil, err
	}

	k := entityToGPGKey(entity, false, nil, nil, nil, o.now())

	return sortedIdentityNames(k), nil
}

// GetFingerprint parses a single public key blob and returns its uppercase hex
// primary fingerprint.
func (o *OpenPGP) GetFingerprint(_ context.Context, buf []byte) (string, error) {
	entity, err := parseSinglePublicKey(buf)
	if err != nil {
		return "", err
	}

	return entityFingerprint(entity), nil
}

// VerifyPublicKey inspects an untrusted key blob, verifies it contains exactly
// one public key (never a secret key or multi-key bundle, bounded in size and
// packet count), and verifies that its fingerprint, subkey, or identity matches
// recipient.
func (o *OpenPGP) VerifyPublicKey(_ context.Context, recipient string, buf []byte) (string, []string, error) {
	entity, err := parseSinglePublicKey(buf)
	if err != nil {
		return "", nil, err
	}

	k := entityToGPGKey(entity, false, nil, nil, nil, o.now())
	fp := strings.ToUpper(strings.TrimSpace(k.Fingerprint))
	names := sortedIdentityNames(k)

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

// KeyMatches reports whether the single public key in buf matches id by
// fingerprint, key ID, subkey ID, or user ID.
func (o *OpenPGP) KeyMatches(_ context.Context, buf []byte, id string) (bool, error) {
	entity, err := parseSinglePublicKey(buf)
	if err != nil {
		return false, err
	}

	k := entityToGPGKey(entity, false, nil, nil, nil, o.now())

	return len(gpg.KeyList{k}.FindKeys(id)) > 0, nil
}

// KeyRevoked reports whether the single public key in buf carries a primary key
// revocation (or has all identities revoked).
func (o *OpenPGP) KeyRevoked(_ context.Context, buf []byte) (bool, error) {
	entity, err := parseSinglePublicKey(buf)
	if err != nil {
		return false, err
	}

	return entityIsRevoked(entity, o.now()), nil
}

// ImportPublicKey validates and imports a single public key blob into
// pubring.gpg using atomic 0o600 persistence via fsutil.WritePrivateFile.
// Existing revocations on the same fingerprint are preserved so re-importing an
// older key blob can never strip a known revocation.
func (o *OpenPGP) ImportPublicKey(_ context.Context, buf []byte) error {
	incoming, err := parseSinglePublicKey(buf)
	if err != nil {
		return fmt.Errorf("refusing to import key: %w", err)
	}

	return o.upsertPublicEntity(incoming)
}

// ExportPublicKey exports the single public key matching id in ASCII-armored
// format. It never exports private key material.
func (o *OpenPGP) ExportPublicKey(ctx context.Context, id string) ([]byte, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("id is empty")
	}
	if strings.HasPrefix(id, "-") {
		return nil, fmt.Errorf("invalid key id")
	}

	entities, err := o.allPublicEntities(ctx)
	if err != nil {
		return nil, err
	}

	matched := o.matchEntitiesByID(ctx, entities, id)
	if len(matched) == 0 {
		return nil, ErrKeyNotFound
	}
	if len(matched) > 1 {
		return nil, fmt.Errorf("key %q matched %d keys: %w", out.Untrusted(id), len(matched), backend.ErrAmbiguousRecipient)
	}

	return armorPublicEntity(matched[0])
}

func armorPublicEntity(entity *openpgp.Entity) ([]byte, error) {
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create ASCII armor encoder: %w", err)
	}
	if err := entity.Serialize(w); err != nil {
		_ = w.Close()

		return nil, fmt.Errorf("failed to serialize public key: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize ASCII armor: %w", err)
	}
	buf.WriteByte('\n')

	return buf.Bytes(), nil
}

func (o *OpenPGP) upsertPublicEntity(incoming *openpgp.Entity) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	existingList, err := readKeyringFile(o.pubringPath, MaxKeyringSize, MaxKeyringPackets)
	if err != nil {
		return fmt.Errorf("failed to load public keyring: %w", err)
	}

	inFP := entityFingerprint(incoming)
	updated := make(openpgp.EntityList, 0, len(existingList)+1)
	replaced := false
	for _, existing := range existingList {
		if entityFingerprint(existing) == inFP {
			mergePreservingRevocations(existing, incoming)
			updated = append(updated, incoming)
			replaced = true

			continue
		}
		updated = append(updated, existing)
	}
	if !replaced {
		updated = append(updated, incoming)
	}

	if err := o.writePublicKeyringLocked(updated); err != nil {
		return err
	}

	o.pubEntities = updated
	o.pubLoaded = true

	return nil
}

func (o *OpenPGP) upsertSecretEntity(incoming *openpgp.Entity) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	existingList, err := readKeyringFile(o.secringPath, MaxKeyringSize, MaxKeyringPackets)
	if err != nil {
		return fmt.Errorf("failed to load secret keyring: %w", err)
	}

	inFP := entityFingerprint(incoming)
	updated := make(openpgp.EntityList, 0, len(existingList)+1)
	replaced := false
	for _, existing := range existingList {
		if entityFingerprint(existing) == inFP {
			updated = append(updated, incoming)
			replaced = true

			continue
		}
		updated = append(updated, existing)
	}
	if !replaced {
		updated = append(updated, incoming)
	}

	if err := o.writeSecretKeyringLocked(updated); err != nil {
		return err
	}

	o.secEntities = updated
	o.secLoaded = true

	return nil
}

func (o *OpenPGP) writePublicKeyringLocked(entities openpgp.EntityList) error {
	if err := ensurePrivateDir(o.dir); err != nil {
		return err
	}

	var buf bytes.Buffer
	for _, e := range entities {
		if e == nil || e.PrimaryKey == nil {
			continue
		}
		if err := e.Serialize(&buf); err != nil {
			return fmt.Errorf("failed to serialize public key %s: %w", entityFingerprint(e), err)
		}
	}

	if err := fsutil.WritePrivateFile(o.pubringPath, buf.Bytes()); err != nil {
		return fmt.Errorf("failed to persist public keyring: %w", err)
	}

	return nil
}

func (o *OpenPGP) writeSecretKeyringLocked(entities openpgp.EntityList) error {
	if err := ensurePrivateDir(o.dir); err != nil {
		return err
	}

	var buf bytes.Buffer
	for _, e := range entities {
		if e == nil || e.PrivateKey == nil {
			continue
		}
		if err := e.SerializePrivateWithoutSigning(&buf, nil); err != nil {
			return fmt.Errorf("failed to serialize secret key %s: %w", entityFingerprint(e), err)
		}
	}
	raw := buf.Bytes()
	defer zeroBytes(raw)

	if err := fsutil.WritePrivateFile(o.secringPath, raw); err != nil {
		return fmt.Errorf("failed to persist secret keyring: %w", err)
	}

	return nil
}

func ensurePrivateDir(dir string) error {
	if fi, err := os.Lstat(dir); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to use symlinked keyring directory %q", dir)
		}
		if !fi.IsDir() {
			return fmt.Errorf("keyring path %q is not a directory", dir)
		}

		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to inspect keyring directory %q: %w", dir, err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create keyring directory %q: %w", dir, err)
	}

	return nil
}

func readKeyringFile(path string, maxSize, maxPackets int) (openpgp.EntityList, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return openpgp.EntityList{}, nil
		}

		return nil, fmt.Errorf("failed to stat keyring %q: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing to read symlinked keyring %q", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read non-regular keyring %q", path)
	}
	if fi.Size() > int64(maxSize) {
		return nil, fmt.Errorf("keyring %q exceeds maximum size of %d bytes", path, maxSize)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read keyring %q: %w", path, err)
	}

	return parseKeyringBounded(data, maxSize, maxPackets)
}

func (o *OpenPGP) loadPublicEntities(ctx context.Context) (openpgp.EntityList, error) {
	useCache := gpg.UseCache(ctx)
	if useCache {
		o.mu.RLock()
		if o.pubLoaded {
			res := slices.Clone(o.pubEntities)
			o.mu.RUnlock()

			return res, nil
		}
		o.mu.RUnlock()
	}

	el, err := readKeyringFile(o.pubringPath, MaxKeyringSize, MaxKeyringPackets)
	if err != nil {
		return nil, err
	}

	o.mu.Lock()
	o.pubEntities = slices.Clone(el)
	o.pubLoaded = true
	o.mu.Unlock()

	return el, nil
}

func (o *OpenPGP) loadSecretEntities(ctx context.Context) (openpgp.EntityList, error) {
	if provider := o.effectiveKeyProvider(ctx); provider != nil {
		el, err := provider.Entities(ctx)
		if err != nil {
			return nil, fmt.Errorf("openpgp key provider failed: %w", err)
		}

		return el, nil
	}

	useCache := gpg.UseCache(ctx)
	if useCache {
		o.mu.RLock()
		if o.secLoaded {
			res := slices.Clone(o.secEntities)
			o.mu.RUnlock()

			return res, nil
		}
		o.mu.RUnlock()
	}

	el, err := readKeyringFile(o.secringPath, MaxKeyringSize, MaxKeyringPackets)
	if err != nil {
		return nil, err
	}

	o.mu.Lock()
	o.secEntities = slices.Clone(el)
	o.secLoaded = true
	o.mu.Unlock()

	return el, nil
}

// allPublicEntities returns the union of pubring.gpg entities and any secret
// entities whose primary fingerprint is not yet present in pubring.gpg.
func (o *OpenPGP) allPublicEntities(ctx context.Context) (openpgp.EntityList, error) {
	pubList, err := o.loadPublicEntities(ctx)
	if err != nil {
		return nil, err
	}

	secList, secErr := o.loadSecretEntities(ctx)
	if secErr != nil {
		debug.Log("openpgp: failed to load secret entities while listing public keys: %s", secErr)

		return pubList, nil
	}

	seen := make(map[string]struct{}, len(pubList)+len(secList))
	merged := make(openpgp.EntityList, 0, len(pubList)+len(secList))
	for _, e := range pubList {
		fp := entityFingerprint(e)
		if fp == "" {
			continue
		}
		seen[fp] = struct{}{}
		merged = append(merged, e)
	}
	for _, e := range secList {
		fp := entityFingerprint(e)
		if fp == "" {
			continue
		}
		if _, ok := seen[fp]; ok {
			continue
		}
		seen[fp] = struct{}{}
		merged = append(merged, e)
	}

	return merged, nil
}

func (o *OpenPGP) publicKeyList(ctx context.Context) (gpg.KeyList, error) {
	pubList, err := o.loadPublicEntities(ctx)
	if err != nil {
		return nil, err
	}

	secList, secErr := o.loadSecretEntities(ctx)
	if secErr != nil {
		debug.Log("openpgp: failed to load secret entities for trust check: %s", secErr)
	}

	ownFPs := make(map[string]bool, len(secList))
	for _, se := range secList {
		if fp := entityFingerprint(se); fp != "" {
			ownFPs[fp] = true
		}
	}

	now := o.now()
	seen := make(map[string]struct{}, len(pubList)+len(secList))
	kl := make(gpg.KeyList, 0, len(pubList)+len(secList))

	for _, e := range pubList {
		fp := entityFingerprint(e)
		if fp == "" {
			continue
		}
		seen[fp] = struct{}{}
		kl = append(kl, entityToGPGKey(e, false, secList, ownFPs, o.disabled, now))
	}
	for _, e := range secList {
		fp := entityFingerprint(e)
		if fp == "" {
			continue
		}
		if _, ok := seen[fp]; ok {
			continue
		}
		seen[fp] = struct{}{}
		kl = append(kl, entityToGPGKey(e, false, secList, ownFPs, o.disabled, now))
	}

	return kl, nil
}

func (o *OpenPGP) secretKeyList(ctx context.Context) (gpg.KeyList, error) {
	secList, err := o.loadSecretEntities(ctx)
	if err != nil {
		return nil, err
	}

	ownFPs := make(map[string]bool, len(secList))
	for _, se := range secList {
		if fp := entityFingerprint(se); fp != "" {
			ownFPs[fp] = true
		}
	}

	now := o.now()
	kl := make(gpg.KeyList, 0, len(secList))
	for _, e := range secList {
		if e == nil || e.PrivateKey == nil {
			continue
		}
		kl = append(kl, entityToGPGKey(e, true, secList, ownFPs, o.disabled, now))
	}

	return kl, nil
}

func (o *OpenPGP) findKey(ctx context.Context, id string) (gpg.Key, bool) {
	if kl, err := o.secretKeyList(ctx); err == nil {
		if matches := kl.FindKeys(id); len(matches) >= 1 {
			return matches[0], true
		}
	}
	if kl, err := o.publicKeyList(ctx); err == nil {
		if matches := kl.FindKeys(id); len(matches) >= 1 {
			return matches[0], true
		}
	}

	return gpg.Key{Fingerprint: id}, false
}

func (o *OpenPGP) matchEntitiesByID(_ context.Context, entities openpgp.EntityList, id string) openpgp.EntityList {
	now := o.now()
	matched := make(openpgp.EntityList, 0, 1)
	for _, e := range entities {
		k := entityToGPGKey(e, false, nil, nil, o.disabled, now)
		if len(gpg.KeyList{k}.FindKeys(id)) > 0 {
			matched = append(matched, e)
		}
	}

	return matched
}

func sortedIdentityNames(k gpg.Key) []string {
	names := make([]string, 0, len(k.Identities))
	for _, v := range k.Identities {
		names = append(names, v.ID())
	}
	sort.Strings(names)

	return names
}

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

func findForcedSubkeyMatches(kl gpg.KeyList, val string, alwaysTrust bool) ([]string, error) {
	var matched []string
	for _, key := range kl {
		if !key.IsParentUsable(alwaysTrust) {
			debug.Log("openpgp: parent key %q for forced subkey %q is not usable (validity=%q)", key.Fingerprint, val, key.Validity)

			continue
		}
		if sk, ok := key.MatchSubKey(val); ok {
			if !sk.IsUseable(alwaysTrust) {
				debug.Log("openpgp: subkey %q is not usable for encryption (validity=%q)", val, sk.Validity)

				continue
			}
			target := forcedSubkeyTarget(sk, val)
			if !slices.Contains(matched, target) {
				matched = append(matched, target)
			}

			continue
		}
		if key.IsUseable(alwaysTrust) && keyMatchesHex(key.Fingerprint, val) {
			target := strings.ToUpper(strings.TrimSpace(key.Fingerprint)) + "!"
			if !slices.Contains(matched, target) {
				matched = append(matched, target)
			}
		}
	}

	if len(matched) > 1 {
		return nil, fmt.Errorf("recipient %q matched %d keys (%s): %w", val, len(matched), strings.Join(matched, ", "), backend.ErrAmbiguousRecipient)
	}

	return matched, nil
}

func forcedSubkeyTarget(sk gpg.SubKey, fallback string) string {
	target := strings.ToUpper(strings.TrimSpace(sk.Fingerprint))
	if target == "" {
		target = strings.ToUpper(strings.TrimSpace(sk.KeyID))
	}
	if target == "" {
		return fallback
	}

	return target + "!"
}

// mergePreservingRevocations copies any verified revocation signatures present
// on existing into incoming so re-importing an older copy of a key can never
// strip an already-known key or subkey revocation.
func mergePreservingRevocations(existing, incoming *openpgp.Entity) {
	if existing == nil || incoming == nil {
		return
	}

	incoming.Revocations = appendUniqueSigs(incoming.Revocations, existing.Revocations)

	if len(existing.Subkeys) == 0 || len(incoming.Subkeys) == 0 {
		return
	}
	existingByFP := make(map[string]*openpgp.Subkey, len(existing.Subkeys))
	for i := range existing.Subkeys {
		if fp := publicKeyFingerprint(existing.Subkeys[i].PublicKey); fp != "" {
			existingByFP[fp] = &existing.Subkeys[i]
		}
	}
	for i := range incoming.Subkeys {
		fp := publicKeyFingerprint(incoming.Subkeys[i].PublicKey)
		if oldSK, ok := existingByFP[fp]; ok {
			incoming.Subkeys[i].Revocations = appendUniqueSigs(incoming.Subkeys[i].Revocations, oldSK.Revocations)
		}
	}
}

func appendUniqueSigs(dst, extra []*packet.Signature) []*packet.Signature {
	if len(extra) == 0 {
		return dst
	}

	seen := make(map[string]struct{}, len(dst)+len(extra))
	for _, s := range dst {
		if raw := serializeSigBytes(s); raw != "" {
			seen[raw] = struct{}{}
		}
	}
	for _, s := range extra {
		raw := serializeSigBytes(s)
		if raw == "" {
			continue
		}
		if _, ok := seen[raw]; ok {
			continue
		}
		seen[raw] = struct{}{}
		dst = append(dst, s)
	}

	return dst
}

func serializeSigBytes(s *packet.Signature) string {
	if s == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := s.Serialize(&buf); err != nil {
		return ""
	}

	return buf.String()
}
