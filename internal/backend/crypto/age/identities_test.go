package age

import (
	"crypto/elliptic"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"filippo.io/age/tag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListIdentitiesPluginRecipients(t *testing.T) {
	curve := elliptic.P256()
	tagRec, err := tag.NewClassicRecipient(elliptic.MarshalCompressed(curve, curve.Params().Gx, curve.Params().Gy))
	require.NoError(t, err)

	for _, recipient := range []string{
		tagRec.String(),
		"age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24",
	} {
		t.Run(recipient, func(t *testing.T) {
			ctx := WithOnlyNative(t.Context(), true)
			a := newTestAge(t)
			paired := "AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ|" + recipient
			require.NoError(t, a.saveIdentities(ctx, []string{paired}, true))

			selected, err := a.ListIdentities(ctx)
			require.NoError(t, err)
			require.Equal(t, []string{recipient}, selected)
			recipients, err := a.FindRecipients(ctx, selected...)
			require.NoError(t, err)
			assert.Equal(t, selected, recipients)

			native, err := age.GenerateX25519Identity()
			require.NoError(t, err)
			require.NoError(t, a.addIdentity(ctx, native))
			selected, err = a.ListIdentities(ctx)
			require.NoError(t, err)
			want := []string{recipient, native.Recipient().String()}
			sort.Strings(want)
			assert.Equal(t, want, selected)
		})
	}
}

func TestParseIdentity(t *testing.T) {
	tests := []struct {
		name         string
		encoding     string
		expectedType any
		shouldFail   bool
	}{
		{
			"plugin id",
			"AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ",
			&wrappedIdentity{},
			false,
		},
		{
			"native age id",
			"AGE-SECRET-KEY-1RLNPSS8EV69RL40DKHUFUPU9SNWHUYYJQQMF3ZXQ7S4F3PTPS8EQ2RWVNA",
			&age.X25519Identity{},
			false,
		},
		{
			"invalid age id",
			"AGE-NONSECRET-KEY-TEST",
			nil,
			true,
		},
		{
			"invalid bech32 plugin",
			"AGE-PLUGIN-YUBIKEY-1GKKJQYZL98RLM7FJ",
			nil,
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tID, err := parseIdentity(tt.encoding)
			if tt.shouldFail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.IsType(t, tt.expectedType, tID)
			}
		})
	}
}

func TestIdentityAndRecipient(t *testing.T) {
	testID, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	pluginID, err := plugin.NewIdentity("AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ", nil)
	require.NoError(t, err)
	pluginRec, err := plugin.NewRecipient("age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24", nil)
	require.NoError(t, err)
	wrRec := &wrappedRecipient{
		rec:      pluginRec,
		encoding: "age0yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24",
	}
	tests := []struct {
		name string
		id   age.Identity
		want age.Recipient
	}{
		{
			"native identity",
			testID,
			testID.Recipient(),
		},
		{
			"wrapped native id",
			&wrappedIdentity{
				id:       testID,
				rec:      testID.Recipient(),
				encoding: testID.String(),
			},
			testID.Recipient(),
		},
		{
			"wrapped plugin id",
			&wrappedIdentity{
				id:       pluginID,
				rec:      wrRec,
				encoding: "AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ",
			},
			wrRec,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, IdentityToRecipient(tt.id), "IdentityToRecipient(%v)", tt.id)
			// ensure recipient strings aren't equal identity strings
			assert.NotEqual(t, fmt.Sprintf("%s", tt.id), fmt.Sprintf("%s", tt.want))
			// ensure Parsing works on the String of the id:
			_, err = parseIdentity(fmt.Sprintf("%s", tt.id))
			require.NoError(t, err)
		})
	}
}

// newTestAge creates an Age instance whose identity file lives under a temp
// directory and uses a fixed test passphrase so no interactive prompt is
// needed during tests.
func newTestAge(t *testing.T) *Age {
	t.Helper()
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	ctx := t.Context()
	a, err := New(ctx, false, "")
	require.NoError(t, err)
	// Override the identity path to a known temp location.
	a.identity = filepath.Join(td, "age", "identities")
	// Use a fixed passphrase so no UI interaction is needed.
	a.pwCallback = func(_ string, _ bool) ([]byte, error) {
		return []byte("test-passphrase"), nil
	}
	a.pwPurgeCallback = func(_ string) {}

	a.scryptRecipientFactory = func(password string) (*age.ScryptRecipient, error) {
		recipient, err := age.NewScryptRecipient(password)
		if err != nil {
			return nil, err
		}
		recipient.SetWorkFactor(10)

		return recipient, nil
	}

	return a
}

// TestAddIdentityToNewFile verifies that addIdentity works when no identity
// file exists yet (i.e. creates a new file correctly).
func TestAddIdentityToNewFile(t *testing.T) {
	ctx := t.Context()
	a := newTestAge(t)

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	require.NoError(t, a.addIdentity(ctx, id))

	// The file should now exist and contain exactly the one identity.
	ids, err := a.Identities(ctx)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	rec := IdentityToRecipient(ids[0])
	require.NotNil(t, rec)
	assert.Equal(t, id.Recipient().String(), fmt.Sprintf("%s", rec))
}

// TestGetNativeIdentitiesRefreshesRecipientCache verifies that loading the
// native identities, as unlocking the agent does, caches their recipients.
func TestGetNativeIdentitiesRefreshesRecipientCache(t *testing.T) {
	ctx := t.Context()
	a := newTestAge(t)

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(ctx, id))
	require.Empty(t, a.cachedIDRecipients())

	_, err = a.getNativeIdentities(ctx)
	require.NoError(t, err)

	assert.Equal(t, []string{id.Recipient().String()}, recipientsToString(a.cachedIDRecipients()))
}

// TestAddIdentityDoesNotParseExistingPluginLines verifies Option A: when a
// plugin-format line is already present in the identity file, adding a new
// native identity does NOT re-invoke the plugin binary (because we only do a
// raw text append, not a parse-all-then-serialize cycle).
//
// We simulate this by writing a plugin-format raw line directly into the
// encrypted identity file via saveIdentities, then adding a new key. If the
// old code path were still active it would call parseIdentity on the plugin
// line, which calls plugin.NewIdentity() and would fail without the binary.
// With Option A, the plugin line is copied verbatim.
func TestAddIdentityPreservesPluginLineWithoutInvokingPlugin(t *testing.T) {
	ctx := t.Context()
	a := newTestAge(t)

	// Plant a plugin-format line (gopass custom format: identity|recipient).
	// This is the serialized form that saveIdentities / identitiesToString
	// would produce for a wrappedIdentity.
	pluginRaw := "AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ|age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24"
	require.NoError(t, a.saveIdentities(ctx, []string{pluginRaw}, true))

	// Now add a real native identity. Option A must NOT try to call
	// plugin.NewIdentity() on the existing pluginRaw line.
	newID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(ctx, newID))

	// Read back the raw file and confirm both lines are present.
	raw, err := a.loadIdentityFile(ctx)
	require.NoError(t, err)

	assert.Contains(t, raw, pluginRaw, "plugin line must be preserved verbatim")
	assert.Contains(t, raw, newID.String(), "new native identity must be appended")
}

// TestAddMultipleIdentitiesAccumulate verifies that calling addIdentity
// multiple times accumulates all identities in the file, each as its own line.
func TestAddMultipleIdentitiesAccumulate(t *testing.T) {
	ctx := t.Context()
	a := newTestAge(t)

	id1, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	id2, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	id3, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	require.NoError(t, a.addIdentity(ctx, id1))
	require.NoError(t, a.addIdentity(ctx, id2))
	require.NoError(t, a.addIdentity(ctx, id3))

	ids, err := a.Identities(ctx)
	require.NoError(t, err)
	require.Len(t, ids, 3)
}

// TestLoadIdentityFileNotExist verifies that loadIdentityFile returns an
// os.ErrNotExist-wrapped error when the identity file has not been created yet.
func TestLoadIdentityFileNotExist(t *testing.T) {
	a := newTestAge(t)
	ctx := t.Context()

	_, err := a.loadIdentityFile(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist,
		"loadIdentityFile should surface an os.ErrNotExist-compatible error")
}

// nonSerializableIdentity is a stand-in for an agessh SSH identity: it satisfies
// age.Identity but exposes no String() form for the private key, so it cannot
// be transferred to the agent.
type nonSerializableIdentity struct{}

func (nonSerializableIdentity) Unwrap([]*age.Stanza) ([]byte, error) {
	return nil, fmt.Errorf("not supported")
}

// TestIdentitiesToStringSpaceSeparated verifies that identitiesToString emits
// all natively serializable identities on a single space-separated line
// (sorted) and skips types that cannot be serialized (e.g. SSH identities).
//
// The age agent parses only the tokens on the "identities" command line, so a
// newline-separated payload would silently drop every identity after the first
// (the framing bug fixed here).
func TestIdentitiesToStringSpaceSeparated(t *testing.T) {
	a := newTestAge(t)

	id1, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	id2, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	s, err := a.identitiesToString([]age.Identity{id1, nonSerializableIdentity{}, id2})
	require.NoError(t, err)

	assert.NotContains(t, s, "\n", "identities must be on a single line")
	assert.Contains(t, s, id1.String())
	assert.Contains(t, s, id2.String())

	// both native identities present, order-independent
	assert.ElementsMatch(t, []string{id1.String(), id2.String()}, strings.Fields(s))

	// only non-serializable identities -> empty string, no error
	s, err = a.identitiesToString([]age.Identity{nonSerializableIdentity{}})
	require.NoError(t, err)
	assert.Empty(t, s)
}

func TestReadIdentityFile(t *testing.T) {
	t.Parallel()

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	keygen := "# created: 2026-12-12T10:00:00Z\n# public key: " + id.Recipient().String() + "\n" + id.String() + "\n"

	td := t.TempDir()
	write := func(name, content string) string {
		fn := filepath.Join(td, name)
		require.NoError(t, os.WriteFile(fn, []byte(content), 0o600))

		return fn
	}

	t.Run("age-keygen output", func(t *testing.T) {
		t.Parallel()

		got, err := readIdentityFile(write("keygen.txt", keygen), nil)
		require.NoError(t, err)
		assert.Equal(t, id.String(), got)
	})

	t.Run("CRLF line endings and blank lines", func(t *testing.T) {
		t.Parallel()

		got, err := readIdentityFile(write("crlf.txt", "\r\n# comment\r\n\r\n  "+id.String()+"  \r\n\r\n"), nil)
		require.NoError(t, err)
		assert.Equal(t, id.String(), got)
	})

	t.Run("stdin", func(t *testing.T) {
		t.Parallel()

		got, err := readIdentityFile("-", strings.NewReader(keygen))
		require.NoError(t, err)
		assert.Equal(t, id.String(), got)
	})

	t.Run("only comments", func(t *testing.T) {
		t.Parallel()

		_, err := readIdentityFile(write("empty.txt", "# public key: age1xyz\n\n"), nil)
		require.ErrorContains(t, err, "no age identity found")
	})

	t.Run("two identities", func(t *testing.T) {
		t.Parallel()

		_, err := readIdentityFile(write("two.txt", keygen+id.String()+"\n"), nil)
		require.ErrorContains(t, err, "found 2 identities")
	})

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()

		_, err := readIdentityFile(filepath.Join(td, "does-not-exist"), nil)
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestIdentityUsedAsRecipientIsNotCached(t *testing.T) {
	const pluginID = "AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ"
	native, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	t.Run("set is not written", func(t *testing.T) {
		a := newTestAge(t)
		id, err := parseIdentity(pluginID + "|" + pluginID)
		require.NoError(t, err)

		assert.Len(t, a.cacheIDRecipients([]age.Identity{native, id}), 2)
		_, err = a.recpCache.Get(idRecpCacheKey)
		require.Error(t, err, "cacheIDRecipients wrote an identity to the cache")
	})

	t.Run("existing cache entry is dropped", func(t *testing.T) {
		a := newTestAge(t)
		require.NoError(t, a.addIdentity(t.Context(), native))
		require.NoError(t, a.recpCache.Set(idRecpCacheKey, []string{native.Recipient().String(), pluginID}))

		assert.Empty(t, a.cachedIDRecipients())
		_, err := a.recpCache.Get(idRecpCacheKey)
		require.Error(t, err)
	})
}

func TestGenerateIdentity(t *testing.T) {
	ctx := WithOnlyNative(t.Context(), true)
	a := newTestAge(t)

	rec, err := a.GenerateIdentity(ctx, "", "", "test-passphrase")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(rec, "age1pq1"), "expected post-quantum hybrid recipient, got %q", rec)

	ids, err := a.Identities(ctx)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	hid, ok := ids[0].(*age.HybridIdentity)
	require.True(t, ok, "expected *age.HybridIdentity, got %T", ids[0])
	assert.Equal(t, rec, hid.Recipient().String())

	plaintext := []byte("secret-payload")
	ciphertext, err := a.Encrypt(ctx, plaintext, []string{rec})
	require.NoError(t, err)

	decrypted, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, decrypted)
}
