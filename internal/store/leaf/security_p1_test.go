package leaf

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// taggedCrypto wraps plain.Mocker to tag ciphertexts with the exact sorted
// recipient list used during Encrypt, and supports configurable concurrency,
// decrypt failures, and unresolved fingerprints for testing.
type taggedCrypto struct {
	*plain.Mocker

	conc             int
	failDecrypt      map[string]bool
	unresolvedRecps  map[string]bool
	overrideItemRecp []string
}

func (c *taggedCrypto) Concurrency() int {
	if c.conc > 0 {
		return c.conc
	}

	return 1
}

func (c *taggedCrypto) Encrypt(_ context.Context, plaintext []byte, recps []string) ([]byte, error) {
	sorted := slices.Clone(recps)
	slices.Sort(sorted)

	var buf bytes.Buffer
	buf.WriteString("RECPS:")
	buf.WriteString(strings.Join(sorted, ","))
	buf.WriteString("\n")
	buf.Write(plaintext)

	return buf.Bytes(), nil
}

func (c *taggedCrypto) Decrypt(_ context.Context, ciphertext []byte) ([]byte, error) {
	_, body, found := bytes.Cut(ciphertext, []byte("\n"))
	if !found {
		body = ciphertext
	}
	if c.failDecrypt != nil {
		for needle := range c.failDecrypt {
			if bytes.Contains(body, []byte(needle)) {
				return nil, fmt.Errorf("simulated decrypt failure for %s", needle)
			}
		}
	}

	return body, nil
}

func (c *taggedCrypto) RecipientIDs(_ context.Context, ciphertext []byte) ([]string, error) {
	if len(c.overrideItemRecp) > 0 {
		return c.overrideItemRecp, nil
	}
	header, _, found := bytes.Cut(ciphertext, []byte("\n"))
	if !found || !bytes.HasPrefix(header, []byte("RECPS:")) {
		return nil, nil
	}
	raw := strings.TrimPrefix(string(header), "RECPS:")
	if raw == "" {
		return nil, nil
	}

	return strings.Split(raw, ","), nil
}

func (c *taggedCrypto) Fingerprint(_ context.Context, id string) string {
	if c.unresolvedRecps != nil && c.unresolvedRecps[id] {
		return ""
	}

	return id
}

func (c *taggedCrypto) FindRecipients(_ context.Context, search ...string) ([]string, error) {
	return search, nil
}

func (c *taggedCrypto) ListIdentities(_ context.Context) ([]string, error) {
	return []string{"alice"}, nil
}

// recordingStorage wraps fs.Store to record TryAdd paths for verifying
// mounted store staging paths.
type recordingStorage struct {
	*fs.Store

	mu    sync.Mutex
	added []string
}

func (r *recordingStorage) TryAdd(ctx context.Context, args ...string) error {
	r.mu.Lock()
	r.added = append(r.added, args...)
	r.mu.Unlock()

	return r.Store.TryAdd(ctx, args...)
}

func TestMoveAndCopyAcrossSubdirRecipientScopesReencrypt(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	td := t.TempDir()
	tc := &taggedCrypto{Mocker: plain.New()}
	st := fs.New(td)
	s := &Store{
		path:    td,
		crypto:  tc,
		storage: st,
	}

	// Root scope: alice, bob, mallory.
	rootRecps := recipients.New()
	rootRecps.Add("alice")
	rootRecps.Add("bob")
	rootRecps.Add("mallory")
	require.NoError(t, s.saveRecipients(ctx, rootRecps, "init root"))

	// Restricted private/ subdirectory scope: alice only.
	privDir := filepath.Join(td, "private")
	require.NoError(t, os.MkdirAll(privDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(privDir, tc.IDFile()), []byte("alice\n"), 0o600))
	require.NoError(t, s.AckRecipients(ctx))

	sec := secrets.NewAKV()
	sec.SetPassword("team-secret")
	require.NoError(t, s.Set(ctx, "team/s1", sec))
	require.NoError(t, s.Set(ctx, "team/s2", sec))

	// Sanity check: team/s1 is encrypted for alice, bob, mallory.
	rawBefore, err := st.Get(ctx, s.passfile(ctx, "team/s1"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(rawBefore), "RECPS:alice,bob,mallory\n"))

	// Move into restricted private/ must re-encrypt for alice only (never raw-copy broad ciphertext).
	require.NoError(t, s.Move(ctx, "team/s1", "private/s1"))
	rawMoved, err := st.Get(ctx, s.passfile(ctx, "private/s1"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(rawMoved), "RECPS:alice\n"), "moved secret must be re-encrypted for private recipients only, got %q", string(rawMoved))
	assert.False(t, s.Exists(ctx, "team/s1"))

	// Copy with trailing slash into restricted private/ must also re-encrypt for alice only.
	require.NoError(t, s.Copy(ctx, "team/s2", "private/"))
	rawCopied, err := st.Get(ctx, s.passfile(ctx, "private/s2"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(rawCopied), "RECPS:alice\n"), "copied secret must be re-encrypted for private recipients only, got %q", string(rawCopied))
}

func TestReencryptCollectsErrorsAndStagesMountedConcurrentStore(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	td := t.TempDir()
	tc := &taggedCrypto{
		Mocker: plain.New(),
		conc:   4,
		failDecrypt: map[string]bool{
			"BROKEN_PAYLOAD": true,
		},
	}
	rs := &recordingStorage{Store: fs.New(td)}
	s := &Store{
		alias:   "team",
		path:    td,
		crypto:  tc,
		storage: rs,
	}

	recps := recipients.New()
	recps.Add("alice")
	require.NoError(t, s.saveRecipients(ctx, recps, "init"))

	goodSec := secrets.NewAKV()
	goodSec.SetPassword("good-password")
	require.NoError(t, s.Set(ctx, "good", goodSec))

	brokenSec := secrets.NewAKV()
	brokenSec.SetPassword("BROKEN_PAYLOAD")
	require.NoError(t, s.Set(ctx, "broken", brokenSec))

	rs.mu.Lock()
	rs.added = nil
	rs.mu.Unlock()

	// Re-encrypt must return an error listing the failed entry AND stage
	// store-relative paths (without "team/" prefix) for succeeded entries.
	err := s.reencrypt(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken")

	rs.mu.Lock()
	added := slices.Clone(rs.added)
	rs.mu.Unlock()

	wantPath := s.passfile(ctx, "good")
	assert.Contains(t, added, wantPath)
	for _, p := range added {
		assert.False(t, strings.HasPrefix(p, "team/"), "TryAdd path %q must not include mount alias prefix", p)
	}

	// Clearing the decrypt failure makes mounted concurrent re-encrypt succeed cleanly.
	tc.failDecrypt = nil
	require.NoError(t, s.reencrypt(ctx))
}

func TestSetRejectsYAMLMarshalBinaryErrorWithoutWipingSecret(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)

	td := t.TempDir()
	s := &Store{
		path:    td,
		crypto:  plain.New(),
		storage: fs.New(td),
	}

	recps := recipients.New()
	recps.Add("0xDEADBEEF")
	require.NoError(t, s.saveRecipients(ctx, recps, "init"))

	orig := secrets.NewAKV()
	orig.SetPassword("original-pw")
	require.NoError(t, s.Set(ctx, "mysec", orig))

	// Construct a YAML secret whose MarshalBinary fails.
	badByter := failingBinaryMarshaler{}
	err := s.Set(ctx, "mysec", badByter)
	require.Error(t, err)

	// Existing secret must remain intact.
	got, err := s.Get(ctx, "mysec")
	require.NoError(t, err)
	assert.Equal(t, "original-pw", got.Password())
}

type failingBinaryMarshaler struct{}

func (failingBinaryMarshaler) Bytes() []byte { return nil }
func (failingBinaryMarshaler) MarshalBinary() ([]byte, error) {
	return nil, fmt.Errorf("simulated YAML encoding panic")
}

func TestFsckUnresolvedRecipientsDoNotCollapseAndDecryptPreservesYAMLAndSymlinks(t *testing.T) {
	t.Parallel()

	t.Run("unresolved store and item recipients do not collapse to empty string", func(t *testing.T) {
		t.Parallel()

		ctx := config.NewContextInMemory()
		ctx = ctxutil.WithHidden(ctx, true)
		ctx = ctxutil.WithAlwaysYes(ctx, true)

		td := t.TempDir()
		tc := &taggedCrypto{
			Mocker: plain.New(),
			unresolvedRecps: map[string]bool{
				"UNKNOWN_STORE_KEY":    true,
				"UNKNOWN_ATTACKER_KEY": true,
			},
			overrideItemRecp: []string{"UNKNOWN_ATTACKER_KEY"},
		}
		s := &Store{
			path:    td,
			crypto:  tc,
			storage: fs.New(td),
		}

		recps := recipients.New()
		recps.Add("UNKNOWN_STORE_KEY")
		require.NoError(t, s.saveRecipients(ctx, recps, "init"))

		sec := secrets.NewAKV()
		sec.SetPassword("pw")
		require.NoError(t, s.Set(ctx, "item", sec))

		merr := s.fsckCheckRecipients(ctx, "item")
		require.Error(t, merr.ErrorOrNil(), "mismatched unresolved recipients must be flagged")
		assert.Contains(t, merr.Error(), "missing recipients")
		assert.Contains(t, merr.Error(), "extra recipients")
	})

	t.Run("fsck --decrypt preserves octal YAML scalars and symlinks", func(t *testing.T) {
		t.Parallel()

		ctx := config.NewContextInMemory()
		ctx = ctxutil.WithHidden(ctx, true)
		ctx = ctxutil.WithAlwaysYes(ctx, true)

		td := t.TempDir()
		tc := &taggedCrypto{Mocker: plain.New()}
		s := &Store{
			path:    td,
			crypto:  tc,
			storage: fs.New(td),
		}

		recps := recipients.New()
		recps.Add("alice")
		require.NoError(t, s.saveRecipients(ctx, recps, "init"))

		rawSecret := "pw\n---\npin: 0123\n"
		require.NoError(t, s.Set(ctx, "yamlsec", plaintext(rawSecret)))
		require.NoError(t, s.Link(ctx, "yamlsec", "linksec"))

		decryptCtx := WithFsckDecrypt(ctx, true)
		require.NoError(t, s.Fsck(decryptCtx, "", nil))

		// Verify YAML raw content was preserved verbatim.
		gotRaw, err := s.getPlaintext(ctx, "yamlsec")
		require.NoError(t, err)
		assert.Equal(t, rawSecret, string(gotRaw))

		// Verify symlink remained a symlink and was not flattened into a regular file.
		_, isLink, err := s.LinkTarget(ctx, "linksec")
		require.NoError(t, err)
		assert.True(t, isLink, "fsck --decrypt must not flatten symlinks")
	})
}

func TestConvertFSBackendSupportsNoRevisions(t *testing.T) {
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	td := t.TempDir()
	storeDir := filepath.Join(td, "store")
	require.NoError(t, os.MkdirAll(storeDir, 0o700))

	s := &Store{
		path:    storeDir,
		crypto:  plain.New(),
		storage: fs.New(storeDir),
	}

	recps := recipients.New()
	recps.Add("0xDEADBEEF")
	require.NoError(t, s.saveRecipients(ctx, recps, "init"))

	sec := secrets.NewAKV()
	sec.SetPassword("convert-me")
	require.NoError(t, s.Set(ctx, "foo", sec))

	// Converting an fs-backed store (where ListRevisions returns backend.ErrNotSupported)
	// must succeed instead of failing on len(revs) < 1.
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, true))

	got, err := s.Get(ctx, "foo")
	require.NoError(t, err)
	assert.Equal(t, "convert-me", got.Password())
}
