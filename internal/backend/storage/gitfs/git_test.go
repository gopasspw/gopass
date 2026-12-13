package gitfs

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddUsesLiteralPaths(t *testing.T) {
	ctx := ctxutil.WithGitInit(config.NewContextInMemory(), true)
	g, err := Init(ctx, t.TempDir(), "Test", "test@example.org")
	require.NoError(t, err)
	require.NoError(t, g.Set(ctx, "account[1].gpg", []byte("intended ciphertext")))
	require.NoError(t, g.Set(ctx, "account1.gpg", []byte("unrelated ciphertext")))
	require.NoError(t, g.Add(ctx, "account[1].gpg"))

	out, _, err := g.captureCmd(ctx, "testIndex", "diff", "--cached", "--name-only")
	require.NoError(t, err)
	assert.Equal(t, "account[1].gpg\n", string(out))
}

func TestWithMSYSNoGlob(t *testing.T) {
	assert.Equal(t, []string{"FOO=bar", "MSYS=noglob"}, withMSYSNoGlob([]string{"FOO=bar"}))
	assert.Equal(t, []string{"MSYS=noglob"}, withMSYSNoGlob([]string{"MSYS="}))
	assert.Equal(t, []string{"msys=winsymlinks:nativestrict noglob"}, withMSYSNoGlob([]string{"msys=winsymlinks:nativestrict"}))
	assert.Equal(t, []string{"MSYS=winsymlinks:nativestrict noglob"}, withMSYSNoGlob([]string{"MSYS=winsymlinks:nativestrict noglob"}))
}

func TestGit(t *testing.T) {
	td := t.TempDir()

	gitdir := filepath.Join(td, "git")
	require.NoError(t, os.Mkdir(gitdir, 0o755))
	gitdir2 := filepath.Join(td, "git2")
	require.NoError(t, os.Mkdir(gitdir2, 0o755))

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	t.Run("init new repo", func(t *testing.T) {
		git, err := Init(ctx, gitdir, "Dead Beef", "dead.beef@example.org")
		require.NoError(t, err)
		require.NotNil(t, git)

		sv := git.Version(ctx)
		assert.NotEmpty(t, sv.String())

		assert.True(t, git.IsInitialized())
		tf := filepath.Join(gitdir, "some-file")
		require.NoError(t, os.WriteFile(tf, []byte("foobar"), 0o644))
		require.NoError(t, git.Add(ctx, "some-file"))
		assert.True(t, git.HasStagedChanges(ctx))
		require.NoError(t, git.Commit(ctx, "added some-file"))
		assert.False(t, git.HasStagedChanges(ctx))

		require.Error(t, git.Push(ctx, "origin", "master"))
		require.Error(t, git.Pull(ctx, "origin", "master"))
	})

	t.Run("open existing repo", func(t *testing.T) {
		git, err := New(gitdir)
		require.NoError(t, err)
		require.NotNil(t, git)
		assert.Equal(t, "gitfs", git.Name())
		require.NoError(t, git.AddRemote(ctx, "foo", "file:///tmp/foo"))
		require.NoError(t, git.RemoveRemote(ctx, "foo"))
		require.Error(t, git.RemoveRemote(ctx, "foo"))
	})

	t.Run("clone existing repo", func(t *testing.T) {
		git, err := Clone(ctx, gitdir, gitdir2, "", "")
		require.NoError(t, err)
		require.NotNil(t, git)
		assert.Equal(t, "gitfs", git.Name())

		tf := filepath.Join(gitdir2, "some-other-file")
		require.NoError(t, os.WriteFile(tf, []byte("foobar"), 0o644))
		require.NoError(t, git.Add(ctx, "some-other-file"))
		require.NoError(t, git.Commit(ctx, "added some-other-file"))

		revs, err := git.Revisions(ctx, "some-other-file")
		require.NoError(t, err)
		assert.Len(t, revs, 1)

		content, err := git.GetRevision(ctx, "some-other-file", revs[0].Hash)
		require.NoError(t, err)
		assert.Equal(t, "foobar", string(content))
	})
}

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      string
		sv      semver.Version
		wantErr bool
	}{
		{
			name:    "empty",
			in:      "",
			wantErr: true,
		},
		{
			name:    "invalid",
			in:      "foo",
			wantErr: true,
		},
		{
			name: "valid",
			in:   "2.30.0",
			sv:   semver.MustParse("2.30.0"),
		},
		{
			name: "invalid-recovered", // GH-2686
			in:   "2.42.0.windows.2",
			sv:   semver.MustParse("2.42.0"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sv, err := parseVersion(tc.in)
			assert.Equal(t, tc.sv, sv)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestInitWithSetupRemoteSuppressesCommit verifies that Init does not create
// an automatic commit when HasSetupRemote is set in the context.
func TestInitWithSetupRemoteSuppressesCommit(t *testing.T) {
	td := t.TempDir()
	gitdir := filepath.Join(td, "git-no-commit")
	require.NoError(t, os.Mkdir(gitdir, 0o755))

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithSetupRemote(ctx, "https://example.com/repo.git")

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() { out.Stdout = os.Stdout }()

	// Create a file so there would be staged changes to commit.
	tf := filepath.Join(gitdir, "password")
	require.NoError(t, os.WriteFile(tf, []byte("hunter2\n"), 0o644))

	git, err := Init(ctx, gitdir, "Test User", "test@example.com")
	require.NoError(t, err)
	require.NotNil(t, git)

	// With the flag set, the commit must have been suppressed.
	// The staged file should still be outstanding (no commit was made).
	assert.True(t, git.HasStagedChanges(ctx), "expected staged changes to remain when setup remote suppresses commit")
}

// TestInitWithoutSetupRemoteCreatesCommit verifies the existing (default)
// behaviour: Init still creates the initial commit when no setup remote is set.
func TestInitWithoutSetupRemoteCreatesCommit(t *testing.T) {
	td := t.TempDir()
	gitdir := filepath.Join(td, "git-with-commit")
	require.NoError(t, os.Mkdir(gitdir, 0o755))

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() { out.Stdout = os.Stdout }()

	// Create a file so there are staged changes.
	tf := filepath.Join(gitdir, "password")
	require.NoError(t, os.WriteFile(tf, []byte("hunter2\n"), 0o644))

	git, err := Init(ctx, gitdir, "Test User", "test@example.com")
	require.NoError(t, err)
	require.NotNil(t, git)

	// Without the flag the initial commit should have been created.
	assert.False(t, git.HasStagedChanges(ctx), "expected no staged changes after automatic commit")
}

func TestListRemoteBranches(t *testing.T) {
	td := t.TempDir()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() { out.Stdout = os.Stdout }()

	// Create an empty bare remote.
	emptyBare := filepath.Join(td, "empty.git")
	cmd := exec.CommandContext(ctx, "git", "init", "--bare", emptyBare)
	require.NoError(t, cmd.Run())

	// Create a local repo pointing to the empty bare remote.
	localDir := filepath.Join(td, "local")
	require.NoError(t, os.Mkdir(localDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(localDir, "secret"), []byte("val\n"), 0o644))

	g, err := Init(ctx, localDir, "Test User", "test@example.com")
	require.NoError(t, err)
	require.NoError(t, g.AddRemote(ctx, "origin", emptyBare))

	branches, err := g.ListRemoteBranches(ctx, "origin")
	require.NoError(t, err)
	assert.Empty(t, branches)

	// Create a non-empty bare remote with a "main" branch.
	popBare := filepath.Join(td, "populated.git")
	cmd = exec.CommandContext(ctx, "git", "init", "--bare", popBare)
	require.NoError(t, cmd.Run())

	seedDir := filepath.Join(td, "seed")
	require.NoError(t, os.Mkdir(seedDir, 0o755))
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Seed"},
		{"config", "user.email", "seed@example.com"},
	} {
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = seedDir
		require.NoError(t, c.Run())
	}
	require.NoError(t, os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("hello\n"), 0o644))
	for _, args := range [][]string{
		{"add", "README.md"},
		{"commit", "-m", "initial"},
		{"remote", "add", "origin", popBare},
		{"push", "origin", "main"},
	} {
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = seedDir
		require.NoError(t, c.Run())
	}

	require.NoError(t, g.AddRemote(ctx, "populated", popBare))
	branches, err = g.ListRemoteBranches(ctx, "populated")
	require.NoError(t, err)
	assert.Equal(t, []string{"main"}, branches)

	// NoNetwork skips remote inspection.
	branches, err = g.ListRemoteBranches(ctxutil.WithNoNetwork(ctx, true), "populated")
	require.NoError(t, err)
	assert.Nil(t, branches)
}

// TestCloneGitattributesLink verifies that a .gitattributes link in a cloned
// repo is never written through: it is replaced by a regular file, whether it
// points into the store or out of it.
func TestCloneGitattributesLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}

	for _, tc := range []struct {
		name   string
		target string
	}{
		{name: "inside the store", target: "canary"},
		{name: "outside the store", target: filepath.Join("..", "canary")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			td := t.TempDir()
			t.Setenv("GOPASS_HOMEDIR", td)

			ctx := config.NewContextInMemory()
			ctx = ctxutil.WithAlwaysYes(ctx, true)
			ctx = ctxutil.WithGitInit(ctx, true)

			prevOut := out.Stdout
			out.Stdout = &bytes.Buffer{}
			t.Cleanup(func() {
				out.Stdout = prevOut
			})

			remoteDir := filepath.Join(td, "remote")
			require.NoError(t, os.Mkdir(remoteDir, 0o755))
			remote, err := Init(ctx, remoteDir, "Dead Beef", "dead.beef@example.org")
			require.NoError(t, err)

			// The same relative target resolves to a canary in every clone.
			for _, dir := range []string{td, remoteDir} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "canary"), []byte("keep"), 0o600))
			}
			attributes := filepath.Join(remoteDir, ".gitattributes")
			require.NoError(t, os.Remove(attributes))
			require.NoError(t, os.Symlink(tc.target, attributes))
			require.NoError(t, remote.Add(ctx, ".gitattributes", "canary"))
			require.NoError(t, remote.Commit(ctx, "link"))

			localDir := filepath.Join(td, "local")
			_, err = Clone(ctx, remoteDir, localDir, "Dead Beef", "dead.beef@example.org")

			for _, canary := range []string{filepath.Join(td, "canary"), filepath.Join(localDir, "canary")} {
				content, readErr := os.ReadFile(canary)
				require.NoError(t, readErr)
				assert.Equal(t, "keep", string(content), canary)
			}

			require.NoError(t, err)

			fi, err := os.Lstat(filepath.Join(localDir, ".gitattributes"))
			require.NoError(t, err)
			assert.True(t, fi.Mode().IsRegular(), ".gitattributes must be a regular file")
		})
	}
}
