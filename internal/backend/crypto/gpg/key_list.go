package gpg

import (
	"fmt"
	"sort"
	"strings"
)

// ErrKeyNotFound is returned when a key is not found.
var ErrKeyNotFound = fmt.Errorf("no matching key found")

// KeyList is a searchable slice of Keys.
type KeyList []Key

// Recipients returns the KeyList formatted as a recipient list.
// It does not mutate kl in place.
func (kl KeyList) Recipients() []string {
	u := make(map[string]struct{}, len(kl))

	for _, k := range kl {
		u[k.ID()] = struct{}{}
	}

	l := make([]string, 0, len(u))
	for k := range u {
		l = append(l, k)
	}

	sort.Strings(l)

	return l
}

// Fingerprints returns the KeyList formatted as a sorted, deduplicated list of
// full uppercase fingerprints (falling back to k.ID() only if Fingerprint is empty).
// It does not mutate kl in place.
func (kl KeyList) Fingerprints() []string {
	u := make(map[string]struct{}, len(kl))

	for _, k := range kl {
		fp := strings.ToUpper(strings.TrimSpace(k.Fingerprint))
		if fp == "" {
			fp = k.ID()
		}
		if fp == "" {
			continue
		}
		u[fp] = struct{}{}
	}

	l := make([]string, 0, len(u))
	for fp := range u {
		l = append(l, fp)
	}

	sort.Strings(l)

	return l
}

// UseableKeys returns the list of useable (valid keys).
// It does not mutate kl in place.
func (kl KeyList) UseableKeys(alwaysTrust bool) KeyList {
	nkl := make(KeyList, 0, len(kl))

	for _, k := range kl {
		if !k.IsUseable(alwaysTrust) {
			continue
		}

		nkl = append(nkl, k)
	}

	sort.Sort(nkl)

	return nkl
}

// UnusableKeys returns the list of unusable keys (invalid keys).
func (kl KeyList) UnusableKeys(alwaysTrust bool) KeyList {
	nkl := make(KeyList, 0, len(kl))

	for _, k := range kl {
		if k.IsUseable(alwaysTrust) {
			continue
		}

		nkl = append(nkl, k)
	}

	sort.Sort(nkl)

	return nkl
}

// ErrKeyAmbiguous is returned when more than one key matches.
var ErrKeyAmbiguous = fmt.Errorf("more than one key matches")

// FindKey returns the one key that matches id. See [KeyList.FindKeys].
func (kl KeyList) FindKey(id string) (Key, error) {
	switch m := kl.FindKeys(id); len(m) {
	case 0:
		return Key{}, ErrKeyNotFound
	case 1:
		return m[0], nil
	default:
		return Key{}, ErrKeyAmbiguous
	}
}

// FindKeys returns every key GPG could select for id. Like GPG it reads a
// hex id as a full fingerprint or a short or long key ID of the key or one of
// its subkeys, <addr> as an exact email, and anything else as a
// case-insensitive substring of a user ID.
func (kl KeyList) FindKeys(id string) KeyList {
	id = strings.TrimSpace(id)
	hexID := strings.TrimSuffix(id, "!")
	if strings.HasPrefix(hexID, "0x") || strings.HasPrefix(hexID, "0X") {
		hexID = hexID[2:]
	}
	hexID = strings.ToUpper(hexID)
	if hexID == "" || id == "<>" {
		return nil
	}

	var matches KeyList
	for _, k := range kl {
		if k.hasKeyID(hexID) || k.hasUserID(id) {
			matches = append(matches, k)
		}
	}

	return matches
}

func (k Key) hasKeyID(hexID string) bool {
	if matchKeyID(k.Fingerprint, hexID) {
		return true
	}
	for _, sk := range k.SubKeyList {
		if matchKeyID(sk.Fingerprint, hexID) || matchKeyID(sk.KeyID, hexID) {
			return true
		}
	}
	for sk := range k.SubKeys {
		if matchKeyID(sk, hexID) {
			return true
		}
	}

	return false
}

// matchKeyID reports whether hexID is the fingerprint or key ID fp, or the
// 8 or 16 digit key ID derived from it.
func matchKeyID(fp, hexID string) bool {
	fp = strings.ToUpper(strings.TrimPrefix(strings.TrimPrefix(fp, "0x"), "0X"))
	if fp == "" {
		return false
	}
	if fp == hexID {
		return true
	}
	if len(hexID) != 8 && len(hexID) != 16 {
		return false
	}
	// The key ID of a v5 key is the start of its fingerprint, not the end.
	if len(fp) == 64 {
		fp = fp[:16]
	}

	return strings.HasSuffix(fp, hexID)
}

func (k Key) hasUserID(id string) bool {
	email, exact := strings.CutPrefix(id, "<")
	email = strings.TrimSuffix(email, ">")
	needle := strings.ToLower(id)

	for _, ident := range k.Identities {
		if exact {
			if strings.EqualFold(ident.Email, email) {
				return true
			}

			continue
		}
		if strings.Contains(strings.ToLower(ident.ID()), needle) {
			return true
		}
	}

	return false
}

func (kl KeyList) Len() int {
	return len(kl)
}

func (kl KeyList) Less(i, j int) bool {
	return kl[i].Identity().Name < kl[j].Identity().Name
}

func (kl KeyList) Swap(i, j int) {
	kl[i], kl[j] = kl[j], kl[i]
}
