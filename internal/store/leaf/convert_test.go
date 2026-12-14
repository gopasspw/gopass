package leaf

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// prefixCrypto rejects ciphertext without the "enc:" prefix, so a blob that
// is not a secret (such as a symlink target) fails to decrypt as with gpg.
type prefixCrypto struct {
	*plain.Mocker
}

func (prefixCrypto) Decrypt(_ context.Context, ciphertext []byte) ([]byte, error) {
	content, ok := bytes.CutPrefix(ciphertext, []byte("enc:"))
	if !ok {
		return nil, errors.New("no valid ciphertext")
	}

	return content, nil
}

type convertTestRepo struct {
	t   *testing.T
	dir string
}

func (r convertTestRepo) commit(date, msg string) {
	r.t.Helper()

	r.run(date, "add", "-A")
	r.run(date, "commit", "-q", "-m", msg)
}

// run runs git with a fixed identity and, when date is set, fixed author and
// committer dates (seconds since the epoch).
func (r convertTestRepo) run(date string, args ...string) {
	r.t.Helper()

	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.org",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.org")
	if date != "" {
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE=@"+date+" +0000", "GIT_COMMITTER_DATE=@"+date+" +0000")
	}
	buf, err := cmd.CombinedOutput()
	require.NoError(r.t, err, string(buf))
}

func (r convertTestRepo) write(name, content string) {
	r.t.Helper()

	fn := filepath.Join(r.dir, name)
	require.NoError(r.t, os.MkdirAll(filepath.Dir(fn), 0o700))
	require.NoError(r.t, os.WriteFile(fn, []byte(content), 0o600))
}

func newConvertTestRepo(t *testing.T) (context.Context, convertTestRepo) {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}

	tmp := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tmp)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "true")

	r := convertTestRepo{t: t, dir: filepath.Join(tmp, "store")}
	require.NoError(t, os.MkdirAll(r.dir, 0o700))
	r.run("", "init", "-q")
	r.write(plain.IDFile, "0xDEADBEEF\n")
	r.commit("1700000000", "init")

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithTerminal(ctx, false)

	return ctx, r
}

func convertTestStore(ctx context.Context, t *testing.T, dir string, sb backend.StorageBackend) *Store {
	t.Helper()

	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, sb)
	s, err := New(ctx, "", dir)
	require.NoError(t, err)
	require.Equal(t, sb.String(), s.Storage().Name())
	s.crypto = prefixCrypto{Mocker: plain.New()}

	return s
}

func readConverted(t *testing.T, dir, name string) string {
	t.Helper()

	buf, err := os.ReadFile(filepath.Join(dir+"-autoconvert", name+"."+plain.Ext))
	require.NoError(t, err)

	return strings.TrimSpace(string(buf))
}

func TestConvertSameSecondKeepsNewestHead(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/rev.txt", "enc:old")
	r.commit("1700000100", "add e/rev")
	r.write("e/rev.txt", "enc:new")
	r.commit("1700000100", "edit e/rev")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	assert.Equal(t, "new", readConverted(t, r.dir, "e/rev"))
}

func TestConvertSkipsOldSymlinkRevision(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	buf := &bytes.Buffer{}
	out.Stderr = buf
	defer func() {
		out.Stderr = os.Stderr
	}()

	r.write("e/target.txt", "enc:target")
	require.NoError(t, os.Symlink("target.txt", filepath.Join(r.dir, "e/alias.txt")))
	r.commit("1700000100", "link e/alias")
	require.NoError(t, os.Remove(filepath.Join(r.dir, "e/alias.txt")))
	r.commit("1700000200", "remove link")
	r.write("e/alias.txt", "enc:alias")
	r.commit("1700000300", "add e/alias")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	assert.Equal(t, "alias", readConverted(t, r.dir, "e/alias"))
	assert.Contains(t, buf.String(), "Skipped 1 old revision(s) of e/alias")
}

func TestConvertFailsOnUnreadableNewestRevision(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/rev.txt", "enc:old")
	r.commit("1700000100", "add e/rev")
	r.write("e/rev.txt", "not a secret")
	r.commit("1700000200", "break e/rev")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.Error(t, s.Convert(ctx, backend.Plain, backend.FS, false))
}

func TestConvertKeepsMergedHeadOnGoGit(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/rev.txt", "enc:base")
	r.commit("1700000100", "add e/rev")
	r.run("", "checkout", "-q", "-b", "side")
	r.write("e/rev.txt", "enc:side")
	r.commit("1700000300", "side value")
	r.run("", "checkout", "-q", "-")
	r.write("e/rev.txt", "enc:main")
	r.commit("1700000200", "main value")
	r.run("", "merge", "-q", "-s", "ours", "side", "-m", "merge side, keep main")

	s := convertTestStore(ctx, t, r.dir, backend.GoGit)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	assert.Equal(t, "main", readConverted(t, r.dir, "e/rev"))
}

func TestConvertSkipsDeletionQuietly(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	buf := &bytes.Buffer{}
	out.Stderr = buf
	defer func() {
		out.Stderr = os.Stderr
	}()

	r.write("e/rev.txt", "enc:first")
	r.commit("1700000100", "add e/rev")
	require.NoError(t, os.Remove(filepath.Join(r.dir, "e/rev.txt")))
	r.commit("1700000200", "remove e/rev")
	r.write("e/rev.txt", "enc:second")
	r.commit("1700000300", "add e/rev again")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	assert.Equal(t, "second", readConverted(t, r.dir, "e/rev"))
	assert.NotContains(t, buf.String(), "Skipped")
}

func TestConvertKeepsMalformedLegacyHeader(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/mime.txt", "enc:GOPASS-SECRET-1.0\nnot a header line\n\nbody\n")
	r.commit("1700000100", "add e/mime")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	assert.Contains(t, readConverted(t, r.dir, "e/mime"), "body")
}

func TestConvertWritesUncommittedEntry(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/new.txt", "enc:uncommitted")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	assert.Equal(t, "uncommitted", readConverted(t, r.dir, "e/new"))
}

func TestConvertKeepsEntryWithoutNewline(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/token.txt", "enc:abcdefghij")
	r.commit("1700000100", "add e/token")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, false))
	buf, err := os.ReadFile(filepath.Join(r.dir+"-autoconvert", "e/token."+plain.Ext))
	require.NoError(t, err)
	assert.Equal(t, "abcdefghij", string(buf))
}

func TestReencryptKeepsEntryWithoutNewline(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/token.txt", "enc:abcdefghij")
	r.commit("1700000100", "add e/token")

	for _, v := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(v, "test")
	}
	for _, v := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(v, "test@example.org")
	}

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.reencrypt(ctxutil.WithCommitMessage(ctx, "re-encrypt")))
	buf, err := os.ReadFile(filepath.Join(r.dir, "e/token."+plain.Ext))
	require.NoError(t, err)
	assert.Equal(t, "abcdefghij", string(buf))
}

// failingMoveStorage makes the direct move fail so Copy and Move fall back to
// decrypting and re-encrypting the entry.
type failingMoveStorage struct {
	backend.Storage
}

func (failingMoveStorage) Move(context.Context, string, string, bool) error {
	return errors.New("direct move disabled")
}

func TestCopyMoveFallbackKeepsBytes(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/token.txt", "enc:abcdefghij")
	r.commit("1700000100", "add e/token")

	s := convertTestStore(ctx, t, r.dir, backend.FS)
	s.storage = failingMoveStorage{Storage: s.storage}

	require.NoError(t, s.Copy(ctx, "e/token", "c/token"))
	require.NoError(t, s.Move(ctx, "e/token", "m/token"))

	for _, name := range []string{"c/token", "m/token"} {
		buf, err := os.ReadFile(filepath.Join(r.dir, name+"."+plain.Ext))
		require.NoError(t, err)
		assert.Equal(t, "abcdefghij", string(buf), name)
	}
	assert.NoFileExists(t, filepath.Join(r.dir, "e/token."+plain.Ext))
}

func TestReencryptRewritesMalformedLegacyHeader(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/mime.txt", "enc:GOPASS-SECRET-1.0\nnot a header line\n\nbody\n")
	r.commit("1700000100", "add e/mime")
	for _, v := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(v, "test")
	}
	for _, v := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(v, "test@example.org")
	}

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.reencrypt(ctxutil.WithCommitMessage(ctx, "re-encrypt")))
	buf, err := os.ReadFile(filepath.Join(r.dir, "e/mime."+plain.Ext))
	require.NoError(t, err)
	assert.Equal(t, "GOPASS-SECRET-1.0\nnot a header line\n\nbody\n", string(buf), "the entry must be re-encrypted, not left as it was")
}

func TestConvertMoveKeepsOriginalAsBackup(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/token.txt", "enc:abc")
	r.commit("1700000100", "add e/token")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.NoError(t, s.Convert(ctx, backend.Plain, backend.FS, true))

	cfg, _ := config.FromContext(ctx)
	assert.Equal(t, "plain", cfg.GetGlobal(BackendKey(r.dir, "crypto")), "recorded crypto backend")
	assert.Empty(t, cfg.GetGlobal(BackendKey(r.dir+"-autoconvert", "crypto")), "recorded crypto backend of the temporary store")

	buf, err := os.ReadFile(filepath.Join(r.dir, "e/token.txt"))
	require.NoError(t, err)
	assert.Equal(t, "abc", string(buf))
	buf, err = os.ReadFile(filepath.Join(r.dir+"-backup", "e/token.txt"))
	require.NoError(t, err)
	assert.Equal(t, "enc:abc", string(buf))
	assert.DirExists(t, filepath.Join(r.dir+"-backup", ".git"))
}

func TestConvertMoveRefusesExistingBackup(t *testing.T) {
	ctx, r := newConvertTestRepo(t)

	r.write("e/token.txt", "enc:abc")
	r.commit("1700000100", "add e/token")
	backup := convertTestRepo{t: t, dir: r.dir + "-backup"}
	backup.write("e/token.txt", "enc:original")

	s := convertTestStore(ctx, t, r.dir, backend.GitFS)
	require.ErrorContains(t, s.Convert(ctx, backend.Plain, backend.FS, true), r.dir+"-backup")

	buf, err := os.ReadFile(filepath.Join(backup.dir, "e/token.txt"))
	require.NoError(t, err)
	assert.Equal(t, "enc:original", string(buf))
	buf, err = os.ReadFile(filepath.Join(r.dir, "e/token.txt"))
	require.NoError(t, err)
	assert.Equal(t, "enc:abc", string(buf))
	assert.NoDirExists(t, r.dir+"-autoconvert")
}
