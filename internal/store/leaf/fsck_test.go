package leaf

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFsck(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	ctx, stdout, _ := captureOutput(t, ctx)

	// common setup
	tempdir := t.TempDir()

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	rs := recipients.New()
	rs.Add("0xDEADBEEF")

	require.NoError(t, s.saveRecipients(ctx, rs, "test"))

	for _, e := range []string{"foo/bar", "foo/baz", "foo/zab"} {
		sec := secrets.NewAKV()
		sec.SetPassword("bar")
		require.NoError(t, s.Set(ctx, e, sec))
	}

	require.NoError(t, s.Fsck(ctx, "", nil))
	seekStart(t, stdout)
}

func TestFsckWarningsStripControlCharacters(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("file names cannot hold control characters")
	}

	ctx, stdout, stderr := captureOutput(t, config.NewContextInMemory())

	dir := t.TempDir()
	s := &Store{path: dir, crypto: plain.New(), storage: fs.New(dir)}

	// The plain backend reports other recipients, so every secret needs
	// re-encryption, which fsck does not do without the decrypt flag.
	rs := recipients.New()
	rs.Add("0xDEADBEEF")
	require.NoError(t, s.saveRecipients(ctx, rs, "test"))

	sec := secrets.NewAKV()
	sec.SetPassword("bar")
	require.Error(t, s.Set(ctx, "foo/a\x1b[2Jb", sec))
	// Simulate an entry with control characters pulled from an untrusted remote.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "foo", "a\x1b[2Jb.txt"), sec.Bytes(), 0o644))

	require.NoError(t, s.Fsck(ctx, "", nil))

	for _, f := range []*os.File{stdout, stderr} {
		got, err := os.ReadFile(f.Name())
		require.NoError(t, err)
		assert.NotContains(t, string(got), "\x1b")
	}
	got, err := os.ReadFile(stderr.Name())
	require.NoError(t, err)
	assert.Contains(t, string(got), "invalid secret name")
}

func TestFsckCheckCaseConflicts(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	tempdir := t.TempDir()

	s := &Store{
		alias:   "",
		path:    tempdir,
		crypto:  plain.New(),
		storage: fs.New(tempdir),
	}

	rs := recipients.New()
	rs.Add("0xDEADBEEF")
	require.NoError(t, s.saveRecipients(ctx, rs, "test"))

	// Set up entries with no case conflicts — should be fine.
	for _, e := range []string{"foo/bar", "foo/baz"} {
		sec := secrets.NewAKV()
		sec.SetPassword("x")
		require.NoError(t, s.Set(ctx, e, sec))
	}

	assert.NoError(t, s.fsckCheckCaseConflicts(ctx),
		"no case conflicts expected")

	// Now add entries that differ only in case.
	for _, e := range []string{"foo/Bar", "Foo/baz"} {
		sec := secrets.NewAKV()
		sec.SetPassword("x")
		if runtime.GOOS == "linux" {
			require.NoError(t, s.Set(ctx, e, sec), "Linux should allow case conflicts")
		} else {
			require.ErrorIs(t, s.Set(ctx, e, sec), store.ErrMeaninglessWrite)
		}
	}

	err := s.fsckCheckCaseConflicts(ctx)
	if runtime.GOOS == "linux" {
		// On case-sensitive filesystems the conflicting entries were stored
		// successfully, so the check must report them.
		assert.Error(t, err, "case conflicts should be reported")
	} else {
		// On case-insensitive filesystems (macOS, Windows) the Set calls
		// above returned ErrMeaninglessWrite, so no conflicting entries were
		// ever written and the check should find nothing.
		assert.NoError(t, err, "no case conflicts expected on case-insensitive filesystem")
	}
}

func TestCompareStringSlices(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		from    []string
		to      []string
		missing []string
		extra   []string
	}{
		{
			name:    "Add foo, remove baz",
			from:    []string{"foo", "bar"},
			to:      []string{"baz", "bar"},
			missing: []string{"foo"},
			extra:   []string{"baz"},
		},
		{
			name:    "Add foo, bar, baz, zab",
			from:    []string{"foo", "bar"},
			to:      []string{"foo", "bar", "bar", "baz", "zab"},
			missing: []string{},
			extra:   []string{"baz", "zab"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			missing, extra := compareStringSlices(tc.from, tc.to)
			assert.Equal(t, tc.missing, missing)
			assert.Equal(t, tc.extra, extra)
		})
	}
}

// refreshCounter counts how often the store asks for fresh recipient keys.
type refreshCounter struct {
	*plain.Mocker

	refreshed int
}

func (r *refreshCounter) RefreshRecipients() { r.refreshed++ }

func TestRecipientKeysAreRefreshed(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(context.Context, *Store) error
	}{
		{name: "fsck", run: func(ctx context.Context, s *Store) error { return s.Fsck(ctx, "", nil) }},
		{name: "reencrypt", run: func(ctx context.Context, s *Store) error { return s.reencrypt(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := config.NewContextInMemory()
			ctx, _, _ = captureOutput(t, ctx)
			tempdir := t.TempDir()
			crypto := &refreshCounter{Mocker: plain.New()}
			s := &Store{path: tempdir, crypto: crypto, storage: fs.New(tempdir)}

			rs := recipients.New()
			rs.Add("0xDEADBEEF")
			require.NoError(t, s.saveRecipients(ctx, rs, "test"))

			require.NoError(t, tc.run(ctx, s))
			assert.Equal(t, 1, crypto.refreshed, "RefreshRecipients calls")
		})
	}
}
