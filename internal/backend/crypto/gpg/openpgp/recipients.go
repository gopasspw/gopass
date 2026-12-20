package openpgp

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
)

const anonymousRecipientID = "0000000000000000"

// RecipientIDs inspects the PKESK packets of an OpenPGP ciphertext (binary or
// ASCII-armored) under strict size and header packet-count bounds.
//
// For known keys in the local keyring, it returns the resolved uppercase
// subkey (or primary) fingerprint. For unknown keys, it retains the raw
// uppercase key ID (or v6 fingerprint) so callers such as `gopass fsck` can
// detect unauthorized recipients. Anonymous (--throw-keyids) packets are
// preserved as "0000000000000000".
func (o *OpenPGP) RecipientIDs(ctx context.Context, ciphertext []byte) ([]string, error) {
	raw, err := decodeMessageBytes(ciphertext, MaxCiphertextSize)
	if err != nil {
		return nil, err
	}

	r := bytes.NewReader(raw)
	rawIDs := make([]string, 0, 4)
	packetCount := 0
	needKeyLookup := false

	for {
		p, err := packet.Read(r)
		if errors.Is(err, io.EOF) {
			break
		}

		packetCount++
		if packetCount > MaxMessageHeaderPackets {
			return nil, fmt.Errorf("OpenPGP message exceeds maximum header packet count (%d)", MaxMessageHeaderPackets)
		}

		if err != nil {
			var unknownErr pgperrors.UnknownPacketTypeError
			var unsupportedErr pgperrors.UnsupportedError
			if errors.As(err, &unknownErr) || errors.As(err, &unsupportedErr) {
				continue
			}

			return nil, fmt.Errorf("malformed OpenPGP packet: %w", err)
		}

		switch pkt := p.(type) {
		case *packet.EncryptedKey:
			id := pkeskRecipientID(pkt)
			rawIDs = append(rawIDs, id)
			if id != anonymousRecipientID {
				needKeyLookup = true
			}
		case *packet.SymmetricallyEncrypted, *packet.AEADEncrypted:
			// All PKESK packets precede the encrypted data packet; stop scanning.
			goto resolve
		}
	}

resolve:
	if len(rawIDs) == 0 {
		return []string{}, nil
	}

	var pubKeys gpg.KeyList
	if needKeyLookup {
		pubKeys, _ = o.publicKeyList(ctx)
	}

	recp := make([]string, 0, len(rawIDs))
	for _, id := range rawIDs {
		if id == anonymousRecipientID {
			recp = append(recp, anonymousRecipientID)

			continue
		}

		kl := pubKeys.FindKeys(id)
		if len(kl) < 1 {
			recp = append(recp, id)

			continue
		}

		if sk, ok := kl[0].MatchSubKey(id); ok && sk.Fingerprint != "" {
			recp = append(recp, strings.ToUpper(sk.Fingerprint))
		} else {
			recp = append(recp, strings.ToUpper(kl[0].Fingerprint))
		}
	}

	return recp, nil
}

func pkeskRecipientID(pkt *packet.EncryptedKey) string {
	if pkt == nil {
		return anonymousRecipientID
	}
	if pkt.Version == 6 {
		if len(pkt.KeyFingerprint) > 0 {
			return strings.ToUpper(hex.EncodeToString(pkt.KeyFingerprint))
		}
		if pkt.KeyId == 0 {
			return anonymousRecipientID
		}
	}
	if pkt.KeyId == 0 {
		return anonymousRecipientID
	}

	return fmt.Sprintf("%016X", pkt.KeyId)
}
