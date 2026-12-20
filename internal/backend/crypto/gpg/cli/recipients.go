package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

// ListRecipients returns a parsed list of GPG public keys.
func (g *GPG) ListRecipients(ctx context.Context) ([]string, error) {
	kl, err := g.cachedPubKeys(ctx)
	if err != nil {
		return nil, err
	}

	return kl.UseableKeys(gpg.IsAlwaysTrust(ctx)).Fingerprints(), nil
}

// PublicKeys returns unfiltered public key metadata matching needle, or all
// public keys when needle is empty. Used for ADR A-13 diagnostics to
// distinguish expired, revoked, disabled, and non-encrypting keys from missing
// keys.
func (g *GPG) PublicKeys(ctx context.Context, needle string) (gpg.KeyList, error) {
	trimmed := strings.TrimSpace(needle)
	if trimmed == "" {
		return g.listKeys(ctx, "public")
	}
	if strings.HasPrefix(trimmed, "-") {
		return nil, nil
	}

	return g.listKeys(ctx, "public", trimmed)
}

// FindRecipients searches for the given public keys and returns their full
// fingerprints (or forced "!" subkey identifiers). A single search needle that
// matches more than one usable key is rejected with backend.ErrAmbiguousRecipient.
func (g *GPG) FindRecipients(ctx context.Context, search ...string) ([]string, error) {
	alwaysTrust := gpg.IsAlwaysTrust(ctx)

	if len(search) == 0 {
		kl, err := g.listKeys(ctx, "public")
		if err != nil {
			return nil, err
		}
		if kl == nil {
			return nil, fmt.Errorf("no keys found")
		}

		return kl.UseableKeys(alwaysTrust).Fingerprints(), nil
	}

	recp := make([]string, 0, len(search))
	var lastErr error

	for _, val := range search {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") {
			continue
		}

		kl, err := g.listKeys(ctx, "public", trimmed)
		if err != nil {
			if len(search) == 1 {
				return nil, err
			}
			debug.Log("failed to list public key for %q: %s", trimmed, err)
			lastErr = err

			continue
		}

		if strings.HasSuffix(trimmed, "!") {
			matched, err := findForcedSubkeyMatches(kl, trimmed, alwaysTrust)
			if err != nil {
				return nil, err
			}
			if len(matched) == 1 && !slices.Contains(recp, trimmed) {
				recp = append(recp, trimmed)
			}

			continue
		}

		useable := kl.UseableKeys(alwaysTrust)
		fps := useable.Fingerprints()
		if len(fps) > 1 {
			return nil, fmt.Errorf("recipient %q matched %d keys (%s): %w", trimmed, len(fps), strings.Join(fps, ", "), backend.ErrAmbiguousRecipient)
		}
		if len(fps) == 1 && !slices.Contains(recp, fps[0]) {
			recp = append(recp, fps[0])
		}
	}

	if len(recp) == 0 && lastErr != nil {
		return nil, lastErr
	}

	debug.Log("found useable keys for %q: %q", search, recp)

	return recp, nil
}

func findForcedSubkeyMatches(kl gpg.KeyList, val string, alwaysTrust bool) ([]string, error) {
	var matched []string
	for _, key := range kl {
		if !key.IsParentUsable(alwaysTrust) {
			debug.Log("parent key %q for forced subkey %q is not useable (validity=%q, caps=%+v, exp=%v)", key.Fingerprint, val, key.Validity, key.Caps, key.ExpirationDate)

			continue
		}
		if sk, ok := key.MatchSubKey(val); ok {
			if !sk.IsUseable(alwaysTrust) {
				debug.Log("subkey %q is not useable for encryption (validity=%q, caps=%+v, exp=%v)", val, sk.Validity, sk.Caps, sk.ExpirationDate)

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

func keyMatchesHex(fp, id string) bool {
	fp = strings.ToUpper(strings.TrimSpace(fp))
	hexID := normalizeHexKeyID(id)
	if fp == "" || len(hexID) < 8 {
		return false
	}
	if fp == hexID || strings.HasSuffix(fp, hexID) {
		return true
	}
	if len(fp) == 64 && len(hexID) == 16 && strings.HasPrefix(fp, hexID) {
		return true
	}

	return false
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

func normalizeHexKeyID(id string) string {
	s := strings.TrimSpace(id)
	s = strings.TrimSuffix(s, "!")
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	s = strings.ToUpper(s)
	if len(s) == 0 {
		return ""
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'A' || c > 'F') {
			return ""
		}
	}

	return s
}

// RecipientIDs returns a list of recipient IDs for a given encrypted blob.
func (g *GPG) RecipientIDs(ctx context.Context, buf []byte) ([]string, error) {
	ctx, cancel := withTimeout(ctx, timeoutFromContext(ctx))
	defer cancel()

	recp := make([]string, 0, 5)

	// extract recipients from gpg output
	args := []string{"--batch", "--list-only", "--list-packets", "--no-default-keyring"}
	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Stdin = bytes.NewReader(buf)
	cmd.Env = cLocaleEnv()

	debug.Log("%s %+v", cmd.Path, cmd.Args)

	cmdout := g.newOutputBuffer()
	cmd.Stdout = cmdout
	cmd.Stderr = cmdout
	if err := cmd.Run(); err != nil {
		return []string{}, err
	}

	// parse the output
	scanner := bufio.NewScanner(&cmdout.buf)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		debug.Log("GPG Output: %s", line)
		if !strings.HasPrefix(line, ":pubkey enc packet:") {
			continue
		}

		m := splitPacket(line)
		keyid, found := m["keyid"]
		if !found || keyid == "" {
			// RFC 9580 v6 PKESK packets report the recipient fingerprint as "fp".
			keyid, found = m["fp"]
		}
		if !found || keyid == "" {
			continue
		}

		upperID := strings.ToUpper(keyid)
		// Preserve anonymous (--throw-keyids) recipient markers explicitly rather
		// than silently dropping them.
		if upperID == "0000000000000000" {
			recp = append(recp, upperID)

			continue
		}

		kl, err := g.listKeys(ctx, "public", keyid)
		if err != nil || len(kl) < 1 {
			// Retain unknown recipient key IDs so callers such as `gopass fsck`
			// can detect unauthorized recipients absent from the local keyring.
			recp = append(recp, upperID)

			continue
		}

		if sk, ok := kl[0].MatchSubKey(keyid); ok && sk.Fingerprint != "" {
			recp = append(recp, sk.Fingerprint)
		} else {
			recp = append(recp, kl[0].Fingerprint)
		}
	}
	if err := scanner.Err(); err != nil {
		return recp, fmt.Errorf("failed to scan gpg packet list: %w", err)
	}

	if g.throwKids {
		out.Warningf(ctx, "gpg option throw-keyids is set. some features might not work.")
	}

	return recp, nil
}

func splitPacket(in string) map[string]string {
	m := make(map[string]string, 3)
	p := strings.Split(in, ":")
	if len(p) < 3 {
		return m
	}

	p = strings.Split(strings.TrimSpace(p[2]), " ")
	for i := 0; i+1 < len(p); i += 2 {
		m[p[i]] = strings.Trim(p[i+1], ",")
	}

	return m
}
