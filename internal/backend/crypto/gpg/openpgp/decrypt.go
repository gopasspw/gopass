package openpgp

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	// maxInnerFramingOverhead permits LiteralData / Signature packet headers
	// inside a compressed message without rejecting valid secrets right at the
	// MaxOutput plaintext boundary.
	maxInnerFramingOverhead = 4096
	// maxTrailingInnerBytes bounds trailing bytes drained after LiteralData
	// (e.g., an embedded Signature packet) before verifying the MDC/AEAD tag.
	maxTrailingInnerBytes = 1 << 20
)

// Decrypt decrypts an integrity-protected OpenPGP message (binary or
// ASCII-armored) with strict ciphertext, packet-count, decompressed-stream,
// and plaintext size bounds.
//
// Unencrypted and unauthenticated (MDC-less) messages are unconditionally
// rejected. Decryption keys are resolved in order:
//  1. Active OpenPGPKeyProvider (or local secring.gpg + PassphrasePrompter,
//     zeroing passphrases immediately after use).
//  2. ExternalDecrypter smartcard fallback for PKESK session-key decryption
//     (zeroing returned session keys immediately after use).
func (o *OpenPGP) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	raw, err := decodeMessageBytes(ciphertext, MaxCiphertextSize)
	if err != nil {
		return nil, err
	}

	pkesks, edpBytes, err := parseOuterMessage(raw)
	if err != nil {
		return nil, err
	}
	if len(pkesks) == 0 {
		return nil, fmt.Errorf("%w: message contains no public-key encrypted session keys", ErrNoDecryptionKey)
	}

	decrypted, err := o.decryptSession(ctx, pkesks, edpBytes)
	if err != nil {
		return nil, err
	}

	return readAndVerifyInnerPlaintext(decrypted, o.maxOutputBytes())
}

// decodeMessageBytes validates ciphertext bounds and decodes a single
// ASCII-armored PGP MESSAGE block if present.
func decodeMessageBytes(buf []byte, maxSize int) ([]byte, error) {
	if len(buf) == 0 {
		return nil, errors.New("empty OpenPGP ciphertext")
	}
	if len(buf) > maxSize {
		return nil, fmt.Errorf("%w: ciphertext exceeds maximum size of %d bytes", ErrMessageTooLarge, maxSize)
	}

	trimmed := bytes.TrimLeft(buf, " \t\r\n")
	if !bytes.HasPrefix(trimmed, []byte(armorBeginPrefix)) {
		return buf, nil
	}

	firstEndIdx := bytes.Index(trimmed, []byte("-----END PGP "))
	if firstEndIdx < 0 {
		return nil, errors.New("malformed ASCII armor (missing END marker)")
	}
	afterEnd := trimmed[firstEndIdx:]
	if nl := bytes.IndexByte(afterEnd, '\n'); nl >= 0 {
		if len(bytes.TrimSpace(afterEnd[nl+1:])) > 0 {
			return nil, errors.New("OpenPGP message must contain a single armored block")
		}
	}

	block, err := armor.Decode(bytes.NewReader(trimmed))
	if err != nil {
		return nil, fmt.Errorf("failed to decode armored OpenPGP message: %w", err)
	}
	if block.Type != openpgp.MessageType {
		return nil, fmt.Errorf("unexpected armor block type %q (expected %q)", block.Type, openpgp.MessageType)
	}

	raw, err := io.ReadAll(io.LimitReader(block.Body, int64(maxSize)+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read armored OpenPGP message: %w", err)
	}
	if len(raw) == 0 {
		return nil, errors.New("empty armored OpenPGP message")
	}
	if len(raw) > maxSize {
		return nil, fmt.Errorf("%w: decoded ciphertext exceeds maximum size of %d bytes", ErrMessageTooLarge, maxSize)
	}

	return raw, nil
}

// parseOuterMessage scans the outer OpenPGP packet headers with a strict
// packet-count bound, collecting PKESK packets and returning the raw byte slice
// starting at the integrity-protected encrypted data packet (SEIPDv1/SEIPDv2 or
// AEADEncrypted). Unencrypted and MDC-less messages are rejected.
func parseOuterMessage(raw []byte) ([]*packet.EncryptedKey, []byte, error) {
	r := bytes.NewReader(raw)
	pkesks := make([]*packet.EncryptedKey, 0, 4)
	packetCount := 0

	for {
		pktOffset := len(raw) - r.Len()
		p, err := packet.Read(r)
		if errors.Is(err, io.EOF) {
			return nil, nil, errors.New("OpenPGP message has no encrypted data packet")
		}

		packetCount++
		if packetCount > MaxMessageHeaderPackets {
			return nil, nil, fmt.Errorf("OpenPGP message exceeds maximum header packet count (%d)", MaxMessageHeaderPackets)
		}

		if err != nil {
			var unknownErr pgperrors.UnknownPacketTypeError
			var unsupportedErr pgperrors.UnsupportedError
			if errors.As(err, &unknownErr) || errors.As(err, &unsupportedErr) {
				continue
			}

			return nil, nil, fmt.Errorf("malformed OpenPGP packet: %w", err)
		}

		switch pkt := p.(type) {
		case *packet.EncryptedKey:
			pkesks = append(pkesks, pkt)
		case *packet.SymmetricallyEncrypted:
			if !pkt.IntegrityProtected {
				return nil, nil, ErrUnauthenticatedMessage
			}

			return pkesks, raw[pktOffset:], nil
		case *packet.AEADEncrypted:
			return pkesks, raw[pktOffset:], nil
		case *packet.LiteralData, *packet.Compressed, *packet.OnePassSignature:
			return nil, nil, fmt.Errorf("%w: message is not encrypted", ErrUnauthenticatedMessage)
		}
	}
}

func openEDP(edpBytes []byte, cipherFunc packet.CipherFunction, sessionKey []byte) (io.ReadCloser, error) {
	p, err := packet.Read(bytes.NewReader(edpBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to read encrypted data packet: %w", err)
	}

	switch pkt := p.(type) {
	case *packet.SymmetricallyEncrypted:
		if !pkt.IntegrityProtected {
			return nil, ErrUnauthenticatedMessage
		}

		return pkt.Decrypt(cipherFunc, sessionKey)
	case *packet.AEADEncrypted:
		return pkt.Decrypt(cipherFunc, sessionKey)
	default:
		return nil, fmt.Errorf("unexpected packet type %T where encrypted data was expected", p)
	}
}

type privateKeyCandidate struct {
	entity  *openpgp.Entity
	privKey *packet.PrivateKey
	pkesk   *packet.EncryptedKey
}

func (o *OpenPGP) decryptSession(ctx context.Context, pkesks []*packet.EncryptedKey, edpBytes []byte) (io.ReadCloser, error) {
	provider := o.effectiveKeyProvider(ctx)
	extDecrypter := o.effectiveExternalDecrypter(ctx)
	prompter := o.effectivePassphrasePrompter(ctx)

	secEntities, secErr := o.loadSecretEntities(ctx)
	if secErr != nil && extDecrypter == nil {
		return nil, fmt.Errorf("failed to load secret keys: %w", secErr)
	}
	if secErr != nil {
		debug.Log("openpgp: secret key load failed (%s); trying external decrypter", secErr)
	}

	// Overlay any already-unlocked local secring entities when using desktop fallback.
	if provider == nil && len(secEntities) > 0 {
		secEntities = o.overlayUnlockedEntities(secEntities)
	}

	var lastErr error
	if len(secEntities) > 0 {
		decrypted, err := o.trySoftwareKeys(ctx, secEntities, pkesks, edpBytes, prompter, provider == nil)
		if decrypted != nil {
			return decrypted, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	if extDecrypter != nil {
		decrypted, err := o.tryExternalDecrypter(ctx, extDecrypter, pkesks, edpBytes)
		if decrypted != nil {
			return decrypted, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	if lastErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoDecryptionKey, lastErr)
	}

	return nil, ErrNoDecryptionKey
}

func (o *OpenPGP) overlayUnlockedEntities(secEntities openpgp.EntityList) openpgp.EntityList {
	o.mu.RLock()
	defer o.mu.RUnlock()

	if len(o.unlockedSecs) == 0 {
		return secEntities
	}

	res := make(openpgp.EntityList, len(secEntities))
	for i, e := range secEntities {
		if unlocked, ok := o.unlockedSecs[entityFingerprint(e)]; ok && unlocked != nil {
			res[i] = unlocked

			continue
		}
		res[i] = e
	}

	return res
}

func (o *OpenPGP) trySoftwareKeys(
	ctx context.Context,
	secEntities openpgp.EntityList,
	pkesks []*packet.EncryptedKey,
	edpBytes []byte,
	prompter PassphrasePrompter,
	cacheUnlocked bool,
) (io.ReadCloser, error) {
	cfg := &packet.Config{
		Rand: rand.Reader,
		Time: o.now,
	}

	candidates := collectPrivateKeyCandidates(secEntities, pkesks)
	var lastErr error

	// Pass 1: try already-unlocked private keys first (no passphrase prompt).
	for _, c := range candidates {
		if c.privKey == nil || c.privKey.Dummy() || c.privKey.Encrypted || c.privKey.PrivateKey == nil {
			continue
		}
		decrypted, err := tryDecryptPKESKWithKey(c.pkesk, c.privKey, edpBytes, cfg)
		if decrypted != nil {
			return decrypted, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	// Pass 2: unlock encrypted private keys via PassphrasePrompter.
	if prompter == nil {
		return nil, lastErr
	}

	promptedKeys := make(map[string]bool)
	for _, c := range candidates {
		if c.privKey == nil || c.privKey.Dummy() || !c.privKey.Encrypted {
			continue
		}

		subFP := publicKeyFingerprint(&c.privKey.PublicKey)
		if promptedKeys[subFP] {
			continue
		}
		promptedKeys[subFP] = true

		if err := unlockPrivateKeyWithPrompter(ctx, c.entity, c.privKey, prompter); err != nil {
			lastErr = err

			continue
		}

		if cacheUnlocked {
			o.mu.Lock()
			o.unlockedSecs[entityFingerprint(c.entity)] = c.entity
			o.mu.Unlock()
		}

		decrypted, err := tryDecryptPKESKWithKey(c.pkesk, c.privKey, edpBytes, cfg)
		if decrypted != nil {
			return decrypted, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	return nil, lastErr
}

func collectPrivateKeyCandidates(secEntities openpgp.EntityList, pkesks []*packet.EncryptedKey) []privateKeyCandidate {
	candidates := make([]privateKeyCandidate, 0, len(pkesks))
	for _, pkesk := range pkesks {
		anon := isAnonymousPKESK(pkesk)
		for _, e := range secEntities {
			if e == nil {
				continue
			}
			for _, sk := range e.Subkeys {
				if sk.PrivateKey == nil {
					continue
				}
				if pkeskMatchesPrivateKey(pkesk, sk.PrivateKey, anon) {
					candidates = append(candidates, privateKeyCandidate{
						entity:  e,
						privKey: sk.PrivateKey,
						pkesk:   pkesk,
					})
				}
			}
			if e.PrivateKey != nil && pkeskMatchesPrivateKey(pkesk, e.PrivateKey, anon) {
				candidates = append(candidates, privateKeyCandidate{
					entity:  e,
					privKey: e.PrivateKey,
					pkesk:   pkesk,
				})
			}
		}
	}

	return candidates
}

func isAnonymousPKESK(pkesk *packet.EncryptedKey) bool {
	if pkesk == nil {
		return false
	}
	if pkesk.Version == 6 {
		return len(pkesk.KeyFingerprint) == 0 && pkesk.KeyId == 0
	}

	return pkesk.KeyId == 0
}

func pkeskMatchesPrivateKey(pkesk *packet.EncryptedKey, priv *packet.PrivateKey, anon bool) bool {
	if pkesk == nil || priv == nil {
		return false
	}
	if pkesk.Algo != priv.PubKeyAlgo {
		return false
	}
	if anon {
		return priv.PubKeyAlgo.CanEncrypt()
	}
	if pkesk.Version == 6 && len(pkesk.KeyFingerprint) > 0 {
		return bytes.Equal(pkesk.KeyFingerprint, priv.Fingerprint)
	}

	return pkesk.KeyId == priv.KeyId
}

func unlockPrivateKeyWithPrompter(ctx context.Context, entity *openpgp.Entity, priv *packet.PrivateKey, prompter PassphrasePrompter) error {
	desc := formatKeyPromptDesc(entity, priv)
	pw, err := prompter(ctx, desc)
	if err != nil {
		return fmt.Errorf("passphrase prompt failed: %w", err)
	}
	defer zeroBytes(pw)

	if err := priv.Decrypt(pw); err != nil {
		return fmt.Errorf("failed to unlock OpenPGP private key: %w", err)
	}

	return nil
}

func formatKeyPromptDesc(entity *openpgp.Entity, priv *packet.PrivateKey) string {
	fp := entityFingerprint(entity)
	if fp == "" && priv != nil {
		fp = publicKeyFingerprint(&priv.PublicKey)
	}
	if entity != nil {
		for _, ident := range entity.Identities {
			if ident != nil && ident.UserId != nil && ident.UserId.Id != "" {
				return fmt.Sprintf("%s (%s)", out.Untrusted(ident.UserId.Id), fp)
			}
		}
	}

	return fp
}

func tryDecryptPKESKWithKey(pkesk *packet.EncryptedKey, priv *packet.PrivateKey, edpBytes []byte, cfg *packet.Config) (io.ReadCloser, error) {
	origCipher := pkesk.CipherFunc
	defer func() {
		zeroBytes(pkesk.Key)
		pkesk.Key = nil
		pkesk.CipherFunc = origCipher
	}()

	if err := pkesk.Decrypt(priv, cfg); err != nil {
		return nil, err
	}

	decrypted, err := openEDP(edpBytes, pkesk.CipherFunc, pkesk.Key)
	if err != nil {
		return nil, err
	}

	return decrypted, nil
}

func (o *OpenPGP) tryExternalDecrypter(ctx context.Context, ext ExternalDecrypter, pkesks []*packet.EncryptedKey, edpBytes []byte) (io.ReadCloser, error) {
	var lastErr error
	for _, pkesk := range pkesks {
		var rawPkt bytes.Buffer
		if err := pkesk.Serialize(&rawPkt); err != nil {
			lastErr = fmt.Errorf("failed to serialize PKESK for external decrypter: %w", err)

			continue
		}

		req := SessionKeyRequest{
			Version:        pkesk.Version,
			KeyID:          pkesk.KeyId,
			KeyFingerprint: slices.Clone(pkesk.KeyFingerprint),
			Algorithm:      pkesk.Algo,
			RawPacket:      rawPkt.Bytes(),
		}

		decrypted, err := invokeExternalDecrypter(ctx, ext, req, edpBytes)
		if decrypted != nil {
			return decrypted, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	return nil, lastErr
}

func invokeExternalDecrypter(ctx context.Context, ext ExternalDecrypter, req SessionKeyRequest, edpBytes []byte) (io.ReadCloser, error) {
	res, err := ext.DecryptSessionKey(ctx, req)
	if err != nil {
		return nil, err
	}
	if res == nil || len(res.Key) == 0 {
		return nil, errors.New("external decrypter returned empty session key")
	}
	defer zeroBytes(res.Key)

	return openEDP(edpBytes, res.CipherFunc, res.Key)
}

func readAndVerifyInnerPlaintext(decrypted io.ReadCloser, maxOut int) ([]byte, error) {
	innerPR := packet.NewReader(decrypted)
	maxDecompressed := int64(maxOut) + maxInnerFramingOverhead

	var (
		plaintext   []byte
		foundLit    bool
		innerCount  int
		compDepth   int
		closeCalled bool
	)

	closeDecrypted := func() error {
		if closeCalled {
			return nil
		}
		closeCalled = true

		return decrypted.Close()
	}

	for {
		p, err := innerPR.Next()
		if err != nil {
			_ = closeDecrypted()
			if errors.Is(err, pgperrors.ErrMessageTooLarge) {
				return nil, ErrMessageTooLarge
			}

			return nil, fmt.Errorf("failed to parse decrypted OpenPGP payload: %w", err)
		}

		innerCount++
		if innerCount > MaxInnerPackets {
			_ = closeDecrypted()

			return nil, fmt.Errorf("decrypted OpenPGP payload exceeds maximum packet count (%d)", MaxInnerPackets)
		}

		switch pkt := p.(type) {
		case *packet.Compressed:
			compDepth++
			if compDepth > MaxCompressionDepth {
				_ = closeDecrypted()

				return nil, fmt.Errorf("OpenPGP message exceeds maximum compression nesting depth (%d)", MaxCompressionDepth)
			}
			limit := maxDecompressed
			if err := innerPR.Push(pkt.LimitedBodyReader(&limit)); err != nil {
				_ = closeDecrypted()

				return nil, fmt.Errorf("failed to decompress OpenPGP payload: %w", err)
			}
		case *packet.OnePassSignature, *packet.Marker, *packet.Padding:
			continue
		case *packet.LiteralData:
			buf, readErr := io.ReadAll(io.LimitReader(pkt.Body, int64(maxOut)+1))
			if readErr != nil {
				zeroBytes(buf)
				_ = closeDecrypted()
				if errors.Is(readErr, pgperrors.ErrMessageTooLarge) {
					return nil, ErrMessageTooLarge
				}

				return nil, fmt.Errorf("failed to read decrypted literal data: %w", readErr)
			}
			if len(buf) > maxOut {
				zeroBytes(buf)
				_ = closeDecrypted()

				return nil, fmt.Errorf("%w: plaintext exceeds maximum size of %d bytes", ErrMessageTooLarge, maxOut)
			}
			plaintext = buf
			foundLit = true
		default:
			_ = closeDecrypted()

			return nil, fmt.Errorf("unexpected inner OpenPGP packet %T", pkt)
		}

		if foundLit {
			break
		}
	}

	// Drain any remaining inner packets (e.g. a trailing Signature packet) up to
	// a strict bound so AEAD/MDC final tag verification sees the full stream.
	drained, drainErr := io.CopyN(io.Discard, decrypted, maxTrailingInnerBytes+1)
	if drainErr != nil && !errors.Is(drainErr, io.EOF) {
		zeroBytes(plaintext)
		_ = closeDecrypted()
		if errors.Is(drainErr, pgperrors.ErrMessageTooLarge) {
			return nil, ErrMessageTooLarge
		}

		return nil, fmt.Errorf("failed to drain decrypted OpenPGP stream: %w", drainErr)
	}
	if drained > maxTrailingInnerBytes {
		zeroBytes(plaintext)
		_ = closeDecrypted()

		return nil, fmt.Errorf("%w: excessive trailing data inside encrypted OpenPGP packet", ErrMessageTooLarge)
	}

	// Mandatory integrity check: validates MDC (SEIPDv1) or final AEAD tag
	// (SEIPDv2 / AEADEncrypted) before returning plaintext.
	if err := closeDecrypted(); err != nil {
		zeroBytes(plaintext)

		return nil, fmt.Errorf("OpenPGP integrity verification failed: %w", err)
	}

	return plaintext, nil
}
