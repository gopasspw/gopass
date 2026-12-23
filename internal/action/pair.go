package action

import (
	"bytes"
	"context"
	"crypto"
	stded25519 "crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"filippo.io/age"
	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	pgpecdh "github.com/ProtonMail/go-crypto/openpgp/ecdh"
	pgped25519 "github.com/ProtonMail/go-crypto/openpgp/ed25519"
	"github.com/ProtonMail/go-crypto/openpgp/eddsa"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	pgpx25519 "github.com/ProtonMail/go-crypto/openpgp/x25519"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/pair"
	"github.com/gopasspw/gopass/pkg/qrcon"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const (
	pairPublicKeyDir       = ".public-keys"
	pairMaxKnownHostsBytes = 2 * 1024 * 1024
)

type pairConfigGetter interface {
	ConfigGet(ctx context.Context, key string) (string, error)
}

type pairPublicKeyImporter interface {
	ImportPublicKey(ctx context.Context, buf []byte) error
}

type pairPublicKeyVerifier interface {
	VerifyPublicKey(ctx context.Context, recipient string, key []byte) (string, []string, error)
}

type pairMountTarget struct {
	alias         string
	sub           *leaf.Store
	cryptoBackend string
	remoteURL     string
}

type ephemeralKeys struct {
	ageRecipient string
	agePriv      []byte
	agePQ        bool

	pgpFP   string
	pgpPub  []byte
	pgpPriv []byte

	sshPub  string
	sshPriv []byte
}

func (k *ephemeralKeys) zero() {
	if k == nil {
		return
	}
	clear(k.agePriv)
	k.agePriv = nil
	clear(k.pgpPriv)
	k.pgpPriv = nil
	clear(k.sshPriv)
	k.sshPriv = nil
}

// Pair implements the offline one-way QR/file mobile pairing command in either
// Mode A (default: desktop-provisioned ephemeral keys sealed under a one-time
// scrypt passphrase) or Mode B (--request: device-generated keys with a keyless
// response sealed strictly to the device's age X25519 public key).
func (s *pairHandler) Pair(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	if cmd.Args().Len() > 0 {
		return exit.Error(exit.Usage, nil, "unexpected positional arguments; use flags (see '%s pair --help')", s.Name)
	}

	ttl, err := parsePairTTL(cmd.String("ttl"))
	if err != nil {
		return exit.Error(exit.Usage, err, "invalid --ttl: %s", err)
	}

	reqInput := strings.TrimSpace(cmd.String("request"))
	if reqInput != "" {
		if cmd.Bool("ssh") {
			return exit.Error(exit.Usage, nil, "--ssh cannot be used with --request (Mode B uses device-generated keys only)")
		}

		return s.pairModeB(ctx, cmd, reqInput, ttl)
	}

	return s.pairModeA(ctx, cmd, ttl)
}

func (s *pairHandler) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}

	return time.Now().UTC()
}

func parsePairTTL(raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return pair.DefaultTTL, nil
	}

	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("failed to parse duration %q: %w", out.Untrusted(raw), err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration must be positive")
	}
	if d > pair.MaxTTL {
		return 0, fmt.Errorf("duration %s exceeds maximum %s", d, pair.MaxTTL)
	}

	return d, nil
}

// pairModeA runs Mode A (default): generates fresh, dedicated, revocable
// ephemeral mobile keypairs in RAM only, adds them as recipients after
// explicit confirmation, seals ProvisionBundle under a one-time passphrase,
// emits QR frame(s) or a 0600 file, and zeroes all key material on exit.
func (s *pairHandler) pairModeA(ctx context.Context, cmd *cli.Command, ttl time.Duration) error {
	errCtx := out.ToStderr(ctx)

	deviceName, err := s.resolveDeviceName(ctx, cmd.String("device"))
	if err != nil {
		return err
	}

	targets, err := s.resolveAndValidateMounts(ctx, cmd.String("mounts"))
	if err != nil {
		return err
	}

	usePQ, legacyMatched, err := resolvePairAgeKeyMode(ctx, targets)
	if err != nil {
		return err
	}

	needPGP := anyOpenPGPMount(targets)
	wantSSH, err := s.resolveWantSSH(ctx, cmd, targets)
	if err != nil {
		return err
	}

	keys, err := s.generateEphemeralKeys(deviceName, usePQ, needPGP, wantSSH)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to generate ephemeral mobile keys: %s", err)
	}
	defer keys.zero()

	readOnly := cmd.Bool("readonly")
	outFile := cmd.String("out")
	noQR := cmd.Bool("no-qr")

	s.printModeASummary(errCtx, deviceName, keys, targets, readOnly, legacyMatched)

	ok, err := s.confirmExplicit(ctx, fmt.Sprintf("Add these dedicated mobile recipient key(s) for %q to the %d selected mount(s)?", out.Untrusted(deviceName), len(targets)))
	if err != nil {
		return exit.Error(exit.Aborted, err, "pairing aborted: %s", err)
	}
	if !ok {
		return exit.Error(exit.Aborted, nil, "pairing aborted by user")
	}

	passphrase, err := s.promptTransferPassphrase(ctx)
	if err != nil {
		return err
	}
	defer clear(passphrase)

	mountConfigs, err := s.applyAndCollectMounts(ctx, targets, keys.ageRecipient, keys.pgpFP, keys.pgpPub, readOnly)
	if err != nil {
		return err
	}

	if keys.sshPub != "" {
		if err := s.guideSSHDeployKeyAuthorization(ctx, errCtx, keys.sshPub, targets, readOnly, outFile, noQR); err != nil {
			return err
		}
	}

	now := s.now()
	bundle := &pair.ProvisionBundle{
		Version:           pair.ProvisionBundleVersion,
		DeviceName:        deviceName,
		CreatedAt:         now,
		ExpiresAt:         now.Add(ttl),
		AgeIdentity:       append([]byte(nil), keys.agePriv...),
		OpenPGPPrivateKey: append([]byte(nil), keys.pgpPriv...),
		SSHPrivateKey:     append([]byte(nil), keys.sshPriv...),
		Mounts:            mountConfigs,
	}
	defer bundle.Zero()

	opts := []pair.Option{pair.WithNow(s.now)}
	if s.scryptWorkFactor > 0 {
		opts = append(opts, pair.WithScryptWorkFactor(s.scryptWorkFactor))
	}

	sealed, err := pair.SealProvisionBundle(bundle, passphrase, opts...)
	if err != nil {
		return exit.Error(exit.Encrypt, err, "failed to seal pairing bundle: %s", err)
	}

	if err := s.emitSealedPayload(ctx, sealed, outFile, noQR); err != nil {
		return err
	}

	printPairPostEmitHints(errCtx, keys.sshPub, readOnly)

	return nil
}

// pairModeB runs Mode B (--request): parses a device-generated PairRequest URI
// or file, displays sanitized device metadata and public keys, explicitly
// confirms adding the device's public key(s) to selected mounts, seals a
// keyless PairResponse strictly to the device's age X25519 recipient, and
// emits QR frame(s) or a 0600 file.
func (s *pairHandler) pairModeB(ctx context.Context, cmd *cli.Command, reqInput string, ttl time.Duration) error {
	errCtx := out.ToStderr(ctx)

	req, err := s.loadPairRequest(reqInput)
	if err != nil {
		return exit.Error(exit.Usage, err, "invalid pairing request: %s", err)
	}

	targets, err := s.resolveAndValidateMounts(ctx, cmd.String("mounts"))
	if err != nil {
		return err
	}

	if err := validateModeBAgeCompatibility(ctx, targets, req.AgeRecipient); err != nil {
		return err
	}

	var verifiedPGPPub []byte
	var verifiedPGPFP string
	var verifiedPGPNames []string
	if anyOpenPGPMount(targets) {
		verifiedPGPFP, verifiedPGPPub, verifiedPGPNames, err = verifyModeBOpenPGPKey(ctx, targets, req)
		if err != nil {
			return exit.Error(exit.Recipients, err, "invalid OpenPGP key in pairing request: %s", err)
		}
	}

	readOnly := cmd.Bool("readonly")
	outFile := cmd.String("out")
	noQR := cmd.Bool("no-qr")

	s.printModeBSummary(errCtx, req, verifiedPGPFP, verifiedPGPNames, targets, readOnly)

	ok, err := s.confirmExplicit(ctx, fmt.Sprintf("Authorize device %q and add its public key(s) as recipients to the %d selected mount(s)?", out.Untrusted(req.DeviceName), len(targets)))
	if err != nil {
		return exit.Error(exit.Aborted, err, "pairing aborted: %s", err)
	}
	if !ok {
		return exit.Error(exit.Aborted, nil, "pairing aborted by user")
	}

	mountConfigs, err := s.applyAndCollectMounts(ctx, targets, req.AgeRecipient, verifiedPGPFP, verifiedPGPPub, readOnly)
	if err != nil {
		return err
	}

	sshPub := ""
	if req.SSHPubKey != "" && len(sshMountTargets(targets)) > 0 {
		sshPub = req.SSHPubKey
		if err := s.guideSSHDeployKeyAuthorization(ctx, errCtx, sshPub, targets, readOnly, outFile, noQR); err != nil {
			return err
		}
	}

	now := s.now()
	resp := &pair.PairResponse{
		Version:   pair.PairResponseVersion,
		Nonce:     append([]byte(nil), req.Nonce...),
		CreatedAt: now,
		ExpiresAt: now.Add(ttl),
		Mounts:    mountConfigs,
	}
	defer resp.Zero()

	sealed, err := pair.SealPairResponse(req, resp, pair.WithNow(s.now))
	if err != nil {
		return exit.Error(exit.Encrypt, err, "failed to seal pairing response: %s", err)
	}

	if err := s.emitSealedPayload(ctx, sealed, outFile, noQR); err != nil {
		return err
	}

	printPairPostEmitHints(errCtx, sshPub, readOnly)

	return nil
}

func (s *pairHandler) resolveDeviceName(ctx context.Context, flagVal string) (string, error) {
	name := strings.TrimSpace(flagVal)
	if name == "" {
		if !ctxutil.IsInteractive(ctx) {
			return "", exit.Error(exit.Usage, nil, "--device is required in non-interactive mode")
		}
		askStr := s.askStringFn
		if askStr == nil {
			askStr = termio.AskForString
		}
		var err error
		name, err = askStr(ctxutil.WithAlwaysYes(ctx, false), "Device name (e.g. Pixel 9)", "mobile")
		if err != nil {
			return "", exit.Error(exit.Aborted, err, "failed to read device name: %s", err)
		}
		name = strings.TrimSpace(name)
	}

	if err := pair.ValidateDeviceName(name); err != nil {
		return "", exit.Error(exit.Usage, err, "invalid device name: %s", err)
	}

	return name, nil
}

func (s *pairHandler) resolveWantSSH(ctx context.Context, cmd *cli.Command, targets []pairMountTarget) (bool, error) {
	errCtx := out.ToStderr(ctx)
	hasSSH := len(sshMountTargets(targets)) > 0

	if cmd.IsSet("ssh") {
		want := cmd.Bool("ssh")
		if !want && hasSSH {
			out.Warningf(errCtx, "Skipping SSH deploy key generation for SSH remote(s); the mobile app will require an SSH private key to be provided on the device to clone those remotes.")
		}

		return want, nil
	}
	if !ctxutil.IsInteractive(ctx) || !hasSSH {
		return false, nil
	}

	askBool := s.askBoolFn
	if askBool == nil {
		askBool = termio.AskForBool
	}
	want, err := askBool(ctxutil.WithAlwaysYes(ctx, false), "Generate a dedicated ephemeral Ed25519 SSH deploy key for SSH Git remotes?", true)
	if err != nil {
		return false, exit.Error(exit.Aborted, err, "pairing aborted: %s", err)
	}
	if !want {
		out.Warningf(errCtx, "Skipping SSH deploy key generation for SSH remote(s); the mobile app will require an SSH private key to be provided on the device to clone those remotes.")
	}

	return want, nil
}

func (s *pairHandler) resolveAndValidateMounts(ctx context.Context, mountsCSV string) ([]pairMountTarget, error) {
	aliases, err := s.selectMountAliases(ctx, mountsCSV)
	if err != nil {
		return nil, err
	}

	targets := make([]pairMountTarget, 0, len(aliases))
	for _, alias := range aliases {
		target, err := s.validateMountTarget(ctx, alias)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}

	return targets, nil
}

func (s *pairHandler) selectMountAliases(ctx context.Context, mountsCSV string) ([]string, error) {
	raw := strings.TrimSpace(mountsCSV)
	if raw == "" {
		subMounts := s.Store.MountPoints()
		if len(subMounts) == 0 || !ctxutil.IsInteractive(ctx) {
			return []string{""}, nil
		}

		errCtx := out.ToStderr(ctx)
		out.Printf(errCtx, "Available mounts:")
		out.Printf(errCtx, "  - root")
		for _, mp := range subMounts {
			out.Printf(errCtx, "  - %s", out.Untrusted(mp))
		}

		askStr := s.askStringFn
		if askStr == nil {
			askStr = termio.AskForString
		}
		var err error
		raw, err = askStr(ctxutil.WithAlwaysYes(ctx, false), "Mounts to share (comma-separated; use 'root' for root store)", "root")
		if err != nil {
			return nil, exit.Error(exit.Aborted, err, "failed to read mount selection: %s", err)
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			raw = "root"
		}
	}

	parts := strings.Split(raw, ",")
	if len(parts) > pair.MaxMounts {
		return nil, exit.Error(exit.Usage, nil, "too many mounts selected (%d > %d)", len(parts), pair.MaxMounts)
	}

	seen := make(map[string]struct{}, len(parts))
	aliases := make([]string, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			return nil, exit.Error(exit.Usage, nil, "empty mount entry in --mounts %q", out.Untrusted(raw))
		}

		alias := token
		if strings.EqualFold(token, "root") || strings.EqualFold(token, "<root>") {
			alias = ""
		}

		if err := pair.ValidateMountAlias(alias); err != nil {
			return nil, exit.Error(exit.Usage, err, "invalid mount alias %q: %s", out.Untrusted(token), err)
		}
		if _, dup := seen[alias]; dup {
			return nil, exit.Error(exit.Usage, nil, "duplicate mount %q in --mounts", out.Untrusted(pairMountLabel(alias)))
		}
		seen[alias] = struct{}{}
		aliases = append(aliases, alias)
	}

	return aliases, nil
}

func (s *pairHandler) validateMountTarget(ctx context.Context, alias string) (pairMountTarget, error) {
	label := pairMountLabel(alias)

	sub, err := s.Store.GetSubStore(alias)
	if err != nil || sub == nil {
		return pairMountTarget{}, exit.Error(exit.NotFound, err, "mount %q not found", out.Untrusted(label))
	}

	// Honor core.readonly monotonically (TB-1): pairing adds a new recipient and
	// re-encrypts the store, so read-only mounts MUST fail closed.
	if config.UserOrStoreBool(config.WithMount(ctx, alias), "core.readonly") {
		return pairMountTarget{}, exit.Error(exit.Recipients, nil, "mount %q is read-only (core.readonly is enabled); refusing to modify recipients", out.Untrusted(label))
	}

	if sub.Crypto() == nil {
		return pairMountTarget{}, exit.Error(exit.Recipients, nil, "mount %q has no crypto backend initialized", out.Untrusted(label))
	}

	cryptoName := normalizePairCryptoName(sub.Crypto().Name())
	if err := pair.ValidateCryptoBackend(cryptoName); err != nil {
		return pairMountTarget{}, exit.Error(exit.Unsupported, err, "mount %q uses unsupported crypto backend %q (only age and gpg/openpgp are supported)", out.Untrusted(label), out.Untrusted(sub.Crypto().Name()))
	}

	remoteURL, err := mountRemoteURL(ctx, sub)
	if err != nil {
		return pairMountTarget{}, exit.Error(exit.Git, err, "mount %q has no valid Git remote configured for pairing: %s", out.Untrusted(label), err)
	}
	if err := pair.ValidateRemoteURL(remoteURL); err != nil {
		return pairMountTarget{}, exit.Error(exit.Git, err, "mount %q remote URL %q is not allowed for mobile pairing: %s", out.Untrusted(label), out.Untrusted(remoteURL), err)
	}

	if err := sub.CheckRecipients(ctx); err != nil {
		return pairMountTarget{}, exit.Error(exit.Recipients, err, "mount %q has invalid recipients: %s", out.Untrusted(label), err)
	}

	return pairMountTarget{
		alias:         alias,
		sub:           sub,
		cryptoBackend: cryptoName,
		remoteURL:     remoteURL,
	}, nil
}

func normalizePairCryptoName(name string) string {
	switch name {
	case "gpgcli":
		return "gpg"
	default:
		return name
	}
}

func mountRemoteURL(ctx context.Context, sub *leaf.Store) (string, error) {
	if sub == nil || sub.Storage() == nil {
		return "", fmt.Errorf("storage backend not initialized")
	}

	getter, ok := sub.Storage().(pairConfigGetter)
	if !ok {
		return "", fmt.Errorf("storage backend %q does not expose Git remotes", sub.Storage().Name())
	}

	rawURL, err := getter.ConfigGet(ctx, "remote.origin.url")
	if err != nil {
		return "", err
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", fmt.Errorf("remote.origin.url is empty (configure an https:// or SSH remote first)")
	}

	return rawURL, nil
}

func anyOpenPGPMount(targets []pairMountTarget) bool {
	for _, t := range targets {
		if t.cryptoBackend == "gpg" || t.cryptoBackend == "openpgp" {
			return true
		}
	}

	return false
}

// resolvePairAgeKeyMode inspects existing recipients across all selected age
// mounts to pick a compatible ephemeral age key type. Because filippo.io/age
// forbids mixing post-quantum (age1pq1...) and classical (age1..., ssh-*,
// hardware plugin) recipients in the same file:
//   - All-PQ age mounts, empty mounts, or OpenPGP-only selections default to
//     post-quantum hybrid MLKEM768-X25519 (usePQ=true).
//   - All-classical age mounts auto-match classical X25519 (usePQ=false,
//     legacyMatched=true) so legacy stores keep working until migrated.
//   - Mixed PQ + classical selections fail closed upfront with migration advice.
func resolvePairAgeKeyMode(ctx context.Context, targets []pairMountTarget) (bool, bool, error) {
	var pqMounts, classicalMounts []string

	for _, t := range targets {
		if t.cryptoBackend != "age" || t.sub == nil {
			continue
		}
		hasPQ, hasClassical := classifyAgeRecipients(t.sub.AllRecipients(ctx).IDs())
		label := pairMountLabel(t.alias)
		if hasPQ && hasClassical {
			return false, false, exit.Error(exit.Recipients, nil,
				"mount %q already mixes post-quantum and classical age recipients; migrate it to post-quantum with 'gopass recipients migrate-pqc --store %s'",
				out.Untrusted(label), out.Untrusted(t.alias))
		}
		if hasPQ {
			pqMounts = append(pqMounts, label)
		}
		if hasClassical {
			classicalMounts = append(classicalMounts, label)
		}
	}

	if len(pqMounts) > 0 && len(classicalMounts) > 0 {
		return false, false, exit.Error(exit.Recipients, nil,
			"selected age mounts mix post-quantum (%s) and classical (%s) recipients, which age cannot combine in one pairing key; pair them separately or migrate classical stores with 'gopass recipients migrate-pqc'",
			out.Untrusted(strings.Join(pqMounts, ", ")),
			out.Untrusted(strings.Join(classicalMounts, ", ")),
		)
	}

	if len(classicalMounts) > 0 {
		return false, true, nil
	}

	return true, false, nil
}

// validateModeBAgeCompatibility ensures reqAgeRecipient (post-quantum vs
// classical) is compatible with every selected age mount before any recipient
// mutation occurs.
func validateModeBAgeCompatibility(ctx context.Context, targets []pairMountTarget, reqAgeRecipient string) error {
	reqIsPQ := pair.IsPostQuantumAgeRecipient(reqAgeRecipient)

	for _, t := range targets {
		if t.cryptoBackend != "age" || t.sub == nil {
			continue
		}
		hasPQ, hasClassical := classifyAgeRecipients(t.sub.AllRecipients(ctx).IDs())
		label := pairMountLabel(t.alias)
		if hasPQ && !reqIsPQ {
			return exit.Error(exit.Recipients, nil,
				"mount %q uses post-quantum age recipients (age1pq1...), but the pairing request provides a classical X25519 key; generate a post-quantum pairing request on the mobile device",
				out.Untrusted(label),
			)
		}
		if hasClassical && reqIsPQ {
			return exit.Error(exit.Recipients, nil,
				"mount %q uses classical age recipients, which cannot be mixed with the device's post-quantum key (age1pq1...); migrate this store with 'gopass recipients migrate-pqc' or generate a legacy X25519 pairing request on the mobile device",
				out.Untrusted(label),
			)
		}
	}

	return nil
}

func classifyAgeRecipients(ids []string) (bool, bool) {
	var hasPQ, hasClassical bool
	for _, r := range ids {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		if pair.IsPostQuantumAgeRecipient(trimmed) {
			hasPQ = true
		} else {
			hasClassical = true
		}
	}

	return hasPQ, hasClassical
}

// generateEphemeralKeys creates dedicated, revocable mobile keypairs in RAM
// only. Desktop primary private keys are NEVER read or exported.
func (s *pairHandler) generateEphemeralKeys(deviceName string, usePQ, needPGP, wantSSH bool) (*ephemeralKeys, error) {
	keys := &ephemeralKeys{agePQ: usePQ}
	if usePQ {
		ageID, err := age.GenerateHybridIdentity()
		if err != nil {
			return nil, fmt.Errorf("failed to generate ephemeral post-quantum age identity: %w", err)
		}
		keys.ageRecipient = ageID.Recipient().String()
		keys.agePriv = []byte(ageID.String())
	} else {
		ageID, err := age.GenerateX25519Identity()
		if err != nil {
			return nil, fmt.Errorf("failed to generate ephemeral age X25519 key: %w", err)
		}
		keys.ageRecipient = ageID.Recipient().String()
		keys.agePriv = []byte(ageID.String())
	}

	if needPGP {
		fp, pub, priv, err := generateEphemeralOpenPGP(deviceName, s.now)
		if err != nil {
			keys.zero()

			return nil, err
		}
		keys.pgpFP = fp
		keys.pgpPub = pub
		keys.pgpPriv = priv
	}

	if wantSSH {
		sshPub, sshPriv, err := generateEphemeralSSH(deviceName)
		if err != nil {
			keys.zero()

			return nil, err
		}
		keys.sshPub = sshPub
		keys.sshPriv = sshPriv
	}

	return keys, nil
}

// generateEphemeralOpenPGP generates a fresh Curve25519 (EdDSA primary + ECDH
// Curve25519 encryption subkey) OpenPGP keypair strictly in RAM.
func generateEphemeralOpenPGP(deviceName string, nowFn func() time.Time) (string, []byte, []byte, error) {
	comment := sanitizeOpenPGPComment(deviceName)
	cfg := &packet.Config{
		Algorithm:              packet.PubKeyAlgoEdDSA,
		Curve:                  packet.Curve25519,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		Time:                   nowFn,
	}

	entity, err := openpgp.NewEntity("gopass mobile", comment, "gopass-mobile@local", cfg)
	if err != nil {
		return "", nil, nil, fmt.Errorf("failed to generate ephemeral Curve25519 OpenPGP key: %w", err)
	}
	defer zeroOpenPGPEntity(entity)

	fp := strings.ToUpper(fmt.Sprintf("%x", entity.PrimaryKey.Fingerprint))

	var pubBuf bytes.Buffer
	pubW, err := armor.Encode(&pubBuf, openpgp.PublicKeyType, nil)
	if err != nil {
		return "", nil, nil, fmt.Errorf("failed to armor ephemeral OpenPGP public key: %w", err)
	}
	if err := entity.Serialize(pubW); err != nil {
		_ = pubW.Close()

		return "", nil, nil, fmt.Errorf("failed to serialize ephemeral OpenPGP public key: %w", err)
	}
	if err := pubW.Close(); err != nil {
		return "", nil, nil, fmt.Errorf("failed to close ephemeral OpenPGP public key armor: %w", err)
	}

	var privBuf bytes.Buffer
	privW, err := armor.Encode(&privBuf, openpgp.PrivateKeyType, nil)
	if err != nil {
		return "", nil, nil, fmt.Errorf("failed to armor ephemeral OpenPGP private key: %w", err)
	}
	if err := entity.SerializePrivateWithoutSigning(privW, cfg); err != nil {
		_ = privW.Close()
		clear(privBuf.Bytes())

		return "", nil, nil, fmt.Errorf("failed to serialize ephemeral OpenPGP private key: %w", err)
	}
	if err := privW.Close(); err != nil {
		clear(privBuf.Bytes())

		return "", nil, nil, fmt.Errorf("failed to close ephemeral OpenPGP private key armor: %w", err)
	}

	return fp, pubBuf.Bytes(), privBuf.Bytes(), nil
}

func sanitizeOpenPGPComment(deviceName string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		switch r {
		case '(', ')', '<', '>':
			return -1
		}

		return r
	}, strings.TrimSpace(deviceName))
	if cleaned == "" {
		return "device"
	}

	return cleaned
}

func zeroOpenPGPEntity(e *openpgp.Entity) {
	if e == nil {
		return
	}
	zeroOpenPGPPrivateKey(e.PrivateKey)
	for i := range e.Subkeys {
		zeroOpenPGPPrivateKey(e.Subkeys[i].PrivateKey)
	}
}

func zeroOpenPGPPrivateKey(pk *packet.PrivateKey) {
	if pk == nil || pk.PrivateKey == nil {
		return
	}
	switch k := pk.PrivateKey.(type) {
	case *pgpecdh.PrivateKey:
		clear(k.D)
	case *eddsa.PrivateKey:
		clear(k.D)
	case *pgpx25519.PrivateKey:
		clear(k.Secret)
	case *pgped25519.PrivateKey:
		clear(k.Key)
	}
	pk.PrivateKey = nil
}

// generateEphemeralSSH creates a fresh Ed25519 SSH deploy keypair in RAM.
func generateEphemeralSSH(deviceName string) (string, []byte, error) {
	pub, priv, err := stded25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, fmt.Errorf("failed to generate ephemeral Ed25519 SSH key: %w", err)
	}
	defer clear(priv)

	comment := "gopass-pair-" + sanitizeOpenPGPComment(deviceName)
	pemBlock, err := gossh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", nil, fmt.Errorf("failed to marshal ephemeral SSH private key: %w", err)
	}
	defer clear(pemBlock.Bytes)

	privPEM := pem.EncodeToMemory(pemBlock)
	if len(privPEM) == 0 {
		return "", nil, fmt.Errorf("failed to encode ephemeral SSH private key PEM")
	}

	sshPub, err := gossh.NewPublicKey(pub)
	if err != nil {
		clear(privPEM)

		return "", nil, fmt.Errorf("failed to derive SSH public key: %w", err)
	}

	pubLine := strings.TrimSpace(string(gossh.MarshalAuthorizedKey(sshPub))) + " " + comment

	return pubLine, privPEM, nil
}

// confirmExplicit always prompts the user interactively with default=false and
// strips AlwaysYes so --yes can NEVER bypass recipient or key confirmations.
func (s *pairHandler) confirmExplicit(ctx context.Context, prompt string) (bool, error) {
	if !ctxutil.IsInteractive(ctx) {
		return false, nil
	}

	confirmCtx := ctxutil.WithAlwaysYes(ctx, false)
	askBool := s.askBoolFn
	if askBool == nil {
		askBool = termio.AskForBool
	}

	return askBool(confirmCtx, prompt, false)
}

func (s *pairHandler) promptTransferPassphrase(ctx context.Context) ([]byte, error) {
	passCtx := ctxutil.WithAlwaysYes(ctx, false)
	if !ctxutil.IsInteractive(passCtx) && !termio.HasPassPromptFunc(passCtx) {
		return nil, exit.Error(exit.Aborted, nil, "interactive terminal required to enter one-time transfer passphrase")
	}

	pw, err := termio.AskForPassword(passCtx, "one-time transfer passphrase", true)
	if err != nil {
		return nil, exit.Error(exit.Aborted, err, "failed to read transfer passphrase: %s", err)
	}
	if pw == "" {
		return nil, exit.Error(exit.Usage, pair.ErrEmptyPassphrase, "one-time transfer passphrase must not be empty")
	}

	return []byte(pw), nil
}

func (s *pairHandler) loadPairRequest(input string) (*pair.PairRequest, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil, fmt.Errorf("empty --request value")
	}

	if strings.HasPrefix(trimmed, pair.PairRequestURIScheme) {
		return pair.ParsePairRequest([]byte(trimmed), pair.WithNow(s.now))
	}

	fi, err := os.Lstat(trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to stat request file %q: %w", out.Untrusted(trimmed), err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("request file %q must be a regular file (symlinks and directories are refused)", out.Untrusted(trimmed))
	}

	fh, err := os.Open(trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to open request file %q: %w", out.Untrusted(trimmed), err)
	}
	defer func() {
		_ = fh.Close()
	}()

	raw, err := io.ReadAll(io.LimitReader(fh, pair.MaxRequestURILen+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read request file %q: %w", out.Untrusted(trimmed), err)
	}
	if len(raw) > pair.MaxRequestURILen {
		return nil, fmt.Errorf("%w: request file exceeds %d bytes", pair.ErrPayloadTooLarge, pair.MaxRequestURILen)
	}

	return pair.ParsePairRequest(raw, pair.WithNow(s.now))
}

func verifyModeBOpenPGPKey(ctx context.Context, targets []pairMountTarget, req *pair.PairRequest) (string, []byte, []string, error) {
	if req.OpenPGPFingerprint == "" || req.OpenPGPPubKeyB64 == "" {
		return "", nil, nil, fmt.Errorf("selected OpenPGP/GPG mount(s) require openpgp_fingerprint and openpgp_pubkey_b64 in the pairing request")
	}

	pubBytes, err := base64.StdEncoding.DecodeString(req.OpenPGPPubKeyB64)
	if err != nil || len(pubBytes) == 0 {
		return "", nil, nil, fmt.Errorf("failed to decode openpgp_pubkey_b64")
	}

	for _, t := range targets {
		if t.cryptoBackend != "gpg" && t.cryptoBackend != "openpgp" {
			continue
		}

		if verifier, ok := t.sub.Crypto().(pairPublicKeyVerifier); ok {
			fp, names, err := verifier.VerifyPublicKey(ctx, req.OpenPGPFingerprint, pubBytes)
			if err != nil {
				return "", nil, nil, err
			}
			if !strings.EqualFold(fp, req.OpenPGPFingerprint) {
				return "", nil, nil, fmt.Errorf("public key fingerprint %s does not match requested %s", fp, out.Untrusted(req.OpenPGPFingerprint))
			}

			return strings.ToUpper(fp), pubBytes, names, nil
		}

		fp, err := t.sub.Crypto().GetFingerprint(ctx, pubBytes)
		if err != nil {
			return "", nil, nil, fmt.Errorf("failed to inspect OpenPGP public key: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(fp), req.OpenPGPFingerprint) {
			return "", nil, nil, fmt.Errorf("public key fingerprint %s does not match requested %s", out.Untrusted(fp), out.Untrusted(req.OpenPGPFingerprint))
		}
		names, _ := t.sub.Crypto().ReadNamesFromKey(ctx, pubBytes)

		return strings.ToUpper(strings.TrimSpace(fp)), pubBytes, names, nil
	}

	return "", nil, nil, fmt.Errorf("no OpenPGP mount found to verify key")
}

func (s *pairHandler) applyAndCollectMounts(ctx context.Context, targets []pairMountTarget, ageRecipient, pgpFP string, pgpPub []byte, readOnly bool) ([]pair.MountConfig, error) {
	errCtx := out.ToStderr(ctx)
	mounts := make([]pair.MountConfig, 0, len(targets))

	for _, t := range targets {
		if err := s.authorizeMountRecipient(errCtx, t, ageRecipient, pgpFP, pgpPub); err != nil {
			return nil, err
		}

		pins, err := collectMountPins(ctx, t.sub)
		if err != nil {
			return nil, exit.Error(exit.Recipients, err, "failed to collect recipient pins for mount %q: %s", out.Untrusted(pairMountLabel(t.alias)), err)
		}

		sshFPs := s.collectSSHHostFingerprints(t.remoteURL)
		pubKeys := collectMountPublicKeys(ctx, t.sub, pgpFP, pgpPub)

		mounts = append(mounts, pair.MountConfig{
			Alias:               t.alias,
			CryptoBackend:       t.cryptoBackend,
			RemoteURL:           t.remoteURL,
			SSHHostFingerprints: sshFPs,
			RecipientPins:       pins,
			ReadOnly:            readOnly,
			PublicKeys:          pubKeys,
		})
	}

	return mounts, nil
}

func (s *pairHandler) authorizeMountRecipient(errCtx context.Context, t pairMountTarget, ageRecipient, pgpFP string, pgpPub []byte) error {
	label := pairMountLabel(t.alias)

	var targetRecipient string
	switch t.cryptoBackend {
	case "age":
		targetRecipient = ageRecipient
	case "gpg", "openpgp":
		if pgpFP == "" || len(pgpPub) == 0 {
			return exit.Error(exit.Recipients, nil, "missing OpenPGP public key for mount %q", out.Untrusted(label))
		}
		if importer, ok := t.sub.Crypto().(pairPublicKeyImporter); ok {
			if err := importer.ImportPublicKey(errCtx, pgpPub); err != nil {
				return exit.Error(exit.Recipients, err, "failed to import mobile OpenPGP public key for mount %q: %s", out.Untrusted(label), err)
			}
		}
		targetRecipient = pgpFP
	default:
		return exit.Error(exit.Unsupported, nil, "unsupported crypto backend %q for mount %q", out.Untrusted(t.cryptoBackend), out.Untrusted(label))
	}

	// Skip redundant re-encryption if this exact canonical device recipient is
	// already listed on the mount (e.g. re-pairing in Mode B).
	if slices.Contains(t.sub.Recipients(errCtx), targetRecipient) {
		out.Printf(errCtx, "Recipient %s is already authorized on mount %q.", out.Untrusted(targetRecipient), out.Untrusted(label))

		return nil
	}

	if err := t.sub.AddRecipient(errCtx, targetRecipient); err != nil {
		return exit.Error(exit.Recipients, err, "failed to add recipient %s to mount %q: %s", out.Untrusted(targetRecipient), out.Untrusted(label), err)
	}

	return nil
}

func collectMountPins(ctx context.Context, sub *leaf.Store) (map[string]string, error) {
	statuses, err := sub.RecipientPinStatuses(ctx)
	if err != nil {
		return nil, err
	}

	pins := make(map[string]string, len(statuses))
	for _, st := range statuses {
		if len(pins) >= pair.MaxPinsPerMount {
			break
		}
		idPath := filepath.ToSlash(st.IDFile)
		if st.NewHash != "" {
			pins[idPath] = st.NewHash
		}
	}

	return pins, nil
}

func collectMountPublicKeys(ctx context.Context, sub *leaf.Store, mobilePGPFP string, mobilePGPPub []byte) map[string][]byte {
	if sub == nil || sub.Crypto() == nil || !sub.Crypto().NeedsPublicKeyImport() {
		return nil
	}

	pks := make(map[string][]byte)
	files, err := sub.Storage().List(ctx, "")
	if err == nil {
		for _, f := range files {
			if len(pks) >= pair.MaxPublicKeysPerMount {
				break
			}
			slashed := filepath.ToSlash(f)
			if filepath.Dir(slashed) != pairPublicKeyDir {
				continue
			}
			name := filepath.Base(slashed)
			if !isValidPairPublicKeyFilename(name) {
				continue
			}
			blob, err := sub.Storage().Get(ctx, f)
			if err != nil || len(blob) == 0 || len(blob) > pair.MaxPublicKeyBlobBytes {
				continue
			}
			pks[name] = blob
		}
	}

	if mobilePGPFP != "" && len(mobilePGPPub) > 0 && len(mobilePGPPub) <= pair.MaxPublicKeyBlobBytes {
		if _, exists := pks[mobilePGPFP]; !exists && len(pks) < pair.MaxPublicKeysPerMount && isValidPairPublicKeyFilename(mobilePGPFP) {
			pks[mobilePGPFP] = append([]byte(nil), mobilePGPPub...)
		}
	}

	if len(pks) == 0 {
		return nil
	}

	return pks
}

func isValidPairPublicKeyFilename(name string) bool {
	if name == "" || len(name) > 256 || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}

	return true
}

func (s *pairHandler) printModeASummary(errCtx context.Context, deviceName string, keys *ephemeralKeys, targets []pairMountTarget, readOnly, legacyMatched bool) {
	out.Printf(errCtx, "Pairing Mode A (ephemeral device keys in RAM):")
	out.Printf(errCtx, "  Device:       %s", out.Untrusted(deviceName))
	if keys.agePQ {
		out.Printf(errCtx, "  Age pubkey:   %s (post-quantum hybrid MLKEM768-X25519)", out.Untrusted(pair.FormatAgeRecipientShort(keys.ageRecipient)))
	} else {
		out.Printf(errCtx, "  Age pubkey:   %s (classical X25519)", out.Untrusted(pair.FormatAgeRecipientShort(keys.ageRecipient)))
		if legacyMatched {
			out.Notice(errCtx, "Using classical X25519 key to match existing store recipients. Migrate to post-quantum age keys with 'gopass recipients migrate-pqc'.")
		}
	}
	if keys.pgpFP != "" {
		out.Printf(errCtx, "  OpenPGP key:  %s (Curve25519)", out.Untrusted(keys.pgpFP))
	}
	if keys.sshPub != "" {
		out.Printf(errCtx, "  SSH deploy:   Ed25519 (generated in RAM)")
	}
	printSelectedMounts(errCtx, targets, readOnly)
}

func (s *pairHandler) printModeBSummary(errCtx context.Context, req *pair.PairRequest, pgpFP string, pgpNames []string, targets []pairMountTarget, readOnly bool) {
	out.Printf(errCtx, "Pairing Mode B (device-generated keys, keyless response):")
	out.Printf(errCtx, "  Device:       %s", out.Untrusted(req.DeviceName))
	if pair.IsPostQuantumAgeRecipient(req.AgeRecipient) {
		out.Printf(errCtx, "  Age pubkey:   %s (post-quantum hybrid MLKEM768-X25519)", out.Untrusted(pair.FormatAgeRecipientShort(req.AgeRecipient)))
	} else {
		out.Printf(errCtx, "  Age pubkey:   %s (classical X25519)", out.Untrusted(pair.FormatAgeRecipientShort(req.AgeRecipient)))
	}
	if pgpFP != "" {
		if len(pgpNames) > 0 {
			cleanNames := make([]string, 0, len(pgpNames))
			for _, n := range pgpNames {
				cleanNames = append(cleanNames, out.Untrusted(n).String())
			}
			out.Printf(errCtx, "  OpenPGP key:  %s (%s)", out.Untrusted(pgpFP), strings.Join(cleanNames, ", "))
		} else {
			out.Printf(errCtx, "  OpenPGP key:  %s", out.Untrusted(pgpFP))
		}
	} else if req.OpenPGPFingerprint != "" {
		out.Printf(errCtx, "  OpenPGP key:  %s (not used by selected mounts)", out.Untrusted(req.OpenPGPFingerprint))
	}
	if req.SSHPubKey != "" {
		out.Printf(errCtx, "  SSH pubkey:   %s", out.Truncated{V: out.Untrusted(req.SSHPubKey), N: 80})
	}
	printSelectedMounts(errCtx, targets, readOnly)
}

func printSelectedMounts(errCtx context.Context, targets []pairMountTarget, readOnly bool) {
	out.Printf(errCtx, "  Read-only:    %t", readOnly)
	out.Printf(errCtx, "  Mounts (%d):", len(targets))
	for _, t := range targets {
		out.Printf(errCtx, "    - %s (crypto: %s, remote: %s)", out.Untrusted(pairMountLabel(t.alias)), out.Untrusted(t.cryptoBackend), out.Untrusted(t.remoteURL))
	}
}

func sshMountTargets(targets []pairMountTarget) []pairMountTarget {
	var sshTargets []pairMountTarget
	for _, t := range targets {
		if isSSHRemoteURL(t.remoteURL) {
			sshTargets = append(sshTargets, t)
		}
	}

	return sshTargets
}

func sshDeployAccessLabel(readOnly bool) string {
	if readOnly {
		return "read-only"
	}

	return "read/write"
}

// guideSSHDeployKeyAuthorization displays the SSH deploy public key along with
// the affected SSH remote(s) and required access level so the user can register
// it on their Git host before cloning on the mobile device. In an interactive
// terminal rendering QR frames, it pauses for Enter before sealing so the
// pairing TTL starts fresh and the key does not scroll away unseen.
func (s *pairHandler) guideSSHDeployKeyAuthorization(ctx, errCtx context.Context, sshPub string, targets []pairMountTarget, readOnly bool, outFile string, noQR bool) error {
	access := sshDeployAccessLabel(readOnly)
	sshTargets := sshMountTargets(targets)

	out.Printf(errCtx, "\nAction required: authorize the mobile SSH deploy key (%s access)", access)
	if len(sshTargets) > 0 {
		out.Printf(errCtx, "  SSH remote(s):")
		for _, t := range sshTargets {
			out.Printf(errCtx, "    - %s: %s", out.Untrusted(pairMountLabel(t.alias)), out.Untrusted(t.remoteURL))
		}
	}
	out.Printf(errCtx, "  Add this public key as a %s deploy key on your Git host (GitHub/GitLab/Gitea/Forgejo) or to ~/.ssh/authorized_keys on your SSH server(s) before cloning on the mobile device:", access)
	out.Printf(errCtx, "\n  %s\n", out.Untrusted(sshPub))

	if ctxutil.IsInteractive(ctx) && ctxutil.IsTerminal(ctx) && strings.TrimSpace(outFile) == "" && !noQR {
		askStr := s.askStringFn
		if askStr == nil {
			askStr = termio.AskForString
		}
		if _, err := askStr(ctxutil.WithAlwaysYes(ctx, false), "Press Enter to continue and display the pairing QR code...", ""); err != nil {
			return exit.Error(exit.Aborted, err, "pairing aborted: %s", err)
		}
	}

	return nil
}

func printPairPostEmitHints(errCtx context.Context, sshPub string, readOnly bool) {
	if sshPub != "" {
		out.Printf(errCtx, "\nReminder: ensure this SSH deploy key (%s access) is authorized on your Git host before cloning:", sshDeployAccessLabel(readOnly))
		out.Printf(errCtx, "  %s", out.Untrusted(sshPub))
	}
	out.Printf(errCtx, "Hint: run 'gopass sync' if your mounts did not auto-push recipient updates.")
}

func (s *pairHandler) emitSealedPayload(ctx context.Context, sealed []byte, outFile string, noQR bool) error {
	errCtx := out.ToStderr(ctx)
	stdoutW, _ := out.Writer(ctx)

	if strings.TrimSpace(outFile) != "" {
		targetPath := strings.TrimSpace(outFile)
		if err := fsutil.WritePrivateFile(targetPath, sealed); err != nil {
			return exit.Error(exit.IO, err, "failed to write pairing file %q: %s", out.Untrusted(targetPath), err)
		}
		out.OKf(errCtx, "Wrote sealed pairing payload (%d bytes, mode 0600) to %s", len(sealed), out.Untrusted(targetPath))

		return nil
	}

	frames, dense, err := splitPairFramesAdaptive(sealed)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to frame pairing payload for QR output (try --out <file.age>): %s", err)
	}
	if dense {
		out.Warningf(errCtx, "Pairing payload is large (%d bytes); using denser QR frames. Consider --out <file.age> if scanning is difficult.", len(sealed))
	}

	if noQR {
		out.Printf(errCtx, "Emitting %d raw GP1 pairing frame(s):", len(frames))
		for _, frame := range frames {
			fmt.Fprintln(stdoutW, frame)
		}

		return nil
	}

	return s.renderQRFrames(ctx, errCtx, stdoutW, frames)
}

func splitPairFramesAdaptive(sealed []byte) ([]string, bool, error) {
	frames, err := pair.SplitFrames(sealed, pair.DefaultMaxFrameChars)
	if err == nil {
		return frames, false, nil
	}
	if !errors.Is(err, pair.ErrTooManyFrames) {
		return nil, false, err
	}

	encodedLen := len(pair.EncodeBase45(sealed))
	needed := (encodedLen + pair.MaxFrames - 1) / pair.MaxFrames
	// Round up to the next multiple of 3 Base45 characters.
	needed = ((needed + 2) / 3) * 3
	if needed < pair.DefaultMaxFrameChars {
		needed = pair.DefaultMaxFrameChars
	}
	if needed > pair.MaxFrameChars {
		return nil, false, err
	}

	frames, err = pair.SplitFrames(sealed, needed)

	return frames, true, err
}

func (s *pairHandler) renderQRFrames(ctx, errCtx context.Context, stdoutW io.Writer, frames []string) error {
	interactiveStep := len(frames) > 1 && ctxutil.IsInteractive(ctx) && ctxutil.IsTerminal(ctx)

	for i, frame := range frames {
		qr, err := qrcon.CompactQRCode(frame)
		if err != nil {
			return exit.Error(exit.Unknown, err, "failed to render QR frame %d/%d: %s", i+1, len(frames), err)
		}

		out.Printf(errCtx, "\nPairing QR Frame %d/%d:", i+1, len(frames))
		fmt.Fprint(stdoutW, qr)

		if interactiveStep && i+1 < len(frames) {
			askStr := s.askStringFn
			if askStr == nil {
				askStr = termio.AskForString
			}
			ans, err := askStr(ctxutil.WithAlwaysYes(ctx, false), "Press Enter for next QR frame (or 'q' to finish)", "")
			if err != nil {
				return exit.Error(exit.Aborted, err, "pairing display interrupted: %s", err)
			}
			if strings.EqualFold(strings.TrimSpace(ans), "q") {
				break
			}
		}
	}

	return nil
}

func pairMountLabel(alias string) string {
	if alias == "" {
		return "<root>"
	}

	return alias
}

func isSSHRemoteURL(rawURL string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") {
		return false
	}

	return strings.HasPrefix(lower, "ssh://") || (!strings.Contains(rawURL, "://") && strings.Contains(rawURL, ":"))
}

func defaultKnownHostsFiles() []string {
	files := make([]string, 0, 3)
	if cfgDir := appdir.UserConfig(); cfgDir != "" {
		files = append(files, filepath.Join(cfgDir, "ssh_known_hosts"))
	}
	if envKH := strings.TrimSpace(os.Getenv("SSH_KNOWN_HOSTS")); envKH != "" {
		files = append(files, envKH)
	}
	if home := appdir.UserHome(); home != "" {
		files = append(files, filepath.Join(home, ".ssh", "known_hosts"))
	}

	return files
}

// collectSSHHostFingerprints extracts canonical OpenSSH SHA-256 host-key
// fingerprints matching the host of an SSH remoteURL from local known_hosts
// files. Non-SSH remotes return nil.
func (s *pairHandler) collectSSHHostFingerprints(remoteURL string) []string {
	hostPort, ok := sshHostPortFromRemoteURL(remoteURL)
	if !ok {
		return nil
	}

	filesFn := s.knownHostsFilesFn
	if filesFn == nil {
		filesFn = defaultKnownHostsFiles
	}

	seen := make(map[string]struct{})
	var fps []string

	for _, path := range filesFn() {
		if path == "" || len(fps) >= pair.MaxFingerprintsPerMount {
			continue
		}
		for _, fp := range fingerprintsFromKnownHostsFile(path, hostPort) {
			if _, dup := seen[fp]; dup {
				continue
			}
			seen[fp] = struct{}{}
			fps = append(fps, fp)
			if len(fps) >= pair.MaxFingerprintsPerMount {
				break
			}
		}
	}

	return fps
}

func sshHostPortFromRemoteURL(remoteURL string) (string, bool) {
	if !isSSHRemoteURL(remoteURL) {
		return "", false
	}

	if strings.Contains(remoteURL, "://") {
		u, err := url.Parse(remoteURL)
		if err != nil || u.Hostname() == "" {
			return "", false
		}
		port := u.Port()
		if port == "" {
			port = "22"
		}

		return net.JoinHostPort(u.Hostname(), port), true
	}

	left, _, ok := strings.Cut(remoteURL, ":")
	if !ok {
		return "", false
	}
	host := left
	if _, after, hasAt := strings.Cut(left, "@"); hasAt {
		host = after
	}
	if host == "" {
		return "", false
	}

	return net.JoinHostPort(host, "22"), true
}

func fingerprintsFromKnownHostsFile(path, hostPort string) []string {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}

	cb, err := knownhosts.New(path)
	if err != nil {
		debug.Log("pair: skipping unreadable known_hosts %q: %s", path, err)

		return nil
	}

	fh, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() {
		_ = fh.Close()
	}()

	data, err := io.ReadAll(io.LimitReader(fh, pairMaxKnownHostsBytes))
	if err != nil {
		return nil
	}

	var fps []string
	rest := data
	for len(rest) > 0 {
		marker, _, pubKey, _, next, parseErr := gossh.ParseKnownHosts(rest)
		if parseErr != nil {
			// Skip malformed or comment lines by advancing past the next newline.
			if idx := bytes.IndexByte(rest, '\n'); idx >= 0 {
				rest = rest[idx+1:]

				continue
			}

			break
		}
		rest = next
		if marker != "" || pubKey == nil {
			continue
		}
		if cb(hostPort, &net.TCPAddr{}, pubKey) == nil {
			fps = append(fps, gossh.FingerprintSHA256(pubKey))
		}
	}

	return fps
}
