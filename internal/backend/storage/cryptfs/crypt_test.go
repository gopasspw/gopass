package cryptfs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	filippoage "filippo.io/age"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	_ "github.com/gopasspw/gopass/internal/backend/storage/gitfs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var password = "hunter2"

func TestCryptfsImportRequiresCleanCheckSupport(t *testing.T) {
	crypt := &Crypt{sub: fs.New(t.TempDir())}
	require.ErrorIs(t, crypt.CheckImport(t.Context()), backend.ErrNotSupported)
}

func newTestCryptFS(ctx context.Context, t *testing.T, td string) (*Crypt, string) {
	t.Helper()

	// Create a test age identity keyring encrypted with a fast scrypt work
	// factor (10 instead of default 18) so cryptfs tests stay fast under -race.
	id, err := filippoage.GenerateX25519Identity()
	require.NoError(t, err)
	recp := id.Recipient().String()

	scryptRecp, err := filippoage.NewScryptRecipient(password)
	require.NoError(t, err)
	scryptRecp.SetWorkFactor(10)

	var encBuf bytes.Buffer
	w, err := filippoage.Encrypt(&encBuf, scryptRecp)
	require.NoError(t, err)
	_, err = w.Write([]byte(id.String() + "\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	idPath := filepath.Join(appdir.UserConfig(), "age", "identities")
	require.NoError(t, os.MkdirAll(filepath.Dir(idPath), 0o700))
	require.NoError(t, os.WriteFile(idPath, encBuf.Bytes(), 0o600))

	// setup store
	storePath := filepath.Join(td, ".store")
	require.NoError(t, os.MkdirAll(storePath, 0o755))

	// use fs backend for simplicity
	sub, err := backend.InitStorage(ctx, backend.GitFS, storePath)
	require.NoError(t, err)

	// create .age-recipients file
	err = os.WriteFile(filepath.Join(storePath, ".age-recipients"), []byte(recp), 0o644)
	require.NoError(t, err)

	// create cryptfs
	crypt, err := newCrypt(ctx, sub)
	require.NoError(t, err)
	// save empty mapping
	err = crypt.saveMappings(ctx)
	require.NoError(t, err)

	return crypt, storePath
}

func TestSetGet(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	secret := []byte("my secret")
	name := "foo/bar"

	err := crypt.Set(ctx, name, secret)
	require.NoError(t, err)

	ret, err := crypt.Get(ctx, name)
	require.NoError(t, err)
	assert.Equal(t, secret, ret)
}

func TestList(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)
	err = crypt.Set(ctx, "foo/baz", []byte("2"))
	require.NoError(t, err)
	err = crypt.Set(ctx, "qux/quux", []byte("3"))
	require.NoError(t, err)

	list, err := crypt.List(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"foo/bar", "foo/baz", "qux/quux"}, list)

	list, err = crypt.List(ctx, "foo")
	require.NoError(t, err)
	assert.Equal(t, []string{"foo/bar", "foo/baz"}, list)
}

func TestDelete(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)
	assert.True(t, crypt.Exists(ctx, "foo/bar"))

	err = crypt.Delete(ctx, "foo/bar")
	require.NoError(t, err)
	assert.False(t, crypt.Exists(ctx, "foo/bar"))
}

func TestMove(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)
	assert.True(t, crypt.Exists(ctx, "foo/bar"))

	err = crypt.Move(ctx, "foo/bar", "foo/baz", true)
	require.NoError(t, err)
	assert.False(t, crypt.Exists(ctx, "foo/bar"))
	assert.True(t, crypt.Exists(ctx, "foo/baz"))
}

func TestIsDir(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)

	assert.True(t, crypt.IsDir(ctx, "foo"))
	assert.False(t, crypt.IsDir(ctx, "foo/bar"))
}

func TestGit(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithGitInit(ctx, true)
	ctx = ctxutil.WithUsername(ctx, "test")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	// Set a secret
	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)

	// Add and commit
	err = crypt.Add(ctx, crypt.Path())
	require.NoError(t, err)
	err = crypt.Commit(ctx, "Save secret: foo/bar")
	require.NoError(t, err)

	// Check revisions
	revs, err := crypt.Revisions(ctx, "foo/bar")
	require.NoError(t, err)
	require.Len(t, revs, 1)
	assert.Equal(t, commitMessage, revs[0].Subject, "the history must not name the secret")
	assert.Empty(t, revs[0].Body)

	require.NoError(t, crypt.CheckImport(ctx))
	require.NoError(t, crypt.CheckImport(ctx, "foo/bar", "foo/fresh"))

	// A commit can contain the ciphertext without the shared name map.
	// Import requires manual recovery in this state and stages nothing.
	require.NoError(t, crypt.Set(ctx, "foo/fresh", []byte("2")))
	freshHash := crypt.mappings["foo/fresh"]
	require.True(t, isValidObjectID(freshHash))
	require.NoError(t, crypt.sub.Add(ctx, freshHash))
	require.NoError(t, crypt.sub.Commit(ctx, "ciphertext only"))
	before, err := crypt.sub.Status(ctx)
	require.NoError(t, err)
	require.ErrorContains(t, crypt.CheckImport(ctx), "pending changes")
	after, err := crypt.sub.Status(ctx)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestMappingUsesCheckedRecipients(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, storePath := newTestCryptFS(ctx, t, td)
	raw, err := os.ReadFile(filepath.Join(storePath, ".age-recipients"))
	require.NoError(t, err)

	// The store reads its recipients through the mapping, so the mapping must too.
	mapped := append([]byte("# mapped\n"), raw...)
	require.NoError(t, crypt.Set(ctx, ".age-recipients", mapped))
	before, err := os.ReadFile(filepath.Join(storePath, mappingFile))
	require.NoError(t, err)

	var checked []byte
	crypt.SetRecipientsCheck(func(_ context.Context, content []byte) ([]string, error) {
		checked = content

		return nil, assert.AnError
	})

	require.ErrorIs(t, crypt.Set(ctx, "foo/bar", []byte("secret")), assert.AnError)
	assert.Equal(t, mapped, checked)

	after, err := os.ReadFile(filepath.Join(storePath, mappingFile))
	require.NoError(t, err)
	assert.Equal(t, before, after, "mapping file after a rejected recipients file")

	crypt.SetRecipientsCheck(func(context.Context, []byte) ([]string, error) {
		return []string{string(raw)}, nil
	})
	require.NoError(t, crypt.Set(ctx, "foo/baz", []byte("secret")))
}

func TestNewRequiresReadableMapping(t *testing.T) {
	ctx := ctxutil.WithAgePassphrase(ctxutil.WithAlwaysYes(t.Context(), true), password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	_, storePath := newTestCryptFS(ctx, t, td)
	mapping := filepath.Join(storePath, mappingFile)

	l := &loader{}
	_, err := l.New(ctx, storePath)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(mapping, []byte("not a mapping"), 0o600))
	_, err = l.New(ctx, storePath)
	require.Error(t, err, "New with a mapping that can not be decrypted")

	require.NoError(t, os.Remove(mapping))
	_, err = l.New(ctx, storePath)
	require.Error(t, err, "New without a mapping")
}

func TestGetSubStorage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		substorage string
		store      string // cryptfs.substorage of the store config
		want       backend.StorageBackend
		wantErr    bool
	}{
		{name: "default", want: backend.GitFS},
		{name: "fs", substorage: "fs", want: backend.FS},
		{name: "unknown backend", substorage: "no-such-backend", wantErr: true},
		{name: "store config selects jjfs", store: "jjfs", want: backend.GitFS},
		{name: "store config does not override the user config", substorage: "fs", store: "fossilfs", want: backend.FS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			_ = config.New() // records the path of the root store
			cfg := config.New()
			if tc.substorage != "" {
				require.NoError(t, cfg.Set("", "cryptfs.substorage", tc.substorage))
			}
			if tc.store != "" {
				require.NoError(t, cfg.Set("<root>", "cryptfs.substorage", tc.store))
			}
			ctx := cfg.WithConfig(t.Context())

			got, err := getSubStorage(ctx)
			if tc.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, backend.ResolveStorageBackend(ctx, tc.want), got, "getSubStorage with cryptfs.substorage = %q", tc.substorage)
		})
	}
}

func TestRandomFilenamesAndLegacyCompat(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td1 := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td1)

	crypt1, storePath1 := newTestCryptFS(ctx, t, td1)
	require.NoError(t, crypt1.Set(ctx, "websites/github.com.age", []byte("secret-1")))

	id1 := crypt1.mappings["websites/github.com.age"]
	assert.True(t, isValidObjectID(id1))
	assert.NotEqual(t, legacyHash("websites/github.com.age"), id1, "new filenames must use CSPRNG IDs, not deterministic SHA-256")
	assert.FileExists(t, filepath.Join(storePath1, id1))

	sub2, err := backend.InitStorage(ctx, backend.FS, filepath.Join(td1, ".store2"))
	require.NoError(t, err)
	recpBytes, err := os.ReadFile(filepath.Join(storePath1, ".age-recipients"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(td1, ".store2", ".age-recipients"), recpBytes, 0o600))
	crypt2, err := newCrypt(ctx, sub2)
	require.NoError(t, err)
	require.NoError(t, crypt2.Set(ctx, "websites/github.com.age", []byte("secret-2")))
	assert.NotEqual(t, id1, crypt2.mappings["websites/github.com.age"])

	legacyName := "legacy/entry.age"
	legacyID := legacyHash(legacyName)
	require.NoError(t, crypt1.sub.Set(ctx, legacyID, []byte("legacy-data")))
	crypt1.mappings[legacyName] = legacyID
	require.NoError(t, crypt1.saveMappings(ctx))

	reloaded, err := newCrypt(ctx, crypt1.sub)
	require.NoError(t, err)
	got, err := reloaded.Get(ctx, legacyName)
	require.NoError(t, err)
	assert.Equal(t, []byte("legacy-data"), got)
}

func TestNewCryptFailsClosedOnCorruptOrInvalidMappings(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, storePath := newTestCryptFS(ctx, t, td)
	require.NoError(t, crypt.Set(ctx, "keep/me.age", []byte("secret")))

	badCtx := ctxutil.WithAgePassphrase(t.Context(), "wrong-passphrase")
	badCtx = ctxutil.WithAlwaysYes(badCtx, true)
	_, err := newCrypt(badCtx, crypt.sub)
	require.Error(t, err, "newCrypt must fail closed when .gopass-mapping fails to decrypt")

	writeRawMapping := func(raw []byte) {
		t.Helper()
		recpBytes, err := os.ReadFile(filepath.Join(storePath, ".age-recipients"))
		require.NoError(t, err)
		ct, err := crypt.crypto.Encrypt(ctx, raw, []string{string(recpBytes)})
		require.NoError(t, err)
		require.NoError(t, crypt.sub.Set(ctx, mappingFile, ct))
	}

	writeRawMapping([]byte("{not-json"))
	_, err = newCrypt(ctx, crypt.sub)
	require.Error(t, err)

	badPayload, err := json.Marshal(map[string]string{"foo.age": ".age-recipients"})
	require.NoError(t, err)
	writeRawMapping(badPayload)
	_, err = newCrypt(ctx, crypt.sub)
	require.Error(t, err, "newCrypt must reject non-hex mapping target")

	for _, badTarget := range []string{
		".age-recipients",
		".gopass-mapping",
		"../outside",
		".git/config",
		"deadbeef",
		"ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789",
	} {
		payload, err := json.Marshal(map[string]string{"foo.age": badTarget})
		require.NoError(t, err)

		_, err = parseMappings(payload)
		require.Error(t, err, "parseMappings must reject mapping target %q", badTarget)
	}

	validID := legacyHash("ok")
	for _, badKey := range []string{
		".age-recipients",
		".gopass-mapping",
		".gitattributes",
		"../escape",
		"",
	} {
		payload, err := json.Marshal(map[string]string{badKey: validID})
		require.NoError(t, err)

		_, err = parseMappings(payload)
		require.Error(t, err, "parseMappings must reject mapping key %q", badKey)
	}
}

func TestMetadataExemptionAndFsckPreservation(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, storePath := newTestCryptFS(ctx, t, td)
	require.NoError(t, crypt.Set(ctx, "secret.age", []byte("data")))

	require.NoError(t, crypt.Set(ctx, ".gitattributes", []byte("*.age binary\n")))
	require.NoError(t, crypt.Set(ctx, ".gitignore", []byte(".DS_Store\n")))
	require.NoError(t, crypt.Set(ctx, ".public-keys/alice", []byte("pubkey")))
	require.Error(t, crypt.Set(ctx, mappingFile, []byte("tamper")))

	assert.FileExists(t, filepath.Join(storePath, ".gitattributes"))
	assert.FileExists(t, filepath.Join(storePath, ".gitignore"))
	assert.FileExists(t, filepath.Join(storePath, ".public-keys", "alice"))
	assert.NotContains(t, crypt.mappings, ".gitattributes")
	assert.NotContains(t, crypt.mappings, ".gitignore")
	assert.NotContains(t, crypt.mappings, ".public-keys/alice")

	orphanID := legacyHash("orphan")
	require.NoError(t, crypt.sub.Set(ctx, orphanID, []byte("orphan")))

	require.NoError(t, crypt.Fsck(ctx))
	assert.NoFileExists(t, filepath.Join(storePath, orphanID))
	assert.FileExists(t, filepath.Join(storePath, ".age-recipients"))
	assert.FileExists(t, filepath.Join(storePath, ".gitattributes"))
	assert.FileExists(t, filepath.Join(storePath, ".gitignore"))
	assert.FileExists(t, filepath.Join(storePath, ".public-keys", "alice"))
	assert.FileExists(t, filepath.Join(storePath, mappingFile))
	assert.FileExists(t, filepath.Join(storePath, crypt.mappings["secret.age"]))

	origRecp, err := os.ReadFile(filepath.Join(storePath, ".age-recipients"))
	require.NoError(t, err)
	updatedRecp := append([]byte("# comment line\r\n"), origRecp...)
	updatedRecp = append(updatedRecp, []byte("\r\n")...)
	require.NoError(t, crypt.Set(ctx, ".age-recipients", updatedRecp))

	gotRecp, err := crypt.Get(ctx, ".age-recipients")
	require.NoError(t, err)
	assert.Equal(t, updatedRecp, gotRecp)
	assert.NotContains(t, crypt.mappings, ".age-recipients")

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "recipients.check", "true"))
	require.NoError(t, cfg.Set("", "recipients.hash", "v2:0000000000000000000000000000000000000000000000000000000000000000"))
	pinnedCtx := cfg.WithConfig(ctx)
	require.Error(t, crypt.Set(pinnedCtx, "blocked.age", []byte("nope")), "Set must fail closed when .age-recipients hash pin mismatches")
	assert.False(t, crypt.Exists(ctx, "blocked.age"))
}

func TestMoveCopyAndLinkRefCountAndRace(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, storePath := newTestCryptFS(ctx, t, td)
	require.NoError(t, crypt.Set(ctx, "src/one.age", []byte("payload")))
	srcID := crypt.mappings["src/one.age"]

	require.NoError(t, crypt.Move(ctx, "src/one.age", "dst/copy.age", false))
	assert.True(t, crypt.Exists(ctx, "src/one.age"))
	assert.True(t, crypt.Exists(ctx, "dst/copy.age"))
	copyID := crypt.mappings["dst/copy.age"]
	assert.NotEqual(t, srcID, copyID)

	gotSrc, err := crypt.Get(ctx, "src/one.age")
	require.NoError(t, err)
	assert.Equal(t, []byte("payload"), gotSrc)
	gotCopy, err := crypt.Get(ctx, "dst/copy.age")
	require.NoError(t, err)
	assert.Equal(t, []byte("payload"), gotCopy)

	require.NoError(t, crypt.Link(ctx, "src/one.age", "links/alias1.age"))
	require.NoError(t, crypt.Link(ctx, "src/one.age", "links/alias2.age"))
	assert.Equal(t, srcID, crypt.mappings["links/alias1.age"])

	_, isLinkCopy, err := crypt.LinkTarget(ctx, "dst/copy.age")
	require.NoError(t, err)
	assert.False(t, isLinkCopy)
	target, isLinkAlias, err := crypt.LinkTarget(ctx, "src/one.age")
	require.NoError(t, err)
	assert.True(t, isLinkAlias)
	assert.Equal(t, "links/alias1.age", target)

	require.NoError(t, crypt.Move(ctx, "links/alias2.age", "moved/alias2.age", true))
	assert.FileExists(t, filepath.Join(storePath, srcID))
	gotAlias, err := crypt.Get(ctx, "links/alias1.age")
	require.NoError(t, err)
	assert.Equal(t, []byte("payload"), gotAlias)

	require.NoError(t, crypt.Delete(ctx, "links/alias1.age"))
	assert.FileExists(t, filepath.Join(storePath, srcID))

	require.NoError(t, crypt.Delete(ctx, "src/one.age"))
	assert.NoFileExists(t, filepath.Join(storePath, srcID))

	require.NoError(t, crypt.Set(ctx, "race/base.age", []byte("race-val")))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			_ = crypt.Link(ctx, "race/base.age", fmt.Sprintf("race/link-%d.age", idx))
		}(i)
		go func() {
			defer wg.Done()
			_, _ = crypt.Get(ctx, "race/base.age")
			_, _ = crypt.List(ctx, "race")
			_, _, _ = crypt.LinkTarget(ctx, "race/base.age")
		}()
	}
	wg.Wait()
}

func TestPruneAndAddAndPullReload(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithGitInit(ctx, true)
	ctx = ctxutil.WithUsername(ctx, "test")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, storePath := newTestCryptFS(ctx, t, td)
	require.NoError(t, crypt.Set(ctx, "team/a.age", []byte("a")))
	require.NoError(t, crypt.Set(ctx, "team/b.age", []byte("b")))
	require.NoError(t, crypt.Set(ctx, "keep/c.age", []byte("c")))
	require.NoError(t, crypt.Link(ctx, "team/b.age", "keep/shared.age"))

	idA := crypt.mappings["team/a.age"]
	idB := crypt.mappings["team/b.age"]
	idC := crypt.mappings["keep/c.age"]

	require.NoError(t, crypt.Add(ctx, filepath.Join(storePath, "team/a.age"), "team/b.age", "keep/c.age", ".age-recipients"))
	require.NoError(t, crypt.Commit(ctx, "add initial"))

	require.Error(t, crypt.Prune(ctx, ""))
	require.Error(t, crypt.Prune(ctx, "."))

	require.NoError(t, crypt.Prune(ctx, "team"))
	assert.False(t, crypt.Exists(ctx, "team/a.age"))
	assert.False(t, crypt.Exists(ctx, "team/b.age"))
	assert.True(t, crypt.Exists(ctx, "keep/c.age"))
	assert.True(t, crypt.Exists(ctx, "keep/shared.age"))
	assert.NoFileExists(t, filepath.Join(storePath, idA))
	assert.FileExists(t, filepath.Join(storePath, idB))
	assert.FileExists(t, filepath.Join(storePath, idC))

	other, err := newCrypt(ctx, crypt.sub)
	require.NoError(t, err)
	require.NoError(t, other.Set(ctx, "remote/new.age", []byte("from-remote")))

	pullCrypt := &Crypt{
		sub:            &noopPullStorage{Storage: crypt.sub},
		crypto:         crypt.crypto,
		path:           crypt.path,
		mappings:       map[string]string{"keep/c.age": idC},
		pendingDeleted: make(map[string]string),
	}
	assert.False(t, pullCrypt.Exists(ctx, "remote/new.age"))
	require.NoError(t, pullCrypt.Pull(ctx, "", ""))
	assert.True(t, pullCrypt.Exists(ctx, "remote/new.age"))
	got, err := pullCrypt.Get(ctx, "remote/new.age")
	require.NoError(t, err)
	assert.Equal(t, []byte("from-remote"), got)
}

type noopPullStorage struct {
	backend.Storage
}

func (n *noopPullStorage) Pull(context.Context, string, string) error {
	return nil
}

func TestPathToNameSymlinkAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink alias test")
	}

	base := t.TempDir()
	realStore := filepath.Join(base, "real", ".store")
	require.NoError(t, os.MkdirAll(realStore, 0o700))

	linkParent := filepath.Join(base, "alias")
	require.NoError(t, os.Symlink(filepath.Join(base, "real"), linkParent))

	c := &Crypt{path: realStore}
	aliasedSecret := filepath.Join(linkParent, ".store", "team", "a.age")
	assert.Equal(t, "team/a.age", c.pathToName(aliasedSecret))
}
