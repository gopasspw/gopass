package openpgp

import (
	"context"
	"fmt"
	"slices"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend"
)

var (
	_ backend.UnlockStatusProvider = (*OpenPGP)(nil)
	_ backend.PassphraseUnlocker   = (*OpenPGP)(nil)
)

// UnlockStatus reports whether the local OpenPGP secret keyring contains
// encrypted private keys and whether they are already unlocked in memory.
// It never invokes PassphrasePrompter or ExternalDecrypter.
func (o *OpenPGP) UnlockStatus(ctx context.Context) (backend.UnlockStatus, error) {
	if o == nil || o.effectiveKeyProvider(ctx) != nil {
		return backend.UnlockStatus{
			Backend:         loaderName,
			NeedsPassphrase: false,
			Unlocked:        true,
		}, nil
	}

	secList, err := readKeyringFile(o.secringPath, MaxKeyringSize, MaxKeyringPackets)
	if err != nil {
		return backend.UnlockStatus{Backend: loaderName}, err
	}

	var encryptedEntities openpgp.EntityList
	for _, e := range secList {
		if entityHasEncryptedKey(e) {
			encryptedEntities = append(encryptedEntities, e)
		}
	}
	if len(encryptedEntities) == 0 {
		return backend.UnlockStatus{
			Backend:         loaderName,
			NeedsPassphrase: false,
			Unlocked:        true,
		}, nil
	}

	o.mu.RLock()
	allUnlocked := true
	for _, diskEnt := range encryptedEntities {
		cached := o.unlockedSecs[entityFingerprint(diskEnt)]
		if !entityKeysUnlocked(diskEnt, cached) {
			allUnlocked = false

			break
		}
	}
	o.mu.RUnlock()

	return backend.UnlockStatus{
		Backend:         loaderName,
		NeedsPassphrase: true,
		Unlocked:        allUnlocked,
	}, nil
}

// UnlockWithPassphrase validates passphrase against encrypted private keys in
// the local secring.gpg and caches the unlocked entities in memory until Lock().
// It never invokes PassphrasePrompter or ExternalDecrypter.
func (o *OpenPGP) UnlockWithPassphrase(ctx context.Context, passphrase []byte) error {
	buf := slices.Clone(passphrase)
	defer clear(buf)

	if o == nil || o.effectiveKeyProvider(ctx) != nil {
		return nil
	}

	secList, err := readKeyringFile(o.secringPath, MaxKeyringSize, MaxKeyringPackets)
	if err != nil {
		return err
	}

	var encryptedEntities openpgp.EntityList
	for _, e := range secList {
		if entityHasEncryptedKey(e) {
			encryptedEntities = append(encryptedEntities, e)
		}
	}
	if len(encryptedEntities) == 0 {
		return nil
	}

	if len(buf) == 0 {
		return backend.ErrInvalidPassphrase
	}

	newlyUnlocked := make(map[string]*openpgp.Entity, len(encryptedEntities))
	for _, e := range encryptedEntities {
		if unlockEntityWithPassphrase(e, buf) {
			if fp := entityFingerprint(e); fp != "" {
				newlyUnlocked[fp] = e
			}
		} else {
			zeroEntityPrivateKeys(e)
		}
	}

	if len(newlyUnlocked) == 0 {
		return fmt.Errorf("failed to unlock OpenPGP keyring: %w", backend.ErrInvalidPassphrase)
	}

	o.mu.Lock()
	if o.unlockedSecs == nil {
		o.unlockedSecs = make(map[string]*openpgp.Entity, len(newlyUnlocked))
	}
	for fp, e := range newlyUnlocked {
		if old := o.unlockedSecs[fp]; old != nil && old != e {
			zeroEntityPrivateKeys(old)
		}
		o.unlockedSecs[fp] = e
	}
	o.mu.Unlock()

	return nil
}

func entityHasEncryptedKey(e *openpgp.Entity) bool {
	if e == nil {
		return false
	}
	if isEncryptedPrivateKey(e.PrivateKey) {
		return true
	}
	for i := range e.Subkeys {
		if isEncryptedPrivateKey(e.Subkeys[i].PrivateKey) {
			return true
		}
	}

	return false
}

func isEncryptedPrivateKey(pk *packet.PrivateKey) bool {
	return pk != nil && !pk.Dummy() && pk.Encrypted
}

func isUnlockedPrivateKey(pk *packet.PrivateKey) bool {
	return pk != nil && !pk.Dummy() && !pk.Encrypted && pk.PrivateKey != nil
}

func unlockEntityWithPassphrase(e *openpgp.Entity, passphrase []byte) bool {
	if e == nil {
		return false
	}

	decryptedAny := false
	if isEncryptedPrivateKey(e.PrivateKey) {
		if err := e.PrivateKey.Decrypt(passphrase); err != nil {
			return false
		}
		decryptedAny = true
	}
	for i := range e.Subkeys {
		pk := e.Subkeys[i].PrivateKey
		if !isEncryptedPrivateKey(pk) {
			continue
		}
		if err := pk.Decrypt(passphrase); err != nil {
			return false
		}
		decryptedAny = true
	}

	return decryptedAny
}

func entityKeysUnlocked(diskEnt, cachedEnt *openpgp.Entity) bool {
	if diskEnt == nil || cachedEnt == nil {
		return false
	}

	cachedSubs := make(map[string]*packet.PrivateKey, len(cachedEnt.Subkeys))
	for i := range cachedEnt.Subkeys {
		pk := cachedEnt.Subkeys[i].PrivateKey
		if pk == nil {
			continue
		}
		cachedSubs[publicKeyFingerprint(&pk.PublicKey)] = pk
	}

	hasEncryptedEncSubkey := false
	for i := range diskEnt.Subkeys {
		pk := diskEnt.Subkeys[i].PrivateKey
		if !isEncryptedPrivateKey(pk) {
			continue
		}
		if diskEnt.Subkeys[i].PublicKey == nil || !diskEnt.Subkeys[i].PublicKey.PubKeyAlgo.CanEncrypt() {
			continue
		}
		hasEncryptedEncSubkey = true
		cpk := cachedSubs[publicKeyFingerprint(&pk.PublicKey)]
		if !isUnlockedPrivateKey(cpk) {
			return false
		}
	}
	if hasEncryptedEncSubkey {
		return true
	}

	if isEncryptedPrivateKey(diskEnt.PrivateKey) && !isUnlockedPrivateKey(cachedEnt.PrivateKey) {
		return false
	}
	for i := range diskEnt.Subkeys {
		pk := diskEnt.Subkeys[i].PrivateKey
		if !isEncryptedPrivateKey(pk) {
			continue
		}
		cpk := cachedSubs[publicKeyFingerprint(&pk.PublicKey)]
		if !isUnlockedPrivateKey(cpk) {
			return false
		}
	}

	return true
}
