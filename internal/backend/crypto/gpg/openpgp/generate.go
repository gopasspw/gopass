package openpgp

import (
	"context"
	"crypto"
	"fmt"
	"strings"
	"unicode"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// GenerateIdentity generates a fresh Curve25519 (EdDSA primary + ECDH
// Curve25519 encryption subkey) OpenPGP keypair compatible with GnuPG 2.2+ and
// persists the public key to pubring.gpg. The private key is persisted to the
// active OpenPGPKeyProvider when present, or encrypted with passphrase (if
// non-empty) and stored atomically in 0o600 secring.gpg otherwise.
//
// Returns the full uppercase hex fingerprint of the generated primary key.
func (o *OpenPGP) GenerateIdentity(ctx context.Context, name, email, passphrase string) (string, error) {
	if err := validateIdentityField("name", name); err != nil {
		return "", err
	}
	if err := validateIdentityField("email", email); err != nil {
		return "", err
	}
	if strings.TrimSpace(name) == "" && strings.TrimSpace(email) == "" {
		return "", fmt.Errorf("at least one of name or email must be non-empty")
	}

	cfg := &packet.Config{
		Algorithm:              packet.PubKeyAlgoEdDSA,
		Curve:                  packet.Curve25519,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		Time:                   o.now,
	}

	entity, err := openpgp.NewEntity(name, "", email, cfg)
	if err != nil {
		return "", fmt.Errorf("failed to generate Curve25519 OpenPGP identity: %w", err)
	}

	fp := entityFingerprint(entity)

	if passphrase != "" {
		pw := []byte(passphrase)
		err = entity.EncryptPrivateKeys(pw, cfg)
		zeroBytes(pw)
		if err != nil {
			zeroEntityPrivateKeys(entity)

			return "", fmt.Errorf("failed to encrypt generated OpenPGP private key: %w", err)
		}
	}

	if provider := o.effectiveKeyProvider(ctx); provider != nil {
		if err := provider.StoreEntity(ctx, entity); err != nil {
			zeroEntityPrivateKeys(entity)

			return "", fmt.Errorf("failed to store generated OpenPGP identity in key provider: %w", err)
		}
	} else {
		if err := o.upsertSecretEntity(entity); err != nil {
			zeroEntityPrivateKeys(entity)

			return "", err
		}
	}

	// Always persist a public-only copy into pubring.gpg so pubEntities never
	// retains pointers to private key material.
	pubArmor, err := armorPublicEntity(entity)
	if err != nil {
		return "", err
	}
	pubOnly, err := parseSinglePublicKey(pubArmor)
	if err != nil {
		return "", err
	}
	if err := o.upsertPublicEntity(pubOnly); err != nil {
		return "", err
	}

	return fp, nil
}

func validateIdentityField(field, value string) error {
	if strings.ContainsAny(value, "()<>\x00\r\n") {
		return fmt.Errorf("invalid %s: forbidden OpenPGP user ID or control characters", field)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid %s: control characters are not permitted", field)
		}
	}

	return nil
}
