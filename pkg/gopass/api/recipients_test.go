package api_test

import (
	"bytes"
	"crypto"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	goopenpgp "github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestPGPEntity(t *testing.T, name, email string, createdAt time.Time, lifetimeSecs uint32) *goopenpgp.Entity {
	t.Helper()

	cfg := &packet.Config{
		Algorithm:              packet.PubKeyAlgoEdDSA,
		Curve:                  packet.Curve25519,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		KeyLifetimeSecs:        lifetimeSecs,
		Time:                   func() time.Time { return createdAt },
	}
	e, err := goopenpgp.NewEntity(name, "", email, cfg)
	require.NoError(t, err)

	return e
}

func pgpFingerprint(e *goopenpgp.Entity) string {
	return strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint))
}

func writePGPPubring(t *testing.T, entities ...*goopenpgp.Entity) {
	t.Helper()

	dir := filepath.Join(appdir.UserConfig(), "openpgp")
	require.NoError(t, os.MkdirAll(dir, 0o700))

	var buf bytes.Buffer
	for _, e := range entities {
		require.NoError(t, e.Serialize(&buf))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pubring.gpg"), buf.Bytes(), 0o600))
}

func armorPGPPublic(t *testing.T, e *goopenpgp.Entity) []byte {
	t.Helper()

	var buf bytes.Buffer
	w, err := armor.Encode(&buf, goopenpgp.PublicKeyType, nil)
	require.NoError(t, err)
	require.NoError(t, e.Serialize(w))
	require.NoError(t, w.Close())

	return buf.Bytes()
}

type rawBytesSecret []byte

func (r rawBytesSecret) Bytes() []byte { return r }

func TestAPIRecipientsCRUDReadOnlyAndRawBytes(t *testing.T) {
	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_GPG_BACKEND", "openpgp")

	now := time.Now().UTC().Truncate(time.Second)
	alice := newTestPGPEntity(t, "Alice", "alice@example.com", now.Add(-time.Hour), 0)
	bob := newTestPGPEntity(t, "Bob", "bob@example.com", now.Add(-time.Hour), 0)
	aliceFP := pgpFingerprint(alice)
	bobFP := pgpFingerprint(bob)

	writePGPPubring(t, alice, bob)

	rootDir := filepath.Join(td, "root-pgp")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gpg-id"), []byte(aliceFP+"\n"), 0o600))

	// Add a subdirectory override with both recipients.
	subDir := filepath.Join(rootDir, "shared")
	require.NoError(t, os.MkdirAll(subDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, ".gpg-id"), []byte(aliceFP+"\n"+bobFP+"\n"), 0o600))

	// Read-only mount tightened by <mount>/config.
	roDir := filepath.Join(td, "ro-pgp")
	require.NoError(t, os.MkdirAll(roDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(roDir, ".gpg-id"), []byte(aliceFP+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(roDir, "config"), []byte("[core]\n\treadonly = true\n"), 0o600))

	// Unavailable mount pointing to a missing path.
	brokenDir := filepath.Join(td, "does-not-exist-pgp")

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "crypto.backend", "openpgp"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))
	require.NoError(t, cfg.SetMountPath("readonly", roDir))
	require.NoError(t, cfg.SetMountPath("broken", brokenDir))

	aliceProv := &testOpenPGPProvider{entities: goopenpgp.EntityList{alice}}
	bobProv := &testOpenPGPProvider{entities: goopenpgp.EntityList{bob}}

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: aliceProv,
	}))
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	// 1. Recipients lists root + subdir overrides cleanly as JSON-tagged DTOs.
	listRoot, err := gp.Recipients(ctx, "")
	require.NoError(t, err)
	assert.Empty(t, listRoot.Mount)
	assert.Equal(t, "gpg", listRoot.Crypto)
	assert.Equal(t, ".gpg-id", listRoot.IDFile)
	require.Len(t, listRoot.Recipients, 1)
	assert.Equal(t, aliceFP, listRoot.Recipients[0].ID)
	assert.True(t, listRoot.Recipients[0].KeyAvailable)
	require.Len(t, listRoot.Subdirs, 1)
	assert.Equal(t, "shared", listRoot.Subdirs[0].Dir)
	assert.Equal(t, "shared/.gpg-id", listRoot.Subdirs[0].IDFile)
	require.Len(t, listRoot.Subdirs[0].Recipients, 2)

	// "<root>" alias matches "".
	listRootAlias, err := gp.Recipients(ctx, "<root>")
	require.NoError(t, err)
	assert.Equal(t, listRoot, listRootAlias)

	rawJSON, err := json.Marshal(listRoot)
	require.NoError(t, err)
	assert.Contains(t, string(rawJSON), `"key_available":true`)
	assert.Contains(t, string(rawJSON), `"shared/.gpg-id"`)

	// 2. Invalid and unavailable mounts fail closed without falling through to root.
	for _, bad := range []string{"../escape", "-flag", "<ROOT>", "nonexistent", "broken"} {
		_, err = gp.Recipients(ctx, bad)
		require.Error(t, err, "Recipients(%q) must fail", bad)
		require.Error(t, gp.AddRecipient(ctx, bad, bobFP), "AddRecipient(%q) must fail", bad)
		require.Error(t, gp.RemoveRecipient(ctx, bad, aliceFP), "RemoveRecipient(%q) must fail", bad)
	}

	// 3. Invalid recipient IDs rejected.
	require.Error(t, gp.AddRecipient(ctx, "", ""))
	require.Error(t, gp.AddRecipient(ctx, "", "bad\nid"))
	require.Error(t, gp.RemoveRecipient(ctx, "", "   "))
	require.Error(t, gp.RemoveRecipient(ctx, "", "bad\x00id"))

	// 4. core.readonly blocks AddRecipient and RemoveRecipient.
	err = gp.AddRecipient(ctx, "readonly", bobFP)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	err = gp.RemoveRecipient(ctx, "readonly", aliceFP)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	// 5. Write a secret with non-standard raw bytes (trailing spaces, custom formatting, gopass:// ref).
	rawPayload := []byte("top-secret-pw  \n# custom comment\nref: gopass://other/entry\nraw-tail-without-newline")
	require.NoError(t, gp.Set(ctx, "preserve/raw", rawBytesSecret(rawPayload)))

	// Before AddRecipient, Bob cannot decrypt.
	gpBob, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: bobProv,
	}))
	require.NoError(t, err)
	defer func() { _ = gpBob.Close(ctx) }()

	_, err = gpBob.RawGet(ctx, "preserve/raw", "latest")
	require.Error(t, err, "Bob must not decrypt before being added as recipient")

	// 6. AddRecipient re-encrypts non-destructively (exact raw bytes preserved!).
	require.NoError(t, gp.AddRecipient(ctx, "", bobFP))

	gotAlice, err := gp.RawGet(ctx, "preserve/raw", "latest")
	require.NoError(t, err)
	assert.Equal(t, rawPayload, gotAlice, "AddRecipient re-encryption must preserve raw bytes verbatim")

	gotBob, err := gpBob.RawGet(ctx, "preserve/raw", "latest")
	require.NoError(t, err)
	assert.Equal(t, rawPayload, gotBob, "Bob must decrypt exact raw bytes after AddRecipient")

	// 7. RemoveRecipient revokes Bob and preserves exact raw bytes for Alice.
	require.NoError(t, gp.RemoveRecipient(ctx, "", bobFP))

	gotAliceAfter, err := gp.RawGet(ctx, "preserve/raw", "latest")
	require.NoError(t, err)
	assert.Equal(t, rawPayload, gotAliceAfter, "RemoveRecipient re-encryption must preserve raw bytes verbatim")

	_, err = gpBob.RawGet(ctx, "preserve/raw", "latest")
	require.Error(t, err, "Bob must not decrypt after RemoveRecipient")
}

func TestAPIDiagnoseRecipientsADRA13(t *testing.T) {
	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_GPG_BACKEND", "openpgp")

	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-2 * time.Hour)

	// Valid key with future expiry (1 year).
	validEntity := newTestPGPEntity(t, "Valid User", "valid@example.com", past, 365*24*3600)
	validFP := pgpFingerprint(validEntity)

	// Expired key (created 2h ago, lifetime 60s).
	expiredEntity := newTestPGPEntity(t, "Expired User", "expired@example.com", past, 60)
	expiredFP := pgpFingerprint(expiredEntity)

	// Revoked key.
	revokedEntity := newTestPGPEntity(t, "Revoked User", "revoked@example.com", past, 0)
	revokeCfg := &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}
	require.NoError(t, revokedEntity.RevokeKey(packet.KeyRetired, "retired", revokeCfg))
	revokedFP := pgpFingerprint(revokedEntity)

	// Sign-only (non-encrypting) key.
	signOnlyEntity := newTestPGPEntity(t, "SignOnly User", "signonly@example.com", past, 0)
	signOnlyEntity.Subkeys = nil
	signOnlyFP := pgpFingerprint(signOnlyEntity)

	// Ambiguous keys sharing the same email.
	ambig1 := newTestPGPEntity(t, "Ambig One", "ambig@example.com", past, 0)
	ambig2 := newTestPGPEntity(t, "Ambig Two", "ambig@example.com", past.Add(time.Second), 0)

	// Pubkey-only key (NOT in local pubring, only in .public-keys/).
	pubkeyOnlyEntity := newTestPGPEntity(t, "Pubkey Only", "pubkeyonly@example.com", past, 0)
	pubkeyOnlyFP := pgpFingerprint(pubkeyOnlyEntity)

	// Missing key (neither in pubring nor in .public-keys/).
	missingFP := "000000000000000000000000000000000000DEAD"

	// Write all local-keyring keys except pubkeyOnlyEntity and missingFP.
	writePGPPubring(t, validEntity, expiredEntity, revokedEntity, signOnlyEntity, ambig1, ambig2)

	rootDir := filepath.Join(td, "diag-root")
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".public-keys"), 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(rootDir, ".public-keys", pubkeyOnlyFP),
		armorPGPPublic(t, pubkeyOnlyEntity),
		0o600,
	))

	gpgIDContent := strings.Join([]string{
		validFP,
		"valid@example.com", // non-canonical
		expiredFP,
		revokedFP,
		signOnlyFP,
		"ambig@example.com", // ambiguous
		pubkeyOnlyFP,
		missingFP,
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gpg-id"), []byte(gpgIDContent), 0o600))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "crypto.backend", "openpgp"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))
	require.NoError(t, cfg.SetMountPath("broken", filepath.Join(td, "missing-mount")))

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: &testOpenPGPProvider{entities: goopenpgp.EntityList{validEntity}},
	}))
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	// Unavailable and invalid mounts return errors (no fallthrough).
	_, err = gp.DiagnoseRecipients(ctx, "broken")
	require.Error(t, err)
	_, err = gp.DiagnoseRecipients(ctx, "../evil")
	require.Error(t, err)

	diags, err := gp.DiagnoseRecipients(ctx, "<root>")
	require.NoError(t, err)

	// Index diagnostics by (recipient, code).
	byRecCode := make(map[string]api.RecipientDiagnostic)
	for _, d := range diags {
		byRecCode[d.Recipient+"|"+string(d.Code)] = d
	}

	okDiag, found := byRecCode[validFP+"|"+string(api.RecipientDiagOK)]
	require.True(t, found, "expected ok diagnostic for valid key; got %+v", diags)
	assert.Equal(t, api.RecipientDiagInfo, okDiag.Level)
	require.NotNil(t, okDiag.ExpiresAt)
	assert.True(t, okDiag.ExpiresAt.After(now))

	nonCanonDiag, found := byRecCode["valid@example.com|"+string(api.RecipientDiagNonCanonical)]
	require.True(t, found, "expected non_canonical diagnostic; got %+v", diags)
	assert.Equal(t, api.RecipientDiagWarning, nonCanonDiag.Level)

	expDiag, found := byRecCode[expiredFP+"|"+string(api.RecipientDiagExpired)]
	require.True(t, found, "expected expired diagnostic; got %+v", diags)
	assert.Equal(t, api.RecipientDiagError, expDiag.Level)
	require.NotNil(t, expDiag.ExpiresAt)
	assert.True(t, expDiag.ExpiresAt.Before(now))

	revDiag, found := byRecCode[revokedFP+"|"+string(api.RecipientDiagRevoked)]
	require.True(t, found, "expected revoked diagnostic; got %+v", diags)
	assert.Equal(t, api.RecipientDiagError, revDiag.Level)

	unusableDiag, found := byRecCode[signOnlyFP+"|"+string(api.RecipientDiagUnusable)]
	require.True(t, found, "expected unusable diagnostic for sign-only key; got %+v", diags)
	assert.Equal(t, api.RecipientDiagError, unusableDiag.Level)

	ambigDiag, found := byRecCode["ambig@example.com|"+string(api.RecipientDiagAmbiguous)]
	require.True(t, found, "expected ambiguous diagnostic; got %+v", diags)
	assert.Equal(t, api.RecipientDiagError, ambigDiag.Level)

	pubOnlyDiag, found := byRecCode[pubkeyOnlyFP+"|"+string(api.RecipientDiagPubkeyOnly)]
	require.True(t, found, "expected pubkey_only diagnostic; got %+v", diags)
	assert.Equal(t, api.RecipientDiagWarning, pubOnlyDiag.Level)

	missingDiag, found := byRecCode[missingFP+"|"+string(api.RecipientDiagMissing)]
	require.True(t, found, "expected missing diagnostic; got %+v", diags)
	assert.Equal(t, api.RecipientDiagError, missingDiag.Level)

	// Verify clean JSON serialization.
	rawJSON, err := json.Marshal(diags)
	require.NoError(t, err)
	assert.Contains(t, string(rawJSON), `"code":"expired"`)
	assert.Contains(t, string(rawJSON), `"code":"revoked"`)
	assert.Contains(t, string(rawJSON), `"code":"unusable"`)
	assert.Contains(t, string(rawJSON), `"code":"ambiguous"`)
	assert.Contains(t, string(rawJSON), `"code":"missing"`)
}

func TestAPIRecipientPinStatusesAndTOCTOUAck(t *testing.T) {
	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	rootDir := filepath.Join(td, "root")
	roDir := filepath.Join(td, "ro-team")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.MkdirAll(roDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(roDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(roDir, "config"), []byte("[core]\n\treadonly = true\n"), 0o600))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "recipients.check", "true"))
	require.NoError(t, cfg.SetMountPath("ro", roDir))
	require.NoError(t, cfg.SetMountPath("broken", filepath.Join(td, "missing")))

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.NewWithOptions(ctx)
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	// Initial TOFU pin on root and ro mount via Recipients.
	_, err = gp.Recipients(ctx, "")
	require.NoError(t, err)
	_, err = gp.Recipients(ctx, "ro")
	require.NoError(t, err)

	// Pin statuses report HasChanges=false right after TOFU.
	statuses, err := gp.RecipientPinStatuses(ctx, "")
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.False(t, statuses[0].HasChanges)
	assert.Equal(t, statuses[0].OldHash, statuses[0].NewHash)
	assert.True(t, strings.HasPrefix(statuses[0].NewHash, "v2:"))

	// Mutate root .plain-id out of band (simulating git pull from collaborator).
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n0xFEEDBEEF\n"), 0o600))

	// Recipients must fail closed with ErrInvalidRecipientPin (wrapping leaf.ErrInvalidHash).
	_, err = gp.Recipients(ctx, "")
	require.ErrorIs(t, err, api.ErrInvalidRecipientPin)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)

	// RecipientPinStatuses exposes the exact diff for UI review.
	reviewed, err := gp.RecipientPinStatuses(ctx, "")
	require.NoError(t, err)
	require.Len(t, reviewed, 1)
	assert.True(t, reviewed[0].HasChanges)
	assert.Equal(t, []string{"0xDEADBEEF"}, reviewed[0].OldIDs)
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, reviewed[0].NewIDs)

	// TOCTOU tamper 1: file modified while user was reviewing -> AckRecipients MUST reject!
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n0xATTACKER\n"), 0o600))
	err = gp.AckRecipients(ctx, "", reviewed...)
	require.ErrorIs(t, err, api.ErrInvalidRecipientPin)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)

	// Restore reviewed state, then TOCTOU tamper 2: new subdir ID file appears concurrently!
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n0xFEEDBEEF\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, "sneaky"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "sneaky", ".plain-id"), []byte("0xATTACKER\n"), 0o600))
	err = gp.AckRecipients(ctx, "", reviewed...)
	require.ErrorIs(t, err, api.ErrInvalidRecipientPin)

	// Remove sneaky subdir; re-review; cross-mount / malformed expected rejected.
	require.NoError(t, os.RemoveAll(filepath.Join(rootDir, "sneaky")))
	reviewed, err = gp.RecipientPinStatuses(ctx, "")
	require.NoError(t, err)
	require.Len(t, reviewed, 1)

	wrongMount := reviewed[0]
	wrongMount.Store = "ro"
	require.ErrorIs(t, gp.AckRecipients(ctx, "", wrongMount), api.ErrInvalidRecipientPin)
	require.ErrorIs(t, gp.AckRecipients(ctx, "", reviewed[0], reviewed[0]), api.ErrInvalidRecipientPin)

	emptyHash := reviewed[0]
	emptyHash.NewHash = ""
	require.ErrorIs(t, gp.AckRecipients(ctx, "", emptyHash), api.ErrInvalidRecipientPin)

	// Unavailable mount rejected.
	_, err = gp.RecipientPinStatuses(ctx, "broken")
	require.Error(t, err)
	require.Error(t, gp.AckRecipients(ctx, "broken"))

	// Valid TOCTOU-checked AckRecipients succeeds and unblocks Recipients + Set.
	require.NoError(t, gp.AckRecipients(ctx, "", reviewed...))

	recList, err := gp.Recipients(ctx, "")
	require.NoError(t, err)
	assert.Len(t, recList.Recipients, 2)

	sec := secrets.New()
	sec.SetPassword("after-ack")
	require.NoError(t, gp.Set(ctx, "acked-entry", sec))

	// AckRecipients MUST also work on a core.readonly mount (pins live in local user config).
	require.NoError(t, os.WriteFile(filepath.Join(roDir, ".plain-id"), []byte("0xDEADBEEF\n0xFEEDBEEF\n"), 0o600))
	roStatuses, err := gp.RecipientPinStatuses(ctx, "ro")
	require.NoError(t, err)
	require.Len(t, roStatuses, 1)
	assert.True(t, roStatuses[0].HasChanges)

	require.NoError(t, gp.AckRecipients(ctx, "ro", roStatuses...))
	roRecs, err := gp.Recipients(ctx, "ro")
	require.NoError(t, err)
	assert.Len(t, roRecs.Recipients, 2)
}
