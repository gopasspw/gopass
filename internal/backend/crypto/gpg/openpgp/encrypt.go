package openpgp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

type encryptTarget struct {
	entity *openpgp.Entity
	key    openpgp.Key
}

// Encrypt encrypts plaintext to all valid recipients using integrity-protected
// OpenPGP packets (SEIPDv1/MDC for v4 keys, SEIPDv2/AEAD when all recipients
// advertise SEIPDv2) with compression disabled (matching gpgcli
// --compress-algo=none).
//
// Every recipient is validated via SelectEncryptionKey (ADR A-13): expired,
// revoked, disabled, weak, non-encrypting, untrusted (when gpg.always-trust is
// false), and ambiguous recipients are rejected. Fails closed if key listing
// fails or if zero valid recipients remain.
func (o *OpenPGP) Encrypt(ctx context.Context, plaintext []byte, recipients []string) ([]byte, error) {
	if len(recipients) == 0 {
		return nil, errors.New("recipients list is empty")
	}

	pubList, err := o.loadPublicEntities(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load public keyring: %w", err)
	}

	secList, err := o.loadSecretEntities(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load secret keyring: %w", err)
	}

	entities := mergeEntities(pubList, secList)
	ownFPs := make(map[string]bool, len(secList))
	for _, se := range secList {
		if fp := entityFingerprint(se); fp != "" {
			ownFPs[fp] = true
		}
	}

	alwaysTrust := gpg.IsAlwaysTrust(ctx)
	now := o.now()

	targets := make([]encryptTarget, 0, len(recipients))
	seenEncFPs := make(map[string]struct{}, len(recipients))
	var lastErr error

	for _, rawRecp := range recipients {
		r := strings.TrimSpace(rawRecp)
		if r == "" || strings.HasPrefix(r, "-") {
			out.Warningf(ctx, "Not using invalid key %q for encryption: invalid recipient identifier", out.Untrusted(rawRecp))
			lastErr = fmt.Errorf("invalid recipient %q", out.Untrusted(rawRecp))

			continue
		}

		forcedID := ""
		if strings.HasSuffix(r, "!") {
			forcedID = r
		}

		matchedEntities := o.matchEntitiesByID(ctx, entities, r)
		valid := make([]encryptTarget, 0, len(matchedEntities))
		var firstReject error

		for _, entity := range matchedEntities {
			fp := entityFingerprint(entity)
			locallyTrusted := ownFPs[fp] || entityHasLocalCertification(entity, secList, now)
			key, selErr := selectEncryptionKeyWithDisabled(entity, forcedID, now, alwaysTrust, locallyTrusted, o.disabled)
			if selErr != nil {
				if firstReject == nil {
					firstReject = selErr
				}

				continue
			}

			valid = append(valid, encryptTarget{entity: entity, key: key})
		}

		if len(valid) == 0 {
			reason := firstReject
			if reason == nil {
				reason = ErrKeyNotFound
			}
			debug.Log("openpgp: not using invalid key %q for encryption: %s", out.Untrusted(r), reason)
			out.Warningf(ctx, "Not using invalid key %q for encryption: %s", out.Untrusted(r), reason)
			lastErr = reason

			continue
		}

		if len(valid) > 1 {
			fps := make([]string, 0, len(valid))
			for _, t := range valid {
				fps = append(fps, publicKeyFingerprint(t.key.PublicKey))
			}
			ambErr := fmt.Errorf("recipient %q matched %d keys (%s): %w", out.Untrusted(r), len(valid), strings.Join(fps, ", "), backend.ErrAmbiguousRecipient)
			debug.Log("openpgp: %s", ambErr)
			out.Warningf(ctx, "Not using invalid key %q for encryption: %s", out.Untrusted(r), ambErr)
			lastErr = ambErr

			continue
		}

		encFP := publicKeyFingerprint(valid[0].key.PublicKey)
		if _, dup := seenEncFPs[encFP]; dup {
			continue
		}
		seenEncFPs[encFP] = struct{}{}
		targets = append(targets, valid[0])
	}

	if len(targets) == 0 {
		if lastErr != nil {
			return nil, fmt.Errorf("no valid and trusted recipients were found: %w", lastErr)
		}

		return nil, errors.New("no valid and trusted recipients were found")
	}

	ciphertext, err := o.encryptToTargets(plaintext, targets)
	if err != nil {
		return nil, err
	}

	if debug.IsEnabled() && debug.IsLogSecretsEnabled() {
		debug.V(2).Log("%s", hex.Dump(ciphertext))
	}

	return ciphertext, nil
}

func (o *OpenPGP) encryptToTargets(plaintext []byte, targets []encryptTarget) ([]byte, error) {
	candidateCiphers := []uint8{
		uint8(packet.CipherAES256),
		uint8(packet.CipherAES128),
	}
	candidateCipherSuites := [][2]uint8{
		{uint8(packet.CipherAES256), uint8(packet.AEADModeGCM)},
		{uint8(packet.CipherAES256), uint8(packet.AEADModeEAX)},
		{uint8(packet.CipherAES256), uint8(packet.AEADModeOCB)},
		{uint8(packet.CipherAES128), uint8(packet.AEADModeGCM)},
		{uint8(packet.CipherAES128), uint8(packet.AEADModeEAX)},
		{uint8(packet.CipherAES128), uint8(packet.AEADModeOCB)},
	}

	aeadSupported := true
	allPQ := len(targets) > 0

	for _, t := range targets {
		if !t.key.PublicKey.IsPQ() {
			allPQ = false
		}
		if t.key.PublicKey.PubKeyAlgo == packet.PubKeyAlgoElGamal {
			// RFC 9580 forbids ElGamal v6 PKESKs.
			aeadSupported = false
		}

		primarySig, _ := t.entity.PrimarySelfSignature()
		if primarySig == nil {
			return nil, fmt.Errorf("%w: missing primary self-signature", ErrInvalidKey)
		}
		if !primarySig.SEIPDv2 {
			aeadSupported = false
		}

		if len(primarySig.PreferredSymmetric) > 0 {
			candidateCiphers = intersectUint8(candidateCiphers, primarySig.PreferredSymmetric)
		}
		if len(primarySig.PreferredCipherSuites) > 0 {
			candidateCipherSuites = intersectSuites(candidateCipherSuites, primarySig.PreferredCipherSuites)
		}
	}

	if len(candidateCiphers) == 0 {
		candidateCiphers = []uint8{uint8(packet.CipherAES128)}
	}
	if len(candidateCipherSuites) == 0 {
		if allPQ {
			candidateCipherSuites = [][2]uint8{{uint8(packet.CipherAES256), uint8(packet.AEADModeOCB)}}
		} else {
			candidateCipherSuites = [][2]uint8{{uint8(packet.CipherAES128), uint8(packet.AEADModeOCB)}}
		}
	}

	cipher := packet.CipherFunction(candidateCiphers[0])
	if slices.Contains(candidateCiphers, uint8(packet.CipherAES256)) {
		cipher = packet.CipherAES256
	}

	aeadSuite := packet.CipherSuite{
		Cipher: packet.CipherFunction(candidateCipherSuites[0][0]),
		Mode:   packet.AEADMode(candidateCipherSuites[0][1]),
	}

	cfg := &packet.Config{
		Rand:                   rand.Reader,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		Time:                   o.now,
	}

	var symKey []byte
	if aeadSupported {
		cfg.AEADConfig = &packet.AEADConfig{DefaultMode: aeadSuite.Mode}
		cipher = aeadSuite.Cipher
		symKey = make([]byte, aeadSuite.Cipher.KeySize())
	} else {
		symKey = make([]byte, cipher.KeySize())
	}
	defer zeroBytes(symKey)

	if _, err := io.ReadFull(rand.Reader, symKey); err != nil {
		return nil, fmt.Errorf("failed to generate OpenPGP session key: %w", err)
	}

	var outBuf bytes.Buffer
	for _, t := range targets {
		if err := packet.SerializeEncryptedKeyAEAD(&outBuf, t.key.PublicKey, cipher, aeadSupported, symKey, cfg); err != nil {
			return nil, fmt.Errorf("failed to encrypt session key for %s: %w", publicKeyFingerprint(t.key.PublicKey), err)
		}
	}

	seWriter, err := packet.SerializeSymmetricallyEncrypted(&outBuf, cipher, aeadSupported, aeadSuite, symKey, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize integrity-protected OpenPGP packet: %w", err)
	}

	// Compression is intentionally disabled (matching gpgcli --compress-algo=none)
	// to prevent CRIME/BREACH-style length oracles on encrypted secrets.
	litWriter, err := packet.SerializeLiteral(seWriter, true, "", 0)
	if err != nil {
		_ = seWriter.Close()

		return nil, fmt.Errorf("failed to initialize literal data packet: %w", err)
	}

	if _, err := litWriter.Write(plaintext); err != nil {
		_ = litWriter.Close()

		return nil, fmt.Errorf("failed to write plaintext to OpenPGP stream: %w", err)
	}

	// Closing litWriter flushes the partial-length literal packet and closes
	// seWriter, writing the MDC or AEAD final authentication tag.
	if err := litWriter.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize OpenPGP message: %w", err)
	}

	return outBuf.Bytes(), nil
}

func mergeEntities(pubList, secList openpgp.EntityList) openpgp.EntityList {
	seen := make(map[string]struct{}, len(pubList)+len(secList))
	merged := make(openpgp.EntityList, 0, len(pubList)+len(secList))

	for _, e := range pubList {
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

	return merged
}

func intersectUint8(a, b []uint8) []uint8 {
	out := make([]uint8, 0, len(a))
	for _, v := range a {
		if slices.Contains(b, v) {
			out = append(out, v)
		}
	}

	return out
}

func intersectSuites(a, b [][2]uint8) [][2]uint8 {
	out := make([][2]uint8, 0, len(a))
	for _, v := range a {
		if slices.Contains(b, v) {
			out = append(out, v)
		}
	}

	return out
}
