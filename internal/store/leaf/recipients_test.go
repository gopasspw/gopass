package leaf

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	gpgcli "github.com/gopasspw/gopass/internal/backend/crypto/gpg/cli"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/backend/storage/gitfs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetRecipientsDefault(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	genRecs, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	assert.Equal(t, genRecs, s.Recipients(ctx))
	recs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)

	ids := recs.IDs()
	sort.Strings(ids)
	assert.Equal(t, genRecs, ids)
}

func TestGetRecipientsSubID(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	genRecs, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	recs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, genRecs, recs.IDs())

	err = os.WriteFile(filepath.Join(tempdir, "foo", "bar", s.crypto.IDFile()), []byte("john.doe\n"), 0o600)
	require.NoError(t, err)

	// New subdirectory ID file after initial root TOFU pin must fail closed until acked.
	_, err = s.GetRecipients(ctx, "foo/bar/baz")
	require.ErrorIs(t, err, ErrInvalidHash)

	require.NoError(t, s.AckRecipients(ctx))

	recs, err = s.GetRecipients(ctx, "foo/bar/baz")
	require.NoError(t, err)
	assert.Equal(t, []string{"john.doe"}, recs.IDs())
}

func TestSaveRecipients(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// remove recipients
	_ = os.Remove(filepath.Join(tempdir, s.crypto.IDFile()))

	rs := recipients.New()
	rs.Add("john.doe")

	require.NoError(t, s.saveRecipients(ctx, rs, "test-save-recipients"))
	require.Error(t, s.saveRecipients(ctx, nil, "test-save-recipients"))

	buf, err := s.storage.Get(ctx, s.idFile(ctx, ""))
	require.NoError(t, err)

	foundRecs := []string{}
	scanner := bufio.NewScanner(bytes.NewReader(buf))

	for scanner.Scan() {
		foundRecs = append(foundRecs, strings.TrimSpace(scanner.Text()))
	}

	sort.Strings(foundRecs)

	ids := rs.IDs()
	for i := range ids {
		if i >= len(foundRecs) {
			t.Errorf("Read too few recipients")

			break
		}

		if ids[i] != foundRecs[i] {
			t.Errorf("Mismatch at %d: %s vs %s", i, ids[i], foundRecs[i])
		}
	}
}

func TestAddRecipient(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	genRecs, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	newRecp := "A3683834"

	err = s.AddRecipient(ctx, newRecp)
	require.NoError(t, err)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, append(genRecs, newRecp), rs.IDs())

	err = s.SaveRecipients(ctx, false)
	require.NoError(t, err)
}

func TestRemoveRecipient(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	err = s.RemoveRecipient(ctx, "0xDEADBEEF")
	require.NoError(t, err)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, rs.IDs())
}

// TestRemoveRecipientScopedCleanup verifies that RemoveRecipient
// performs recipient-scoped key file cleanup: the removed recipient's
// .public-keys/ file is deleted, but other recipients' files remain.
func TestRemoveRecipientScopedCleanup(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "0xFEEDBEEF"}, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// Pre-populate .public-keys/ files for both recipients to simulate
	// exported keys.
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".public-keys", "0xDEADBEEF"), []byte("dead-key")))
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".public-keys", "0xFEEDBEEF"), []byte("feed-key")))

	// Remove 0xDEADBEEF — its .public-keys/ file should be deleted.
	err = s.RemoveRecipient(ctx, "0xDEADBEEF")
	require.NoError(t, err)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, rs.IDs())

	// 0xDEADBEEF's key file is gone.
	assert.False(t, s.storage.Exists(ctx, filepath.Join(".public-keys", "0xDEADBEEF")),
		"removed recipient's .public-keys/ file must be deleted")

	// 0xFEEDBEEF's key file is still there.
	assert.True(t, s.storage.Exists(ctx, filepath.Join(".public-keys", "0xFEEDBEEF")),
		"other recipients' .public-keys/ files must be preserved")
}

// TestRemoveRecipientPreservesOtherKeys verifies that removing a
// recipient with a legacy .gpg-keys/ file cleans up only the removed
// key's files and leaves unrelated keys untouched.
func TestRemoveRecipientPreservesOtherKeys(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "0xFEEDBEEF"}, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// Pre-populate both .public-keys/ and legacy .gpg-keys/ files.
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".public-keys", "0xDEADBEEF"), []byte("dead-pub")))
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".gpg-keys", "0xDEADBEEF"), []byte("dead-legacy")))
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".public-keys", "0xFEEDBEEF"), []byte("feed-pub")))
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".gpg-keys", "0xFEEDBEEF"), []byte("feed-legacy")))

	err = s.RemoveRecipient(ctx, "0xDEADBEEF")
	require.NoError(t, err)

	// All of 0xDEADBEEF's key files are gone.
	assert.False(t, s.storage.Exists(ctx, filepath.Join(".public-keys", "0xDEADBEEF")))
	assert.False(t, s.storage.Exists(ctx, filepath.Join(".gpg-keys", "0xDEADBEEF")))

	// All of 0xFEEDBEEF's key files remain.
	assert.True(t, s.storage.Exists(ctx, filepath.Join(".public-keys", "0xFEEDBEEF")))
	assert.True(t, s.storage.Exists(ctx, filepath.Join(".gpg-keys", "0xFEEDBEEF")))

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, rs.IDs())
}

func TestListRecipients(t *testing.T) {
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	genRecs, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	ctx, err = backend.WithCryptoBackendString(ctx, "plain")
	require.NoError(t, err)
	s, err := New(
		ctx,
		"",
		tempdir,
	)
	require.NoError(t, err)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, genRecs, rs.IDs())

	assert.Equal(t, "0xDEADBEEF", s.OurKeyID(ctx))
}

func TestCheckRecipients(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test setup not supported on Windows")
	}

	u := gptest.NewGUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = backend.WithCryptoBackend(ctx, backend.GPGCLI)

	ctx, _, _ = captureOutput(t, ctx)

	s, err := New(ctx, "", u.StoreDir(""))
	require.NoError(t, err)

	require.NoError(t, s.CheckRecipients(ctx))

	u.AddExpiredRecipient()
	require.Error(t, s.CheckRecipients(ctx))
}

// TestCanonicalizeRecipientHelper verifies that canonicalizeRecipient resolves
// raw identifiers to the form returned by the crypto backend, and falls back
// gracefully when no key is found.
func TestCanonicalizeRecipientHelper(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	for _, tc := range []struct {
		name string
		id   string
		want string
	}{
		// The plain backend matches IDs by suffix.
		{name: "suffix of one key", id: "DEADBEEF", want: "0xDEADBEEF"},
		{name: "suffix of the other key", id: "FEEDBEEF", want: "0xFEEDBEEF"},
		{name: "canonical ID", id: "0xDEADBEEF", want: "0xDEADBEEF"},
		{name: "no key and no key file", id: "unknown@example.com", want: "unknown@example.com"},
	} {
		got, _, err := s.canonicalizeRecipient(ctx, tc.id)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}
}

// TestAddRecipientCanonicalized verifies that AddRecipient stores the
// canonical form of the recipient ID, not the raw user-supplied input.
func TestAddRecipientCanonicalized(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	// Start with a store that only has a single canonical recipient.
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF"}, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// "FEEDBEEF" canonicalizes to "0xFEEDBEEF" via FindRecipients suffix match.
	err = s.AddRecipient(ctx, "FEEDBEEF")
	require.NoError(t, err)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)

	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, rs.IDs())
}

// TestCanonicalizeRecipients verifies that CanonicalizeRecipients rewrites
// non-canonical IDs to the form returned by the crypto backend while leaving
// already-canonical IDs untouched.
func TestCanonicalizeRecipients(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	// Create a store with non-canonical short IDs (no "0x" prefix).
	_, _, err := createStore(tempdir, []string{"DEADBEEF", "FEEDBEEF"}, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// Confirm the store starts with non-canonical IDs.
	rsBefore, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"DEADBEEF", "FEEDBEEF"}, rsBefore.IDs())

	err = s.CanonicalizeRecipients(ctx)
	require.NoError(t, err)

	// After canonicalization, IDs should be in the form returned by FindRecipients.
	rsAfter, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, rsAfter.IDs())
}

// TestCanonicalizeRecipientsAlreadyCanonical verifies that
// CanonicalizeRecipients is a no-op when all IDs are already canonical.
func TestCanonicalizeRecipientsAlreadyCanonical(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	// Default store already uses canonical IDs as returned by the plain backend.
	genRecs, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	err = s.CanonicalizeRecipients(ctx)
	require.NoError(t, err)

	// Recipients should be unchanged.
	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, genRecs, rs.IDs())
}

// TestDiagnoseRecipientsCanonical verifies that DiagnoseRecipients reports
// no findings when all IDs are already canonical and in the keyring.
func TestDiagnoseRecipientsCanonical(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// Default store uses canonical IDs ("0xDEADBEEF", "0xFEEDBEEF").
	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	diags := s.DiagnoseRecipients(ctx)
	// All info-level: keys are in keyring and canonical.
	assert.False(t, diags.HasErrors())

	for _, d := range diags {
		assert.Equal(t, DiagInfo, d.Level, "diag for %s: %s", d.Recipient, d.Message)
	}
}

// TestDiagnoseRecipientsNonCanonical verifies that DiagnoseRecipients flags
// non-canonical IDs as warnings.
func TestDiagnoseRecipientsNonCanonical(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// Create store with non-canonical short IDs (no "0x" prefix).
	_, _, err := createStore(tempdir, []string{"DEADBEEF", "FEEDBEEF"}, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	diags := s.DiagnoseRecipients(ctx)
	assert.False(t, diags.HasErrors())

	// Both should be flagged as non-canonical (warning level).
	warnings := 0
	for _, d := range diags {
		if d.Level == DiagWarning {
			warnings++
			assert.Contains(t, d.Message, "non-canonical")
		}
	}
	assert.Equal(t, 2, warnings, "expected 2 non-canonical warnings")
}

// TestDiagnoseRecipientsUnresolvable verifies that DiagnoseRecipients reports
// an error when a recipient is neither in the keyring nor in .public-keys/.
func TestDiagnoseRecipientsUnresolvable(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// The plain backend knows only DEADBEEF and FEEDBEEF.
	// "A3683834" is unknown and has no .public-keys/ file.
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "A3683834"}, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	diags := s.DiagnoseRecipients(ctx)
	assert.True(t, diags.HasErrors())

	// A3683834 should be an error (not in keyring, not in .public-keys/).
	found := false
	for _, d := range diags {
		if d.Recipient == "A3683834" && d.Level == DiagError {
			found = true
			assert.Contains(t, d.Message, "not found")
		}
	}
	assert.True(t, found, "A3683834 should be reported as error")
}

// TestJoinTeamCanDecrypt verifies JoinTeam returns false when the user can
// already decrypt the store (their key is in .gpg-id).
func TestJoinTeamCanDecrypt(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// Default store with canonical IDs that match the plain backend's static keys.
	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	exported, err := s.JoinTeam(ctx)
	require.NoError(t, err)
	assert.False(t, exported, "user should already be able to decrypt")
}

// TestHasDecryptionKey verifies the hasDecryptionKey helper.
func TestHasDecryptionKey(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// Default store with known recipients from the plain backend.
	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	assert.True(t, s.hasDecryptionKey(ctx), "plain backend FindIdentities delegates to FindRecipients which matches 0xDEADBEEF")
}

// TestGuardPartialViewWrite verifies the guard function when all recipients are resolvable.
func TestGuardPartialViewWrite(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// All recipients resolvable.
	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	err = s.GuardPartialViewWrite(ctx)
	assert.NoError(t, err, "guard should pass when all recipients are resolvable")
}

// TestGuardPartialViewWriteFails verifies the guard returns an error with unresolvable recipients.
func TestGuardPartialViewWriteFails(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// A3683834 is unknown to the plain backend and has no .public-keys/ file.
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "A3683834"}, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	err = s.GuardPartialViewWrite(ctx)
	require.Error(t, err, "guard should fail when a recipient is unresolvable")
	require.Contains(t, err.Error(), "A3683834")
}

// TestUpdateExportedPublicKeysAdditiveOnly verifies that
// UpdateExportedPublicKeys no longer calls removeExtraKeys.
func TestUpdateExportedPublicKeysAdditiveOnly(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = config.NewInMemory().WithConfig(ctx)

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// This should not panic. It should be a no-op because the plain backend
	// doesn't implement keyExporter.
	exported, err := s.UpdateExportedPublicKeys(ctx)
	require.NoError(t, err)
	assert.False(t, exported, "plain backend does not export keys so nothing exported")
}

// TestUpdateRecipientKeysPlainBackend verifies that UpdateRecipientKeys
// gracefully handles a backend that does not export keys (plain).
func TestUpdateRecipientKeysPlainBackend(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// Plain backend does not implement keyExporter, so this should error.
	err = s.UpdateRecipientKeys(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot export")
}

// TestUpdateRecipientKeysDefaultToOwn verifies that when no IDs are
// provided, the current user's identity is used.
func TestUpdateRecipientKeysDefaultToOwn(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, _, _ = captureOutput(t, ctx)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// Plain backend also doesn't implement keyExporter, but the default-to-own
	// path calls FindIdentities which returns ["0xDEADBEEF"] (first key in
	// staticPrivateKeyList). That's the key resolution we want to test.
	err = s.UpdateRecipientKeys(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot export")
}

// TestDiagnoseRecipientsExpiredWarn verifies that the diagnostic produces
// a more specific message when a key is present in .public-keys/ but not
// in the usable keyring by direct ID lookup.
func TestDiagnoseRecipientsPubkeyOnly(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	ctx, _, _ = captureOutput(t, ctx)

	// Create a store with one unresolvable ID that has a .public-keys/ entry.
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "A3683834"}, nil)
	require.NoError(t, err)

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// Add a mock .public-keys/ file for A3683834 so it becomes
	// "only available via .public-keys/" rather than "not found".
	require.NoError(t, s.storage.Set(ctx, filepath.Join(".public-keys", "A3683834"), []byte("mock-key-data")))

	diags := s.DiagnoseRecipients(ctx)

	// A3683834 should now be a warning about being only in .public-keys.
	found := false
	for _, d := range diags {
		if d.Recipient == "A3683834" {
			found = true
			assert.Equal(t, DiagWarning, d.Level)
			assert.Contains(t, d.Message, ".public-keys/")
			assert.Contains(t, d.Message, "gopass sync")
		}
	}
	assert.True(t, found, "A3683834 should be reported as .public-keys/ only warning")
}

// TestHasDecryptionKeyEmpty verifies that hasDecryptionKey returns false when
// .gpg-id is empty rather than calling FindIdentities with no search terms.
func TestHasDecryptionKeyEmpty(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	tempdir := t.TempDir()
	ctx, _, _ = captureOutput(t, ctx)

	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".plain-id"), []byte("\n"), 0o600))

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	assert.False(t, s.hasDecryptionKey(ctx), "empty recipient file must not match local keys")
}

// TestJoinTeamGPGRecipientFormats verifies that JoinTeam / hasDecryptionKey
// recognizes matching GPG keys regardless of whether .gpg-id stores a full
// fingerprint, 0x-prefixed fingerprint, long ID, short ID, or email address
// (GH-3028), and returns false for an empty .gpg-id or non-matching recipients.
func TestJoinTeamGPGRecipientFormats(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	var gnupgHome string
	if runtime.GOOS == "windows" {
		gnupgHome = t.TempDir()
	} else {
		// macOS has a 104-byte UNIX socket path limit (sun_path), which t.TempDir()
		// under /var/folders/... easily exceeds for gpg-agent sockets.
		var err error
		gnupgHome, err = os.MkdirTemp("/tmp", "gp-gpg-*") //nolint:usetesting // need short path under /tmp for macOS gpg-agent socket
		if err != nil {
			gnupgHome = t.TempDir()
		} else {
			t.Cleanup(func() {
				_ = os.RemoveAll(gnupgHome)
			})
		}
	}

	gpgHome := msysGPGHome(gnupgHome)

	genCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--passphrase", "", "--quick-gen-key", "Clone User <clone@example.org>", "default", "default", "never")
	genOut, err := genCmd.CombinedOutput()
	require.NoError(t, err, "quick-gen-key failed: %s", string(genOut))

	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", gpgHome, "--kill", "gpg-agent").Run()
	})

	listCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--with-colons", "--with-fingerprint", "--list-secret-keys")
	listOut, err := listCmd.Output()
	require.NoError(t, err)

	var fpr string
	for line := range strings.SplitSeq(string(listOut), "\n") {
		if !strings.HasPrefix(line, "fpr:") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) >= 10 {
			fpr = fields[9]

			break
		}
	}
	require.Len(t, fpr, 40)

	t.Setenv("GNUPGHOME", gpgHome)

	ctx := config.NewContextInMemory()
	ctx = gpg.WithAlwaysTrust(ctx, false)
	ctx = gpg.WithUseCache(ctx, false)
	ctx, _, _ = captureOutput(t, ctx)

	g, err := gpgcli.New(ctx, gpgcli.Config{})
	require.NoError(t, err)

	longID := fpr[len(fpr)-16:]
	shortID := fpr[len(fpr)-8:]

	matchCases := []struct {
		name  string
		gpgID string
	}{
		{name: "full fingerprint", gpgID: fpr + "\n"},
		{name: "0x-prefixed full fingerprint", gpgID: "0x" + fpr + "\n"},
		{name: "long ID without 0x", gpgID: longID + "\n"},
		{name: "long ID with 0x", gpgID: "0x" + longID + "\n"},
		{name: "short ID without 0x", gpgID: shortID + "\n"},
		{name: "short ID with 0x", gpgID: "0x" + shortID + "\n"},
		{name: "email address", gpgID: "clone@example.org\n"},
		{name: "mixed recipients with full fingerprint", gpgID: "0xDEADBEEFDEADBEEF\n" + fpr + "\n"},
	}

	for _, tc := range matchCases {
		t.Run(tc.name, func(t *testing.T) {
			subCtx := config.NewInMemory().WithConfig(ctx)
			storeDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte(tc.gpgID), 0o600))

			s := &Store{
				alias:   "",
				path:    storeDir,
				crypto:  g,
				storage: fs.New(storeDir),
			}

			assert.True(t, s.hasDecryptionKey(subCtx))
			exported, err := s.JoinTeam(subCtx)
			require.NoError(t, err)
			assert.False(t, exported, "user with matching key should not export a new key")
		})
	}

	t.Run("empty gpg-id does not match", func(t *testing.T) {
		subCtx := config.NewInMemory().WithConfig(ctx)
		storeDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte("\n"), 0o600))

		s := &Store{
			alias:   "",
			path:    storeDir,
			crypto:  g,
			storage: fs.New(storeDir),
		}

		assert.False(t, s.hasDecryptionKey(subCtx))
	})

	t.Run("non-matching recipient exports own key", func(t *testing.T) {
		subCtx := config.NewInMemory().WithConfig(ctx)
		storeDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte("0xDEADBEEFDEADBEEF\n"), 0o600))

		s := &Store{
			alias:   "",
			path:    storeDir,
			crypto:  g,
			storage: fs.New(storeDir),
		}

		assert.False(t, s.hasDecryptionKey(subCtx))
		exported, err := s.JoinTeam(subCtx)
		require.NoError(t, err)
		assert.True(t, exported, "user without matching key should export own public key")
	})
}

type failingCommitStorage struct {
	backend.Storage
	failCommit bool
	failAdd    bool
}

func (f *failingCommitStorage) TryAdd(ctx context.Context, args ...string) error {
	if f.failAdd {
		return fmt.Errorf("simulated git add failure")
	}

	return f.Storage.TryAdd(ctx, args...)
}

func (f *failingCommitStorage) TryCommit(ctx context.Context, msg string) error {
	if f.failCommit {
		return fmt.Errorf("simulated git commit signing failure")
	}

	return f.Storage.TryCommit(ctx, msg)
}

func TestRemoveRecipientRollbackOnCommitFailure(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	cfg := config.NewInMemory()
	ctx = cfg.WithConfig(ctx)
	ctx, _, _ = captureOutput(t, ctx)

	tempdir := t.TempDir()
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "0xFEEDBEEF"}, nil)
	require.NoError(t, err)

	base := fs.New(tempdir)
	st := &failingCommitStorage{Storage: base, failCommit: true}

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: st,
	}

	// Seed an initial recipients.hash via TOFU and a .public-keys/ file.
	_, err = s.GetRecipients(ctx, "")
	require.NoError(t, err)
	origPin := cfg.GetGlobal(s.rhKey())
	require.True(t, strings.HasPrefix(origPin, "v2:"))
	require.NoError(t, base.Set(ctx, filepath.Join(".public-keys", "0xDEADBEEF"), []byte("dead-key")))

	// First attempt fails at git commit.
	err = s.RemoveRecipient(ctx, "0xDEADBEEF")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "simulated git commit signing failure")

	// Recipients file, recipients.hash, and .public-keys/ must be untouched.
	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, rs.IDs())
	assert.Equal(t, origPin, cfg.GetGlobal(s.rhKey()))
	assert.True(t, base.Exists(ctx, filepath.Join(".public-keys", "0xDEADBEEF")))

	// Once commits work again, retrying RemoveRecipient must succeed.
	st.failCommit = false
	require.NoError(t, s.RemoveRecipient(ctx, "0xDEADBEEF"))

	rs, err = s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, rs.IDs())
	assert.NotEqual(t, origPin, cfg.GetGlobal(s.rhKey()))
	assert.True(t, strings.HasPrefix(cfg.GetGlobal(s.rhKey()), "v2:"))
	assert.False(t, base.Exists(ctx, filepath.Join(".public-keys", "0xDEADBEEF")))
}

func TestAddRecipientRollbackOnCommitFailure(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	cfg := config.NewInMemory()
	ctx = cfg.WithConfig(ctx)
	ctx, _, _ = captureOutput(t, ctx)

	tempdir := t.TempDir()
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF"}, nil)
	require.NoError(t, err)

	base := fs.New(tempdir)
	st := &failingCommitStorage{Storage: base, failCommit: true}

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: st,
	}

	_, err = s.GetRecipients(ctx, "")
	require.NoError(t, err)
	origPin := cfg.GetGlobal(s.rhKey())
	require.True(t, strings.HasPrefix(origPin, "v2:"))

	err = s.AddRecipient(ctx, "0xFEEDBEEF")
	require.Error(t, err)

	// Recipients file and hash must remain unchanged after rollback.
	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF"}, rs.IDs())
	assert.Equal(t, origPin, cfg.GetGlobal(s.rhKey()))

	// Retrying once commits succeed must add the recipient cleanly.
	st.failCommit = false
	require.NoError(t, s.AddRecipient(ctx, "0xFEEDBEEF"))

	rs, err = s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, rs.IDs())
}

func TestRemoveRecipientGitFSRollbackOnCommitFailure(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not found in PATH")
	}

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = ctxutil.WithGitInit(ctx, true)
	cfg := config.NewInMemory()
	ctx = cfg.WithConfig(ctx)
	ctx, _, _ = captureOutput(t, ctx)

	tempdir := t.TempDir()
	_, _, err := createStore(tempdir, []string{"0xDEADBEEF", "0xFEEDBEEF"}, nil)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(tempdir, ".public-keys"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".public-keys", "0xDEADBEEF"), []byte("dead-key"), 0o600))

	gitSt, err := gitfs.Init(ctx, tempdir, "test", "test@example.com")
	require.NoError(t, err)

	st := &failingCommitStorage{Storage: gitSt, failCommit: true}
	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: st,
	}

	// Simulate commit failure (e.g. GPG commit-signing failure).
	err = s.RemoveRecipient(ctx, "0xDEADBEEF")
	require.Error(t, err)

	gitStatusPorcelain := func(t *testing.T) string {
		t.Helper()

		cmd := exec.CommandContext(ctx, "git", "-C", tempdir, "status", "--porcelain")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))

		return strings.TrimSpace(string(out))
	}

	// Working tree and git index must be completely clean, and .gpg-id restored.
	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, rs.IDs())
	assert.False(t, gitSt.HasStagedChanges(ctx), "git index must not have staged changes after rollback")
	assert.Empty(t, gitStatusPorcelain(t), "git working tree must be clean after rollback")

	// Retry after commit signing is fixed.
	st.failCommit = false
	require.NoError(t, s.RemoveRecipient(ctx, "0xDEADBEEF"))

	rs, err = s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, rs.IDs())
	assert.False(t, gitSt.Exists(ctx, filepath.Join(".public-keys", "0xDEADBEEF")))
	assert.Empty(t, gitStatusPorcelain(t), "git working tree must be clean after successful removal")
}

type twoSubkeyEnv struct {
	root       string
	gpgHome    string
	primaryFpr string
	sub1Fpr    string
	sub2Fpr    string
}

func msysGPGHome(dir string) string {
	if runtime.GOOS != "windows" {
		return dir
	}
	// MSYS2 gpg expects POSIX-style paths (/c/...) rather than Windows drive paths.
	dir = strings.ReplaceAll(dir, `\`, "/")
	if len(dir) >= 2 && dir[1] == ':' {
		return "/" + strings.ToLower(dir[:1]) + dir[2:]
	}

	return dir
}

func setupTwoSubkeyGPGHome(t *testing.T) twoSubkeyEnv {
	t.Helper()

	var root string
	if runtime.GOOS == "windows" {
		root = t.TempDir()
	} else {
		var err error
		root, err = os.MkdirTemp("/tmp", "gp-sub-*") //nolint:usetesting // short path for macOS gpg-agent socket
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(root) })
	}

	gpgDir := filepath.Join(root, "gnupg")
	require.NoError(t, os.MkdirAll(gpgDir, 0o700))
	gpgHome := msysGPGHome(gpgDir)
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", gpgHome, "--kill", "gpg-agent").Run()
	})

	genCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--passphrase", "", "--quick-gen-key", "Subkey Tester <subkey@example.org>", "default", "default", "never")
	out, err := genCmd.CombinedOutput()
	require.NoError(t, err, "quick-gen-key failed: %s", string(out))

	listCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--with-colons", "--with-fingerprint", "--list-public-keys")
	listOut, err := listCmd.Output()
	require.NoError(t, err)

	var primaryFpr, sub1Fpr string
	for line := range strings.SplitSeq(string(listOut), "\n") {
		if !strings.HasPrefix(line, "fpr:") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 10 {
			continue
		}
		if primaryFpr == "" {
			primaryFpr = fields[9]
		} else if sub1Fpr == "" {
			sub1Fpr = fields[9]
		}
	}
	require.Len(t, primaryFpr, 40)
	require.Len(t, sub1Fpr, 40)

	addSubCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--passphrase", "", "--quick-add-key", primaryFpr, "cv25519", "encr", "never")
	out, err = addSubCmd.CombinedOutput()
	require.NoError(t, err, "quick-add-key failed: %s", string(out))

	listCmd = exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--with-colons", "--with-fingerprint", "--list-public-keys", primaryFpr)
	listOut, err = listCmd.Output()
	require.NoError(t, err)

	var sub2Fpr string
	for line := range strings.SplitSeq(string(listOut), "\n") {
		if !strings.HasPrefix(line, "fpr:") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 10 {
			continue
		}
		fp := fields[9]
		if fp != primaryFpr && fp != sub1Fpr {
			sub2Fpr = fp

			break
		}
	}
	require.Len(t, sub2Fpr, 40)

	return twoSubkeyEnv{
		root:       root,
		gpgHome:    gpgHome,
		primaryFpr: primaryFpr,
		sub1Fpr:    sub1Fpr,
		sub2Fpr:    sub2Fpr,
	}
}

// TestSubkeyStoreLifecycle exercises end-to-end GPG subkey support across
// Init, Set (ensureOurKeyID), AddRecipient, RemoveRecipient, fsckCheckRecipients,
// and UpdateRecipientKeys (issues #909 and #1107).
func TestSubkeyStoreLifecycle(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	env := setupTwoSubkeyGPGHome(t)
	root, gpgHome, primaryFpr, sub1Fpr, sub2Fpr := env.root, env.gpgHome, env.primaryFpr, env.sub1Fpr, env.sub2Fpr

	t.Setenv("GNUPGHOME", gpgHome)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = gpg.WithAlwaysTrust(ctx, false)
	ctx = gpg.WithUseCache(ctx, false)
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "core.exportkeys", "true"))
	ctx = cfg.WithConfig(ctx)
	ctx, _, _ = captureOutput(t, ctx)

	g, err := gpgcli.New(ctx, gpgcli.Config{})
	require.NoError(t, err)

	storeDir := filepath.Join(root, "store")
	require.NoError(t, os.MkdirAll(storeDir, 0o700))

	s := &Store{
		alias:   "",
		path:    storeDir,
		crypto:  g,
		storage: fs.New(storeDir),
	}

	// 1. Init with a 40-char forced subkey preserves the subkey and '!'.
	require.NoError(t, s.Init(ctx, storeDir, sub1Fpr+"!"))
	assert.Equal(t, []string{sub1Fpr + "!"}, s.Recipients(ctx))
	assert.Equal(t, sub1Fpr+"!", s.OurKeyID(ctx))

	// 2. Writing a secret encrypts ONLY to sub1 (ensureOurKeyID must not inject primary key).
	sec := secrets.NewAKV()
	sec.SetPassword("super-secret")
	require.NoError(t, s.Set(ctx, "foo", sec))

	ct, err := s.storage.Get(ctx, s.passfile(ctx, "foo"))
	require.NoError(t, err)
	recpIDs, err := g.RecipientIDs(ctx, ct)
	require.NoError(t, err)
	assert.Equal(t, []string{sub1Fpr}, recpIDs)

	// 3. fsckCheckRecipients passes when encrypted to the exact forced subkey.
	require.NoError(t, s.fsckCheckRecipients(ctx, "foo").ErrorOrNil())

	// 4. Adding a second forced subkey on the same primary key adds it and re-encrypts to both.
	require.NoError(t, s.AddRecipient(ctx, sub2Fpr+"!"))
	assert.ElementsMatch(t, []string{sub1Fpr + "!", sub2Fpr + "!"}, s.Recipients(ctx))

	ct, err = s.storage.Get(ctx, s.passfile(ctx, "foo"))
	require.NoError(t, err)
	recpIDs, err = g.RecipientIDs(ctx, ct)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{sub1Fpr, sub2Fpr}, recpIDs)
	require.NoError(t, s.fsckCheckRecipients(ctx, "foo").ErrorOrNil())

	// 5. Removing sub1 leaves ONLY sub2 and re-encrypts to ONLY sub2.
	require.NoError(t, s.RemoveRecipient(ctx, sub1Fpr+"!"))
	assert.Equal(t, []string{sub2Fpr + "!"}, s.Recipients(ctx))

	ct, err = s.storage.Get(ctx, s.passfile(ctx, "foo"))
	require.NoError(t, err)
	recpIDs, err = g.RecipientIDs(ctx, ct)
	require.NoError(t, err)
	assert.Equal(t, []string{sub2Fpr}, recpIDs)
	require.NoError(t, s.fsckCheckRecipients(ctx, "foo").ErrorOrNil())

	// 6. fsckCheckRecipients detects when a secret is still encrypted to the old subkey (sub1)
	// while .gpg-id requires sub2!.
	staleCT, err := g.Encrypt(ctx, sec.Bytes(), []string{sub1Fpr + "!"})
	require.NoError(t, err)
	require.NoError(t, s.storage.Set(ctx, s.passfile(ctx, "foo"), staleCT))
	require.Error(t, s.fsckCheckRecipients(ctx, "foo").ErrorOrNil(), "fsck must detect wrong subkey encryption")

	// 7. UpdateRecipientKeys with no args updates the forced subkey's .public-keys/ entry.
	require.NoError(t, s.UpdateRecipientKeys(ctx, nil))
	assert.True(t, s.storage.Exists(ctx, filepath.Join(keyDir, sub2Fpr+"!")))

	// 8. Re-adding an already-present primary key after adding a new subkey refreshes
	// .public-keys/ and re-encrypts secrets to the newer subkey (#1107).
	storeDir2 := filepath.Join(root, "store2")
	require.NoError(t, os.MkdirAll(storeDir2, 0o700))
	s2 := &Store{
		alias:   "",
		path:    storeDir2,
		crypto:  g,
		storage: fs.New(storeDir2),
	}
	require.NoError(t, s2.Init(ctx, storeDir2, primaryFpr))
	primaryID := s2.Recipients(ctx)[0]
	require.NoError(t, s2.Set(ctx, "bar", sec))

	// Write a sentinel stale public key to confirm AddRecipient refreshes it.
	pubPath := filepath.Join(keyDir, primaryID)
	require.NoError(t, s2.storage.Set(ctx, pubPath, []byte("stale-public-key-data-padding-to-exceed-32-bytes")))

	// Re-add using the new subkey ID without '!': confirms re-encryption and refreshes .public-keys/.
	require.NoError(t, s2.AddRecipient(ctxutil.WithAlwaysYes(ctx, true), sub2Fpr))
	assert.Equal(t, []string{primaryID}, s2.Recipients(ctx))

	refreshedPub, err := s2.storage.Get(ctx, pubPath)
	require.NoError(t, err)
	assert.Contains(t, string(refreshedPub), "BEGIN PGP PUBLIC KEY BLOCK")
	assert.NoError(t, s2.fsckCheckRecipients(ctx, "bar").ErrorOrNil())
}

func TestStorageRecipients(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	pinned := []byte("0xDEADBEEF\n0xFEEDBEEF\n")
	other := []byte("0xDEADBEEF\n0xBADC0FFEE\n")

	for _, tc := range []struct {
		name    string
		check   bool
		saving  []byte
		content []byte
		want    []string
	}{
		{name: "check off", content: other, want: []string{"0xBADC0FFEE", "0xDEADBEEF"}},
		{name: "matches the pinned hash", check: true, content: pinned, want: []string{"0xDEADBEEF", "0xFEEDBEEF"}},
		{name: "differs from the pinned hash", check: true, content: other},
		{name: "is being saved", check: true, saving: other, content: other, want: []string{"0xBADC0FFEE", "0xDEADBEEF"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := config.NewContextInMemory()
			cfg, _ := config.FromContext(ctx)
			require.NoError(t, cfg.Set("", "recipients.hash", s.recipientsPin(plain.IDFile, pinned)))
			if tc.check {
				require.NoError(t, cfg.Set("", "recipients.check", "true"))
			} else {
				require.NoError(t, cfg.Set("", "recipients.check", "false"))
			}

			s.savingHash = ""
			if tc.saving != nil {
				s.savingHash = recipients.Unmarshal(tc.saving).Hash()
			}

			got, err := s.storageRecipients(ctx, tc.content)
			if tc.want == nil {
				require.ErrorIs(t, err, ErrInvalidHash)
			} else {
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func TestCheckedRecipients(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	root := []byte("0xDEADBEEF\n")
	folder := []byte("0xFEEDBEEF\n")
	require.NoError(t, os.WriteFile(filepath.Join(s.path, plain.IDFile), root, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(s.path, "folder"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(s.path, "folder", plain.IDFile), folder, 0o600))

	for _, tc := range []struct {
		name   string
		check  bool
		pinned []byte
		want   map[string]bool
	}{
		{name: "check off", want: map[string]bool{"0xDEADBEEF": true, "0xFEEDBEEF": true}},
		{name: "root matches the pinned hash", check: true, pinned: root, want: map[string]bool{"0xDEADBEEF": true}},
		{name: "no file matches the pinned hash", check: true, pinned: []byte("0xBADC0FFEE\n"), want: map[string]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := config.NewContextInMemory()
			cfg, _ := config.FromContext(ctx)
			if tc.check {
				require.NoError(t, cfg.Set("", "recipients.check", "true"))
				require.NoError(t, cfg.Set("", "recipients.hash", s.recipientsPin(plain.IDFile, tc.pinned)))
			} else {
				require.NoError(t, cfg.Set("", "recipients.check", "false"))
			}

			assert.Equal(t, tc.want, s.checkedRecipients(ctx))
		})
	}
}

func TestCheckRecipientsSetting(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	pinned := []byte("0xDEADBEEF\n")
	other := []byte("0xBADC0FFEE\n")

	for _, tc := range []struct {
		name    string
		user    string
		wantErr bool
	}{
		{name: "unset defaults to true", wantErr: true},
		{name: "false", user: "false"},
		{name: "true", user: "true", wantErr: true},
		{name: "yes", user: "yes", wantErr: true},
		{name: "on", user: "on", wantErr: true},
		{name: "1", user: "1", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			// Write a store-tracked config attempting to disable recipients.check.
			require.NoError(t, os.WriteFile(filepath.Join(s.path, "config"), []byte("[recipients]\n\tcheck = false\n"), 0o600))
			require.NoError(t, config.New().SetPath(s.path))

			cfg := config.New()
			ctx := cfg.WithConfig(t.Context())
			require.NoError(t, cfg.Set("", "recipients.hash", s.recipientsPin(plain.IDFile, pinned)))
			if tc.user != "" {
				require.NoError(t, cfg.Set("", "recipients.check", tc.user))
			}

			_, err := s.checkRecipients(ctx, plain.IDFile, other)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidHash)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestCheckPinIDFile(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	content := []byte("0xDEADBEEF\n")
	gpgStore := &Store{
		alias:   "",
		path:    s.path,
		crypto:  namedCryptoMock{Mocker: plain.New(), name: "gpg", idFile: ".gpg-id"},
		storage: s.storage,
	}

	for _, tc := range []struct {
		name    string
		store   *Store
		hash    string
		pinned  string
		idf     string
		wantErr bool
	}{
		{name: "v2 pin matches same file", store: s, hash: s.recipientsPin(plain.IDFile, content), idf: plain.IDFile},
		{name: "v2 pin rejects different backend/file", store: s, hash: gpgStore.recipientsPin(".gpg-id", content), idf: plain.IDFile, wantErr: true},
		{name: "legacy v1 root pin on non-plain without idfile migrates", store: gpgStore, hash: recipients.Unmarshal(content).Hash(), idf: ".gpg-id"},
		{name: "legacy v1 root pin on non-plain with matching idfile migrates", store: gpgStore, hash: recipients.Unmarshal(content).Hash(), pinned: ".gpg-id", idf: ".gpg-id"},
		{name: "legacy v1 root pin on non-plain with wrong idfile fails", store: gpgStore, hash: recipients.Unmarshal(content).Hash(), pinned: ".age-recipients", idf: ".gpg-id", wantErr: true},
		{name: "legacy v1 root pin on plain fails", store: s, hash: recipients.Unmarshal(content).Hash(), idf: plain.IDFile, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := config.NewContextInMemory()
			cfg, _ := config.FromContext(ctx)
			require.NoError(t, cfg.Set("", "recipients.check", "true"))
			require.NoError(t, cfg.Set("", "recipients.hash", tc.hash))
			if tc.pinned != "" {
				require.NoError(t, cfg.Set("", "recipients.idfile", tc.pinned))
			}

			_, err := tc.store.checkRecipients(ctx, tc.idf, content)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidHash)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSaveRecipientsRecordsIDFile(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	cfg, _ := config.FromContext(ctx)

	statuses, err := s.RecipientPinStatuses(ctx)
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.True(t, statuses[0].HasChanges, "RecipientPinStatuses() before the first save")
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, statuses[0].NewIDs)

	require.NoError(t, s.SaveRecipients(ctx, true))
	assert.Equal(t, plain.IDFile, cfg.GetGlobal("recipients.idfile"))

	statuses, err = s.RecipientPinStatuses(ctx)
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.False(t, statuses[0].HasChanges, "RecipientPinStatuses() after a save")

	require.NoError(t, os.WriteFile(filepath.Join(s.path, plain.IDFile), []byte("0xBADC0FFEE\n"), 0o600))
	statuses, err = s.RecipientPinStatuses(ctx)
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.True(t, statuses[0].HasChanges, "RecipientPinStatuses() after the file changed")
	assert.Equal(t, []string{"0xBADC0FFEE"}, statuses[0].NewIDs)
}

func TestAckRecipients(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	cfg, _ := config.FromContext(ctx)
	idf := filepath.Join(s.path, plain.IDFile)

	shown, err := s.RecipientPinStatuses(ctx)
	require.NoError(t, err)

	// The file changes while the user reads the list.
	require.NoError(t, os.WriteFile(idf, []byte("0xBADC0FFEE\n"), 0o600))
	require.ErrorIs(t, s.AckRecipients(ctx, shown...), ErrInvalidHash)
	assert.Empty(t, cfg.GetGlobal("recipients.hash"), "hash after a refused acknowledgement")

	shown, err = s.RecipientPinStatuses(ctx)
	require.NoError(t, err)
	require.NoError(t, s.AckRecipients(ctx, shown...))
	assert.Equal(t, shown[0].NewHash, cfg.GetGlobal("recipients.hash"))
	assert.Equal(t, plain.IDFile, cfg.GetGlobal("recipients.idfile"))
}

func TestRemoveRecipientFromFolders(t *testing.T) {
	for _, tc := range []struct {
		name       string
		folder     string
		remove     string
		wantRoot   []string
		wantFolder []string
		wantErr    bool
	}{
		{
			name:       "in the store and in a folder",
			folder:     "0xDEADBEEF\n0xFEEDBEEF\n",
			remove:     "0xDEADBEEF",
			wantRoot:   []string{"0xFEEDBEEF"},
			wantFolder: []string{"0xFEEDBEEF"},
		},
		{
			name:       "in a folder only",
			folder:     "0xBADC0FFEE\n0xFEEDBEEF\n",
			remove:     "0xBADC0FFEE",
			wantRoot:   []string{"0xDEADBEEF", "0xFEEDBEEF"},
			wantFolder: []string{"0xFEEDBEEF"},
		},
		{
			name:       "only recipient of a folder",
			folder:     "0xDEADBEEF\n",
			remove:     "0xDEADBEEF",
			wantRoot:   []string{"0xDEADBEEF", "0xFEEDBEEF"},
			wantFolder: []string{"0xDEADBEEF"},
			wantErr:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := createSubStore(t)
			require.NoError(t, err)

			ctx := config.NewContextInMemory()
			ctx = ctxutil.WithHidden(ctx, true)

			folderFile := filepath.Join("foo", plain.IDFile)
			require.NoError(t, os.WriteFile(filepath.Join(s.path, folderFile), []byte(tc.folder), 0o600))

			err = s.RemoveRecipient(ctx, tc.remove)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			root, err := s.GetRecipients(ctx, "")
			require.NoError(t, err)
			assert.Equal(t, tc.wantRoot, root.IDs(), "recipients of the store")

			folder, err := s.GetRecipients(ctx, "foo/bar/baz")
			require.NoError(t, err)
			assert.Equal(t, tc.wantFolder, folder.IDs(), "recipients of the folder")
		})
	}
}

func TestRemoveRecipientSkipsUnacknowledgedFolder(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)

	root, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	require.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, root.IDs())

	cfg, _ := config.FromContext(ctx)
	require.NoError(t, cfg.Set("", "recipients.check", "true"))
	rootBuf, err := os.ReadFile(filepath.Join(s.path, plain.IDFile))
	require.NoError(t, err)
	require.NoError(t, cfg.Set("", "recipients.hash", s.recipientsPin(plain.IDFile, rootBuf)))

	folder := []byte("0xBADC0FFEE\n0xDEADBEEF\n")
	folderFile := filepath.Join(s.path, "foo", plain.IDFile)
	require.NoError(t, os.WriteFile(folderFile, folder, 0o600))

	err = s.RemoveRecipient(ctx, "0xDEADBEEF")
	require.Error(t, err)
	require.ErrorContains(t, err, "unpinned subdirectory recipients file")

	root, err = s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, root.IDs(), "recipients of the store")

	got, err := os.ReadFile(folderFile)
	require.NoError(t, err)
	assert.Equal(t, string(folder), string(got), "recipients file of the folder")
}

func TestCanonicalizeAmbiguousRecipient(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)

	// The plain backend matches IDs by suffix, so BEEF selects both of its keys.
	got, _, err := s.canonicalizeRecipient(ctx, "BEEF")
	require.ErrorIs(t, err, ErrAmbiguousRecipient)
	assert.Equal(t, "BEEF", got)

	require.ErrorIs(t, s.AddRecipient(ctx, "BEEF"), ErrAmbiguousRecipient)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF", "0xFEEDBEEF"}, rs.IDs())
}

func TestCanonicalIDKeepsFingerprint(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	ctx := config.NewContextInMemory()

	for _, tc := range []struct {
		id   string
		want string
	}{
		{id: "DEADBEEF", want: "0xDEADBEEF"},
		{id: "0xDEADBEEF", want: "0xDEADBEEF"},
		{id: "00000000000000000000000000000000DEADBEEF", want: "00000000000000000000000000000000DEADBEEF"},
		{id: "0x00000000000000000000000000000000deadbeef", want: "0x00000000000000000000000000000000deadbeef"},
	} {
		got, _, err := s.canonicalID(ctx, tc.id)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, "canonicalID(%q)", tc.id)
	}
}

func TestIsFingerprint(t *testing.T) {
	t.Parallel()

	fp40, fp64 := strings.Repeat("A", 40), strings.Repeat("b", 64)

	for _, tc := range []struct {
		id   string
		want bool
	}{
		{id: fp40, want: true},
		{id: "0x" + fp40, want: true},
		{id: fp64, want: true},
		{id: fp40 + "!", want: true},
		{id: "0x" + fp64 + "!", want: true},
		{id: fp40[1:] + "!"},
		{id: fp40[1:]},
		{id: fp40 + "0"},
		{id: "DEADBEEF!"},
		{id: strings.Repeat("z", 40)},
	} {
		assert.Equal(t, tc.want, isFingerprint(tc.id), "isFingerprint(%q)", tc.id)
	}
}

// partialDecrypter fails to decrypt and returns what it decrypted so far.
type partialDecrypter struct {
	backend.Crypto
}

func (partialDecrypter) Decrypt(context.Context, []byte) ([]byte, error) {
	return []byte("partial-secret"), fmt.Errorf("decryption failed")
}

func TestGetPlaintextOmitsPartialContent(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	s.crypto = partialDecrypter{s.crypto}

	ctx, stdout, stderr := captureOutput(t, config.NewContextInMemory())

	_, err = s.getPlaintext(ctx, "foo/bar/baz")
	require.Error(t, err)

	for _, f := range []*os.File{stdout, stderr} {
		buf, err := os.ReadFile(f.Name())
		require.NoError(t, err)
		assert.NotContains(t, string(buf), "partial-secret")
	}
}

type fingerprinter struct {
	backend.Crypto
	fp string
}

func (f fingerprinter) GetFingerprint(context.Context, []byte) (string, error) {
	return f.fp, nil
}

func TestDescribeKeyFile(t *testing.T) {
	s, err := createSubStore(t)
	require.NoError(t, err)

	ctx := config.NewContextInMemory()
	fp := "00000000000000000000000000000000DEADBEEF"
	s.crypto = fingerprinter{Crypto: s.crypto, fp: fp}

	require.NoError(t, s.storage.Set(ctx, filepath.Join(keyDir, "alice@example.org"), []byte("key")))
	require.NoError(t, s.storage.Set(ctx, filepath.Join(keyDir, fp), []byte("key")))

	for _, tc := range []struct {
		id   string
		want string
	}{
		{id: "alice@example.org", want: "alice@example.org, fingerprint " + fp},
		{id: fp, want: fp},
		{id: "no-key-file", want: "no-key-file"},
	} {
		assert.Equal(t, tc.want, s.describeKeyFile(ctx, tc.id), "describeKeyFile(%q)", tc.id)
	}
}

func TestCanonicalizeRecipientsAsks(t *testing.T) {
	t.Parallel()

	ctx := config.NewInMemory().WithConfig(config.NewContextInMemory())
	ctx, _, _ = captureOutput(t, ctx)

	tempdir := t.TempDir()
	_, _, err := createStore(tempdir, []string{"DEADBEEF", "FEEDBEEF"}, nil)
	require.NoError(t, err)

	s := &Store{path: tempdir, crypto: plain.New(), storage: fs.New(tempdir)}

	// Nobody can answer the question in a non-interactive run.
	require.ErrorIs(t, s.CanonicalizeRecipients(ctxutil.WithInteractive(ctx, false)), termio.ErrAborted)

	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"DEADBEEF", "FEEDBEEF"}, rs.IDs())
}

func TestCanonicalizeRecipientChecksKeyFile(t *testing.T) {
	t.Parallel()

	const (
		fpr   = "25FF1614B8F87B52FFFF99B962AF4031C82E0019"
		email = "bob@example.org"
	)

	for _, tc := range []struct {
		name    string
		file    string
		want    string
		wantErr bool
	}{
		{name: "key of the recipient", file: fpr + " " + email, want: fpr},
		{name: "key of somebody else", file: fpr + " alice@example.org", want: email, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, keyDir), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, keyDir, email), []byte(tc.file), 0o600))

			s := &Store{path: dir, crypto: &fakeKeyring{Mocker: plain.New()}, storage: fs.New(dir)}

			got, _, err := s.canonicalizeRecipient(config.NewContextInMemory(), email)
			assert.Equal(t, tc.wantErr, err != nil, "canonicalizeRecipient(%q) error: %v", email, err)
			assert.Equal(t, tc.want, got, "canonicalizeRecipient(%q)", email)
		})
	}
}

// updateKeyring is a keyring that exports its keys. A key is the content of
// its key file.
type updateKeyring struct {
	*plain.Mocker

	ids     map[string][]string // key -> IDs that select it, fingerprint first
	exports []string            // keys in the keyring
	usable  map[string][]string // ID -> canonical IDs of the usable keys it selects
}

func (k *updateKeyring) FindRecipients(_ context.Context, ids ...string) ([]string, error) {
	return k.usable[ids[0]], nil
}

func (k *updateKeyring) ExportPublicKey(_ context.Context, id string) ([]byte, error) {
	for _, key := range k.exports {
		if slices.Contains(k.ids[key], id) {
			return []byte(key), nil
		}
	}

	return nil, fmt.Errorf("no key for %q", id)
}

func (k *updateKeyring) KeyMatches(_ context.Context, key []byte, id string) (bool, error) {
	return slices.Contains(k.ids[string(key)], id), nil
}

func (k *updateKeyring) GetFingerprint(_ context.Context, key []byte) (string, error) {
	return k.ids[string(key)][0], nil
}

func TestUpdateRecipientKeysFileName(t *testing.T) {
	t.Parallel()

	const (
		fpr      = "25FF1614B8F87B52FFFF99B962AF4031C82E0019"
		keyID    = "0x62AF4031C82E0019"
		email    = "bob@example.org"
		otherID  = "0x1111111111111111"
		oldKey   = "bob's key as it was exported at first"
		newKey   = "bob's key as it is in the keyring now"
		otherKey = "a key that no recipients file lists."
	)

	for _, tc := range []struct {
		name    string
		listed  string
		usable  map[string][]string
		update  string
		want    string // key file that holds newKey afterwards
		wantErr bool
	}{
		{name: "revoked key listed by key ID", listed: keyID, update: keyID, want: keyID},
		{name: "revoked key listed by key ID, named by fingerprint", listed: keyID, update: fpr, want: keyID},
		{name: "key listed by fingerprint", listed: fpr, usable: map[string][]string{fpr: {keyID}}, update: fpr, want: fpr},
		{name: "key listed by fingerprint, named by email", listed: fpr, usable: map[string][]string{email: {keyID}}, update: email, want: fpr},
		{name: "key listed by key ID, named by email", listed: keyID, usable: map[string][]string{email: {keyID}}, update: email, want: keyID},
		{name: "email of two keys", listed: fpr, usable: map[string][]string{email: {keyID, otherID}}, update: email, want: "", wantErr: true},
		{name: "key that is not listed", listed: fpr, usable: map[string][]string{otherID: {otherID}}, update: otherID, want: ""},
		{name: "key listed by email", listed: email, usable: map[string][]string{email: {keyID}}, update: email, want: email},
		{name: "listed email of two keys", listed: email, usable: map[string][]string{email: {keyID, otherID}}, update: email, want: "", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, keyDir), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, plain.IDFile), []byte(tc.listed+"\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, keyDir, tc.listed), []byte(oldKey), 0o600))

			kr := &updateKeyring{
				Mocker: plain.New(),
				ids: map[string][]string{
					oldKey:   {fpr, keyID, email},
					newKey:   {fpr, keyID, email},
					otherKey: {otherID},
				},
				exports: []string{newKey, otherKey},
				usable:  tc.usable,
			}
			s := &Store{path: dir, crypto: kr, storage: fs.New(dir)}
			ctx, _, _ := captureOutput(t, config.NewContextInMemory())

			err := s.UpdateRecipientKeys(ctx, []string{tc.update})
			if tc.wantErr {
				require.ErrorIs(t, err, ErrAmbiguousRecipient, "UpdateRecipientKeys(%q)", tc.update)
			} else {
				require.NoError(t, err, "UpdateRecipientKeys(%q)", tc.update)
			}

			files, err := os.ReadDir(filepath.Join(dir, keyDir))
			require.NoError(t, err)
			for _, f := range files {
				got, err := os.ReadFile(filepath.Join(dir, keyDir, f.Name()))
				require.NoError(t, err)
				if f.Name() == tc.listed {
					assert.Equal(t, tc.want == tc.listed, string(got) == newKey, "key file %s updated", f.Name())
				} else {
					assert.Equal(t, otherKey, string(got), "key file %s", f.Name())
				}
			}
		})
	}
}

// keySetCrypto is a backend in which github:<user> names two keys.
type keySetCrypto struct {
	*plain.Mocker
}

func (k *keySetCrypto) NamesKeySet(id string) bool {
	return strings.HasPrefix(id, "github:")
}

func (k *keySetCrypto) FindRecipients(ctx context.Context, ids ...string) ([]string, error) {
	var keys []string
	for _, id := range ids {
		if k.NamesKeySet(id) {
			keys = append(keys, "ssh-ed25519 AAAA1", "ssh-ed25519 AAAA2")

			continue
		}
		found, err := k.Mocker.FindRecipients(ctx, id)
		if err != nil {
			return nil, err
		}
		keys = append(keys, found...)
	}

	return keys, nil
}

func TestAddRecipientKeySet(t *testing.T) {
	t.Parallel()

	ctx := ctxutil.WithHidden(config.NewContextInMemory(), true)
	ctx, _, _ = captureOutput(t, ctx)

	dir := t.TempDir()
	_, _, err := createStore(dir, []string{"0xDEADBEEF"}, nil)
	require.NoError(t, err)

	s := &Store{path: dir, crypto: &keySetCrypto{Mocker: plain.New()}, storage: fs.New(dir)}

	// The ID stays: the keys behind it change, and one key would not do.
	require.NoError(t, s.AddRecipient(ctx, "github:alice"))
	assert.Equal(t, []string{"0xDEADBEEF", "github:alice"}, s.Recipients(ctx))

	canon, _, err := s.canonicalID(ctx, "github:alice")
	require.NoError(t, err)
	assert.Equal(t, "github:alice", canon)

	// Any other ID still has to select one key.
	require.ErrorIs(t, s.AddRecipient(ctx, "BEEF"), ErrAmbiguousRecipient)
}

type namedCryptoMock struct {
	*plain.Mocker
	name   string
	idFile string
}

func (m namedCryptoMock) Name() string   { return m.name }
func (m namedCryptoMock) IDFile() string { return m.idFile }

func TestTOFUAndSubdirAndRawAndBackendDowngradePins(t *testing.T) {
	t.Parallel()

	cfg := config.NewInMemory()
	ctx := cfg.WithConfig(t.Context())
	ctx, _, stderr := captureOutput(t, ctx)

	tempdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tempdir, "team"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, "team", ".plain-id"), []byte("0xFEEDBEEF\n"), 0o600))

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	// 1. First read triggers TOFU and pins both root and pre-existing team/.plain-id.
	rs, err := s.GetRecipients(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xDEADBEEF"}, rs.IDs())
	assert.True(t, strings.HasPrefix(cfg.GetGlobal("recipients.hash"), "v2:"))

	teamRS, err := s.GetRecipients(ctx, "team/secret")
	require.NoError(t, err)
	assert.Equal(t, []string{"0xFEEDBEEF"}, teamRS.IDs())

	// 2. Committing a brand-new rogue subdir/.plain-id MUST trigger ErrInvalidHash on Set, CheckRecipients, and RecipientsTree.
	require.NoError(t, os.MkdirAll(filepath.Join(tempdir, "rogue"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, "rogue", ".plain-id"), []byte("0xFEEDBEEF\n"), 0o600))

	sec := secrets.NewAKV()
	sec.SetPassword("hunter2")
	err = s.Set(ctx, "rogue/secret", sec)
	require.ErrorIs(t, err, ErrInvalidHash)
	require.ErrorIs(t, s.CheckRecipients(ctx), ErrInvalidHash)

	_ = s.RecipientsTree(ctx)
	stderrBytes, err := os.ReadFile(stderr.Name())
	require.NoError(t, err)
	assert.Contains(t, string(stderrBytes), "rogue")

	require.NoError(t, os.RemoveAll(filepath.Join(tempdir, "rogue")))

	// 3. Modifying an existing subdir ID file MUST trigger ErrInvalidHash.
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, "team", ".plain-id"), []byte("0xDEADBEEF\n0xFEEDBEEF\n"), 0o600))
	_, err = s.GetRecipients(ctx, "team/secret")
	require.ErrorIs(t, err, ErrInvalidHash)
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, "team", ".plain-id"), []byte("0xFEEDBEEF\n"), 0o600))

	// 4. Injecting a leading-'-' line into root .plain-id MUST trigger ErrInvalidHash (raw content bound).
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".plain-id"), []byte("--attacker-flag\n0xDEADBEEF\n"), 0o600))
	tamperedRS, err := s.GetRecipients(ctx, "")
	require.ErrorIs(t, err, ErrInvalidHash)
	assert.Empty(t, tamperedRS.IDs(), "GetRecipients must return empty on ErrInvalidHash")
	assert.Empty(t, s.Recipients(ctx), "Recipients() must never return tampered IDs on ErrInvalidHash")

	// 5. Crypto backend downgrade (git mv .gpg-id .plain-id with identical bytes) MUST trigger ErrInvalidHash.
	cfg2 := config.NewInMemory()
	ctx2 := cfg2.WithConfig(t.Context())
	ctx2, _, _ = captureOutput(t, ctx2)
	dir2 := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir2, ".gpg-id"), []byte("0xDEADBEEF\n"), 0o600))
	sGPG := &Store{
		alias:   "",
		path:    dir2,
		crypto:  namedCryptoMock{Mocker: plain.New(), name: "gpg", idFile: ".gpg-id"},
		storage: fs.New(dir2),
	}
	_, err = sGPG.GetRecipients(ctx2, "")
	require.NoError(t, err)

	require.NoError(t, os.Rename(filepath.Join(dir2, ".gpg-id"), filepath.Join(dir2, ".plain-id")))
	sPlain := &Store{
		alias:   "",
		path:    dir2,
		crypto:  plain.New(),
		storage: fs.New(dir2),
	}
	_, err = sPlain.GetRecipients(ctx2, "")
	require.ErrorIs(t, err, ErrInvalidHash, "switching crypto backend from gpg to plain must invalidate recipient pin")
}

func TestRemoveRecipientBlocksPathTraversal(t *testing.T) {
	t.Parallel()

	cfg := config.NewInMemory()
	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithHidden(ctx, true)
	ctx, _, _ = captureOutput(t, ctx)

	tempdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".plain-id"), []byte("../victim.txt\n0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, "victim.txt"), []byte("precious"), 0o600))

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	require.NoError(t, s.RemoveRecipient(ctx, "../victim.txt"))

	got, err := os.ReadFile(filepath.Join(tempdir, "victim.txt"))
	require.NoError(t, err)
	assert.Equal(t, "precious", string(got))
}

func TestRollbackRecipientsPreservesFileOnTransientReadError(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	tempdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	s.rollbackRecipientsFile(ctx, ".plain-id", nil, fmt.Errorf("simulated transient I/O error"))
	assert.FileExists(t, filepath.Join(tempdir, ".plain-id"))

	s.rollbackRecipientsFile(ctx, ".plain-id", nil, fmt.Errorf("open: %w", os.ErrNotExist))
	assert.NoFileExists(t, filepath.Join(tempdir, ".plain-id"))
}

func TestUseableKeysFailsClosedWhenZeroValidKeys(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx, _, _ = captureOutput(t, ctx)
	tempdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, ".plain-id"), []byte("0xNONEXISTENT\n"), 0o600))

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	keys, err := s.useableKeys(ctx, "secret")
	require.Error(t, err)
	assert.Empty(t, keys)
}
