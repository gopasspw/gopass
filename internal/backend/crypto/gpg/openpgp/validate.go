package openpgp

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
)

const armorBeginPrefix = "-----BEGIN PGP "

// parseSinglePublicKey parses an untrusted public key blob (ASCII-armored or
// binary) with strict size, packet-count, and structural bounds. It rejects
// empty blobs, oversized blobs, multi-key bundles, secret keys, and trailing
// packets or armor blocks.
func parseSinglePublicKey(buf []byte) (*openpgp.Entity, error) {
	if len(buf) == 0 {
		return nil, fmt.Errorf("%w: empty input", ErrInvalidKey)
	}
	if len(buf) > MaxKeySize {
		return nil, fmt.Errorf("%w: key exceeds maximum size of %d bytes", ErrInvalidKey, MaxKeySize)
	}

	rawPackets, err := decodeSingleKeyBytes(buf, MaxKeySize)
	if err != nil {
		return nil, err
	}

	if err := prescanSinglePublicKeyPackets(rawPackets); err != nil {
		return nil, err
	}

	pr := packet.NewReader(bytes.NewReader(rawPackets))
	entity, err := openpgp.ReadEntity(pr)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}

	if entity == nil || entity.PrimaryKey == nil {
		return nil, fmt.Errorf("%w: missing primary key", ErrInvalidKey)
	}
	if entity.PrivateKey != nil {
		return nil, fmt.Errorf("%w: secret key material is not permitted in public key", ErrInvalidKey)
	}
	for _, sk := range entity.Subkeys {
		if sk.PrivateKey != nil {
			return nil, fmt.Errorf("%w: secret subkey material is not permitted in public key", ErrInvalidKey)
		}
	}

	// Ensure no extra entity or trailing packets follow the first entity.
	if extra, err := pr.Next(); err == nil {
		return nil, fmt.Errorf("%w: unexpected trailing packet %T (public key must contain exactly one entity)", ErrInvalidKey, extra)
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing packet error: %w", ErrInvalidKey, err)
	}

	return entity, nil
}

// decodeSingleKeyBytes extracts raw OpenPGP packets from a single public key
// blob, handling both ASCII armor and raw binary packets while rejecting
// non-public armor blocks and multiple concatenated armor blocks.
func decodeSingleKeyBytes(buf []byte, maxDecoded int) ([]byte, error) {
	trimmed := bytes.TrimLeft(buf, " \t\r\n")
	if !bytes.HasPrefix(trimmed, []byte(armorBeginPrefix)) {
		return buf, nil
	}

	// Reject multi-block armored inputs before decoding.
	firstEndIdx := bytes.Index(trimmed, []byte("-----END PGP "))
	if firstEndIdx < 0 {
		return nil, fmt.Errorf("%w: malformed ASCII armor (missing END marker)", ErrInvalidKey)
	}

	afterEnd := trimmed[firstEndIdx:]
	if nl := bytes.IndexByte(afterEnd, '\n'); nl >= 0 {
		if len(bytes.TrimSpace(afterEnd[nl+1:])) > 0 {
			return nil, fmt.Errorf("%w: public key must contain exactly one armored block", ErrInvalidKey)
		}
	}

	block, err := armor.Decode(bytes.NewReader(trimmed))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid ASCII armor: %w", ErrInvalidKey, err)
	}
	if block.Type != openpgp.PublicKeyType {
		return nil, fmt.Errorf("%w: unexpected armor block type %q (not a public key)", ErrInvalidKey, block.Type)
	}

	raw, err := io.ReadAll(io.LimitReader(block.Body, int64(maxDecoded)+1))
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read armored body: %w", ErrInvalidKey, err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: empty armored public key", ErrInvalidKey)
	}
	if len(raw) > maxDecoded {
		return nil, fmt.Errorf("%w: decoded key exceeds maximum size of %d bytes", ErrInvalidKey, maxDecoded)
	}

	return raw, nil
}

// prescanSinglePublicKeyPackets enforces packet count, identity count, subkey
// count, single-entity, and public-only invariants before handing packets to
// openpgp.ReadEntity. It uses packet.Read directly (not packet.Reader.Next) so
// Marker, Trust, Padding, and unknown packets are counted toward MaxKeyPackets.
func prescanSinglePublicKeyPackets(raw []byte) error {
	r := bytes.NewReader(raw)

	var (
		packetCount  int
		primaryCount int
		subkeyCount  int
		uidCount     int
	)

	for {
		p, err := packet.Read(r)
		if errors.Is(err, io.EOF) {
			break
		}

		packetCount++
		if packetCount > MaxKeyPackets {
			return fmt.Errorf("%w: key exceeds maximum packet count (%d)", ErrInvalidKey, MaxKeyPackets)
		}

		if err != nil {
			var unknownErr pgperrors.UnknownPacketTypeError
			var unsupportedErr pgperrors.UnsupportedError
			if errors.As(err, &unknownErr) || errors.As(err, &unsupportedErr) {
				continue
			}

			return fmt.Errorf("%w: malformed packet: %w", ErrInvalidKey, err)
		}

		switch pkt := p.(type) {
		case *packet.PrivateKey:
			return fmt.Errorf("%w: not a public key", ErrInvalidKey)
		case *packet.PublicKey:
			if pkt.IsSubkey {
				subkeyCount++
				if subkeyCount > MaxSubkeysPerKey {
					return fmt.Errorf("%w: key exceeds maximum subkey count (%d)", ErrInvalidKey, MaxSubkeysPerKey)
				}
			} else {
				primaryCount++
				if primaryCount > 1 {
					return fmt.Errorf("%w: public key must contain exactly one entity", ErrInvalidKey)
				}
			}
		case *packet.UserId:
			uidCount++
			if uidCount > MaxIdentitiesPerKey {
				return fmt.Errorf("%w: key exceeds maximum user ID count (%d)", ErrInvalidKey, MaxIdentitiesPerKey)
			}
		}
	}

	if primaryCount != 1 {
		return fmt.Errorf("%w: public key must contain exactly one entity", ErrInvalidKey)
	}

	return nil
}

// parseKeyringBounded parses a local binary or ASCII-armored OpenPGP keyring
// with strict size and packet-count caps.
func parseKeyringBounded(buf []byte, maxSize, maxPackets int) (openpgp.EntityList, error) {
	if len(buf) == 0 {
		return openpgp.EntityList{}, nil
	}
	if len(buf) > maxSize {
		return nil, fmt.Errorf("keyring exceeds maximum size of %d bytes", maxSize)
	}

	raw := buf
	trimmed := bytes.TrimLeft(buf, " \t\r\n")
	if bytes.HasPrefix(trimmed, []byte(armorBeginPrefix)) {
		block, err := armor.Decode(bytes.NewReader(trimmed))
		if err != nil {
			return nil, fmt.Errorf("failed to decode armored keyring: %w", err)
		}
		decoded, err := io.ReadAll(io.LimitReader(block.Body, int64(maxSize)+1))
		if err != nil {
			return nil, fmt.Errorf("failed to read armored keyring body: %w", err)
		}
		if len(decoded) > maxSize {
			return nil, fmt.Errorf("decoded keyring exceeds maximum size of %d bytes", maxSize)
		}
		raw = decoded
	}

	r := bytes.NewReader(raw)
	count := 0
	for {
		_, err := packet.Read(r)
		if errors.Is(err, io.EOF) {
			break
		}
		count++
		if count > maxPackets {
			return nil, fmt.Errorf("keyring exceeds maximum packet count (%d)", maxPackets)
		}
		if err != nil {
			var unknownErr pgperrors.UnknownPacketTypeError
			var unsupportedErr pgperrors.UnsupportedError
			if errors.As(err, &unknownErr) || errors.As(err, &unsupportedErr) {
				continue
			}

			return nil, fmt.Errorf("malformed packet in keyring: %w", err)
		}
	}

	el, err := openpgp.ReadKeyRing(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("failed to read keyring: %w", err)
	}

	return el, nil
}

// checkEncryptKeyStrength enforces safe minimum key algorithms and sizes when
// encrypting to a recipient key. Legacy keys remain decryptable.
func checkEncryptKeyStrength(pk *packet.PublicKey) error {
	if pk == nil {
		return ErrInvalidKey
	}
	if !pk.PubKeyAlgo.CanEncrypt() {
		return ErrNoEncryptionKey
	}

	switch pk.PubKeyAlgo {
	case packet.PubKeyAlgoRSA, packet.PubKeyAlgoRSAEncryptOnly:
		bits, err := pk.BitLength()
		if err != nil {
			return fmt.Errorf("%w: unable to determine RSA key length: %w", ErrInvalidKey, err)
		}
		if bits < MinRSABitsEncrypt {
			return fmt.Errorf("%w: RSA key length %d bits is below minimum %d bits", ErrWeakKey, bits, MinRSABitsEncrypt)
		}

		return nil
	case packet.PubKeyAlgoElGamal:
		bits, err := pk.BitLength()
		if err != nil {
			return fmt.Errorf("%w: unable to determine ElGamal key length: %w", ErrInvalidKey, err)
		}
		if bits < MinElGamalBitsEncrypt {
			return fmt.Errorf("%w: ElGamal key length %d bits is below minimum %d bits", ErrWeakKey, bits, MinElGamalBitsEncrypt)
		}

		return nil
	case packet.PubKeyAlgoECDH:
		curve, err := pk.Curve()
		if err != nil || curve == "" {
			return fmt.Errorf("%w: unsupported or unknown ECDH curve", ErrWeakKey)
		}

		return nil
	case packet.PubKeyAlgoX25519, packet.PubKeyAlgoX448,
		packet.PubKeyAlgoMlkem768X25519, packet.PubKeyAlgoMlkem1024X448:
		return nil
	case packet.PubKeyAlgoDSA, packet.PubKeyAlgoECDSA, packet.PubKeyAlgoEdDSA,
		packet.PubKeyAlgoEd25519, packet.PubKeyAlgoEd448, packet.PubKeyAlgoRSASignOnly:
		return fmt.Errorf("%w: algorithm %d cannot encrypt", ErrNoEncryptionKey, pk.PubKeyAlgo)
	default:
		return fmt.Errorf("%w: algorithm %d cannot encrypt", ErrNoEncryptionKey, pk.PubKeyAlgo)
	}
}

// SelectEncryptionKey validates entity against ADR A-13 rules and returns the
// encryption key (or forced subkey when forcedSubkeyID is non-empty) to encrypt
// to. Expired, revoked, disabled, invalid, weak, and non-encrypting keys are
// unconditionally rejected even when alwaysTrust is true.
func SelectEncryptionKey(entity *openpgp.Entity, forcedSubkeyID string, now time.Time, alwaysTrust, locallyTrusted, isDisabled bool) (openpgp.Key, error) {
	var disabled map[string]bool
	if isDisabled && entity != nil && entity.PrimaryKey != nil {
		disabled = map[string]bool{
			publicKeyFingerprint(entity.PrimaryKey): true,
		}
	}

	return selectEncryptionKeyWithDisabled(entity, forcedSubkeyID, now, alwaysTrust, locallyTrusted, disabled)
}

func selectEncryptionKeyWithDisabled(entity *openpgp.Entity, forcedSubkeyID string, now time.Time, alwaysTrust, locallyTrusted bool, disabled map[string]bool) (openpgp.Key, error) {
	if entity == nil || entity.PrimaryKey == nil {
		return openpgp.Key{}, ErrInvalidKey
	}

	if disabled[publicKeyFingerprint(entity.PrimaryKey)] {
		return openpgp.Key{}, ErrKeyDisabled
	}

	if entity.Revoked(now) {
		return openpgp.Key{}, ErrKeyRevoked
	}

	primarySig, primaryID := entity.PrimarySelfSignature()
	if primarySig == nil {
		return openpgp.Key{}, fmt.Errorf("%w: missing primary self-signature", ErrInvalidKey)
	}

	if entity.PrimaryKey.KeyExpired(primarySig, now) || primarySig.SigExpired(now) {
		return openpgp.Key{}, ErrKeyExpired
	}

	if entity.PrimaryKey.Version < 6 {
		if err := validateV4Identities(entity, primaryID, now); err != nil {
			return openpgp.Key{}, err
		}
	}

	if !alwaysTrust && !locallyTrusted {
		return openpgp.Key{}, ErrKeyUntrusted
	}

	if forcedSubkeyID != "" {
		return selectForcedEncryptionKey(entity, primarySig, forcedSubkeyID, now, disabled)
	}

	return selectBestEncryptionKey(entity, primarySig, now, disabled)
}

func validateV4Identities(entity *openpgp.Entity, primaryID *openpgp.Identity, now time.Time) error {
	if primaryID != nil && primaryID.Revoked(now) {
		return fmt.Errorf("%w: primary user ID is revoked", ErrKeyRevoked)
	}

	validCount := 0
	revokedCount := 0
	for _, ident := range entity.Identities {
		if ident == nil || ident.SelfSignature == nil {
			continue
		}
		if ident.Revoked(now) {
			revokedCount++

			continue
		}
		if ident.SelfSignature.SigExpired(now) {
			continue
		}
		validCount++
	}

	if validCount == 0 {
		if revokedCount > 0 {
			return fmt.Errorf("%w: all user IDs are revoked", ErrKeyRevoked)
		}

		return fmt.Errorf("%w: no valid user ID", ErrInvalidKey)
	}

	return nil
}

func selectForcedEncryptionKey(entity *openpgp.Entity, primarySig *packet.Signature, forcedID string, now time.Time, disabled map[string]bool) (openpgp.Key, error) {
	hexID := normalizeHexKeyID(forcedID)
	if len(hexID) < 8 {
		return openpgp.Key{}, fmt.Errorf("%w: invalid forced subkey selector %q", ErrInvalidKey, forcedID)
	}

	for i := range entity.Subkeys {
		sk := &entity.Subkeys[i]
		if sk.PublicKey == nil {
			continue
		}
		if !publicKeyMatchesHex(sk.PublicKey, hexID) {
			continue
		}

		if disabled[publicKeyFingerprint(sk.PublicKey)] {
			return openpgp.Key{}, ErrKeyDisabled
		}

		if err := validateSubkeyForEncryption(sk, now); err != nil {
			return openpgp.Key{}, err
		}

		return openpgp.Key{
			Entity:        entity,
			PublicKey:     sk.PublicKey,
			PrivateKey:    sk.PrivateKey,
			SelfSignature: sk.Sig,
			Revocations:   sk.Revocations,
		}, nil
	}

	if publicKeyMatchesHex(entity.PrimaryKey, hexID) {
		if !hasEncryptFlag(primarySig) {
			return openpgp.Key{}, fmt.Errorf("%w: primary key does not have encryption flags", ErrNoEncryptionKey)
		}
		if err := checkEncryptKeyStrength(entity.PrimaryKey); err != nil {
			return openpgp.Key{}, err
		}

		return openpgp.Key{
			Entity:        entity,
			PublicKey:     entity.PrimaryKey,
			PrivateKey:    entity.PrivateKey,
			SelfSignature: primarySig,
			Revocations:   entity.Revocations,
		}, nil
	}

	return openpgp.Key{}, fmt.Errorf("%w: forced key %q not found on entity", ErrKeyNotFound, forcedID)
}

func selectBestEncryptionKey(entity *openpgp.Entity, primarySig *packet.Signature, now time.Time, disabled map[string]bool) (openpgp.Key, error) {
	bestIdx := -1
	var bestTime time.Time
	var lastSubErr error

	for i := range entity.Subkeys {
		sk := &entity.Subkeys[i]
		if sk.PublicKey != nil && disabled[publicKeyFingerprint(sk.PublicKey)] {
			lastSubErr = ErrKeyDisabled

			continue
		}
		if err := validateSubkeyForEncryption(sk, now); err != nil {
			lastSubErr = err

			continue
		}

		if bestIdx == -1 ||
			sk.Sig.CreationTime.After(bestTime) ||
			(sk.Sig.CreationTime.Equal(bestTime) && sk.IsPQ()) {
			bestIdx = i
			bestTime = sk.Sig.CreationTime
		}
	}

	if bestIdx != -1 {
		sk := entity.Subkeys[bestIdx]

		return openpgp.Key{
			Entity:        entity,
			PublicKey:     sk.PublicKey,
			PrivateKey:    sk.PrivateKey,
			SelfSignature: sk.Sig,
			Revocations:   sk.Revocations,
		}, nil
	}

	if hasEncryptFlag(primarySig) {
		if err := checkEncryptKeyStrength(entity.PrimaryKey); err != nil {
			return openpgp.Key{}, err
		}

		return openpgp.Key{
			Entity:        entity,
			PublicKey:     entity.PrimaryKey,
			PrivateKey:    entity.PrivateKey,
			SelfSignature: primarySig,
			Revocations:   entity.Revocations,
		}, nil
	}

	if lastSubErr != nil {
		return openpgp.Key{}, lastSubErr
	}

	return openpgp.Key{}, ErrNoEncryptionKey
}

func validateSubkeyForEncryption(sk *openpgp.Subkey, now time.Time) error {
	if sk == nil || sk.PublicKey == nil || sk.Sig == nil {
		return ErrInvalidKey
	}
	if sk.Revoked(now) {
		return ErrKeyRevoked
	}
	if sk.PublicKey.KeyExpired(sk.Sig, now) || sk.Sig.SigExpired(now) {
		return ErrKeyExpired
	}
	if !hasEncryptFlag(sk.Sig) {
		return ErrNoEncryptionKey
	}

	return checkEncryptKeyStrength(sk.PublicKey)
}

func hasEncryptFlag(sig *packet.Signature) bool {
	return sig != nil && sig.FlagsValid && (sig.FlagEncryptCommunications || sig.FlagEncryptStorage)
}

// entityIsRevoked reports whether the entity's primary key or (for v4 keys)
// primary/all identities are revoked at now.
func entityIsRevoked(entity *openpgp.Entity, now time.Time) bool {
	if entity == nil || entity.PrimaryKey == nil {
		return false
	}
	if entity.Revoked(now) {
		return true
	}
	if entity.PrimaryKey.Version >= 6 {
		return false
	}
	_, primaryID := entity.PrimarySelfSignature()
	if primaryID != nil && primaryID.Revoked(now) {
		return true
	}

	return allIdentitiesRevoked(entity, now)
}

func allIdentitiesRevoked(entity *openpgp.Entity, now time.Time) bool {
	if len(entity.Identities) == 0 {
		return false
	}
	for _, ident := range entity.Identities {
		if ident != nil && !ident.Revoked(now) {
			return false
		}
	}

	return true
}

// entityToGPGKey converts a go-crypto Entity into gopass's shared gpg.Key
// representation, evaluating ADR A-13 expiration, revocation, disability,
// encryption capabilities, key strength, and local trust.
func entityToGPGKey(
	entity *openpgp.Entity,
	isSecret bool,
	trustedSigners []*openpgp.Entity,
	ownFingerprints map[string]bool,
	disabled map[string]bool,
	now time.Time,
) gpg.Key {
	if entity == nil || entity.PrimaryKey == nil {
		return gpg.Key{}
	}

	fp := publicKeyFingerprint(entity.PrimaryKey)
	keyType := "pub"
	if isSecret {
		keyType = "sec"
	}

	primarySig, primaryID := entity.PrimarySelfSignature()
	primaryDis := disabled[fp]

	validity := primaryValidity(entity, primarySig, primaryID, isSecret, trustedSigners, ownFingerprints, primaryDis, now)
	primaryCaps := primaryCapabilities(entity.PrimaryKey, primarySig, primaryDis)

	bits, _ := entity.PrimaryKey.BitLength()
	curve, _ := entity.PrimaryKey.Curve()

	k := gpg.Key{
		KeyType:        keyType,
		KeyLength:      int(bits),
		Algorithm:      strconv.Itoa(int(entity.PrimaryKey.PubKeyAlgo)),
		Curve:          string(curve),
		Validity:       validity,
		CreationDate:   entity.PrimaryKey.CreationTime,
		ExpirationDate: keyExpiration(entity.PrimaryKey, primarySig),
		Fingerprint:    fp,
		Identities:     extractIdentities(entity, now),
		SubKeys:        make(map[string]struct{}, len(entity.Subkeys)*2),
		SubKeyList:     make([]gpg.SubKey, 0, len(entity.Subkeys)),
		Caps:           primaryCaps,
	}

	for i := range entity.Subkeys {
		sk := &entity.Subkeys[i]
		if sk.PublicKey == nil {
			continue
		}
		gsk := subkeyToGPGSubKey(sk, validity, disabled, now)
		if gsk.KeyID != "" {
			k.SubKeys[gsk.KeyID] = struct{}{}
		}
		if gsk.Fingerprint != "" {
			k.SubKeys[gsk.Fingerprint] = struct{}{}
		}
		k.SubKeyList = append(k.SubKeyList, gsk)

		// Mirror GnuPG's uppercase "E" primary summary capability: true iff at
		// least one usable encryption subkey (or encrypt-capable primary) exists.
		if gsk.Caps.Encrypt && !gsk.Caps.Deactivated && isUsableValidity(gsk.Validity) {
			k.Caps.Encrypt = true
		}
	}

	return k
}

func primaryValidity(
	entity *openpgp.Entity,
	primarySig *packet.Signature,
	primaryID *openpgp.Identity,
	isSecret bool,
	trustedSigners []*openpgp.Entity,
	ownFingerprints map[string]bool,
	isDisabled bool,
	now time.Time,
) string {
	if isDisabled {
		return "d"
	}
	if entity.Revoked(now) {
		return "r"
	}
	if primarySig == nil {
		return "i"
	}
	if entity.PrimaryKey.KeyExpired(primarySig, now) || primarySig.SigExpired(now) {
		return "e"
	}
	if entity.PrimaryKey.Version < 6 {
		if err := validateV4Identities(entity, primaryID, now); err != nil {
			if errors.Is(err, ErrKeyRevoked) {
				return "r"
			}

			return "i"
		}
	}

	fp := publicKeyFingerprint(entity.PrimaryKey)
	if isSecret || ownFingerprints[fp] {
		return "u"
	}
	if entityHasLocalCertification(entity, trustedSigners, now) {
		return "f"
	}

	return "-"
}

func primaryCapabilities(pk *packet.PublicKey, sig *packet.Signature, isDisabled bool) gpg.Capabilities {
	caps := gpg.Capabilities{
		Deactivated: isDisabled,
	}
	if sig == nil || !sig.FlagsValid {
		return caps
	}

	caps.Sign = sig.FlagSign && pk.PubKeyAlgo.CanSign()
	caps.Certify = sig.FlagCertify
	caps.Authentication = sig.FlagAuthenticate
	if hasEncryptFlag(sig) && checkEncryptKeyStrength(pk) == nil {
		caps.Encrypt = true
	}

	return caps
}

func subkeyToGPGSubKey(sk *openpgp.Subkey, parentValidity string, disabled map[string]bool, now time.Time) gpg.SubKey {
	subFP := publicKeyFingerprint(sk.PublicKey)
	subID := strings.ToUpper(sk.PublicKey.KeyIdString())
	bits, _ := sk.PublicKey.BitLength()
	curve, _ := sk.PublicKey.Curve()

	isDis := disabled[subFP]
	validity := subkeyValidity(sk, parentValidity, isDis, now)

	caps := gpg.Capabilities{
		Deactivated: isDis,
	}
	if sk.Sig != nil && sk.Sig.FlagsValid {
		caps.Sign = sk.Sig.FlagSign && sk.PublicKey.PubKeyAlgo.CanSign()
		caps.Certify = sk.Sig.FlagCertify
		caps.Authentication = sk.Sig.FlagAuthenticate
		if hasEncryptFlag(sk.Sig) && checkEncryptKeyStrength(sk.PublicKey) == nil {
			caps.Encrypt = true
		}
	}

	return gpg.SubKey{
		KeyID:          subID,
		Fingerprint:    subFP,
		KeyLength:      int(bits),
		Algorithm:      strconv.Itoa(int(sk.PublicKey.PubKeyAlgo)),
		Curve:          string(curve),
		Validity:       validity,
		CreationDate:   sk.PublicKey.CreationTime,
		ExpirationDate: keyExpiration(sk.PublicKey, sk.Sig),
		Caps:           caps,
	}
}

func subkeyValidity(sk *openpgp.Subkey, parentValidity string, isDisabled bool, now time.Time) string {
	if isDisabled {
		return "d"
	}
	if sk.Sig == nil {
		return "i"
	}
	if sk.Revoked(now) {
		return "r"
	}
	if sk.PublicKey.KeyExpired(sk.Sig, now) || sk.Sig.SigExpired(now) {
		return "e"
	}
	if !isUsableValidity(parentValidity) {
		return parentValidity
	}

	return parentValidity
}

func isUsableValidity(v string) bool {
	switch v {
	case "e", "r", "d", "i":
		return false
	default:
		return true
	}
}

func keyExpiration(pk *packet.PublicKey, sig *packet.Signature) time.Time {
	if pk == nil || sig == nil || sig.KeyLifetimeSecs == nil || *sig.KeyLifetimeSecs == 0 {
		return time.Time{}
	}

	return pk.CreationTime.Add(time.Duration(*sig.KeyLifetimeSecs) * time.Second)
}

func extractIdentities(entity *openpgp.Entity, now time.Time) map[string]gpg.Identity {
	out := make(map[string]gpg.Identity, len(entity.Identities))
	for uid, ident := range entity.Identities {
		if ident == nil || ident.SelfSignature == nil {
			continue
		}
		if ident.Revoked(now) || ident.SelfSignature.SigExpired(now) {
			continue
		}

		gi := gpg.Identity{
			UID:            uid,
			Name:           uid,
			CreationDate:   ident.SelfSignature.CreationTime,
			ExpirationDate: keyExpiration(entity.PrimaryKey, ident.SelfSignature),
		}
		if ident.UserId != nil {
			gi.Name = ident.UserId.Name
			gi.Comment = ident.UserId.Comment
			gi.Email = ident.UserId.Email
			if ident.UserId.Id != "" {
				gi.UID = ident.UserId.Id
			}
		}
		out[uid] = gi
	}

	return out
}

// entityHasLocalCertification reports whether any non-revoked identity of
// target bears a valid certification signature from one of trustedSigners.
func entityHasLocalCertification(target *openpgp.Entity, trustedSigners []*openpgp.Entity, now time.Time) bool {
	if target == nil || target.PrimaryKey == nil || len(trustedSigners) == 0 {
		return false
	}

	for _, ident := range target.Identities {
		if ident == nil || ident.Revoked(now) || ident.UserId == nil {
			continue
		}
		for _, sig := range ident.Signatures {
			if sig == nil || sig.SigExpired(now) {
				continue
			}
			for _, signer := range trustedSigners {
				if signer == nil || signer.PrimaryKey == nil || signer.Revoked(now) {
					continue
				}
				signerSig, _ := signer.PrimarySelfSignature()
				if signerSig == nil || signer.PrimaryKey.KeyExpired(signerSig, now) {
					continue
				}
				if !sig.CheckKeyIdOrFingerprint(signer.PrimaryKey) {
					continue
				}
				if err := signer.PrimaryKey.VerifyUserIdSignature(ident.UserId.Id, target.PrimaryKey, sig); err == nil {
					return true
				}
			}
		}
	}

	return false
}

func publicKeyFingerprint(pk *packet.PublicKey) string {
	if pk == nil {
		return ""
	}

	return strings.ToUpper(hex.EncodeToString(pk.Fingerprint))
}

func entityFingerprint(e *openpgp.Entity) string {
	if e == nil {
		return ""
	}

	return publicKeyFingerprint(e.PrimaryKey)
}

func normalizeFingerprintHex(fp string) string {
	s := strings.TrimSpace(fp)
	s = strings.TrimSuffix(s, "!")
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")

	return strings.ToUpper(s)
}

func normalizeHexKeyID(id string) string {
	s := normalizeFingerprintHex(id)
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

func publicKeyMatchesHex(pk *packet.PublicKey, hexID string) bool {
	if pk == nil || len(hexID) < 8 {
		return false
	}
	fp := publicKeyFingerprint(pk)
	if keyMatchesHex(fp, hexID) {
		return true
	}
	kid := strings.ToUpper(pk.KeyIdString())

	return kid != "" && (kid == hexID || strings.HasSuffix(kid, hexID))
}
