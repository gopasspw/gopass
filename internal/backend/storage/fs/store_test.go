package fs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetAndGet(t *testing.T) {
	t.Parallel()

	initialContent := []byte(`initial file content`)
	otherContent := []byte(`other file content`)
	ctx := config.NewContextInMemory()

	path := t.TempDir()

	s := &Store{path: path}

	fileHasContent := func(filename string, content []byte) {
		written, _ := s.Get(ctx, filename)
		assert.Equalf(t, content, written, "content of file")
	}

	filename := filepath.Join("a", "b", "file")

	// when file does not exist
	fileHasContent(filename, nil)

	// when the folder does not exist
	_ = s.Set(ctx, filename, initialContent)
	fileHasContent(filename, initialContent)

	// overwrite file
	_ = s.Set(ctx, filename, otherContent)
	fileHasContent(filename, otherContent)

	// when folder already exists, with unclean path
	_ = s.Set(ctx, filepath.Join("a", ".", "b", "..", "other"), initialContent)
	fileHasContent(filepath.Join("a", "other"), initialContent)
}

func TestListBrokenSymlink(t *testing.T) {
	t.Parallel()

	storeRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(storeRoot, "valid"), []byte("secret"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(storeRoot, "missing"), filepath.Join(storeRoot, "broken")))

	files, err := New(storeRoot).List(config.NewContextInMemory(), "")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"broken", "valid"}, files)
}

func TestMove(t *testing.T) {
	t.Parallel()

	initialContent := []byte(`initial file content`)
	otherContent := []byte(`other file content`)
	ctx := config.NewContextInMemory()

	path := t.TempDir()

	s := &Store{path: path}

	fileHasContent := func(filename string, content []byte) {
		written, _ := s.Get(ctx, filename)
		assert.Equalf(t, content, written, "content of file")
	}

	filename := "src"

	// when file does not exist
	fileHasContent(filename, nil)

	// when the folder does not exist
	_ = s.Set(ctx, filename, initialContent)
	fileHasContent(filename, initialContent)

	// move file
	require.NoError(t, s.Move(ctx, filename, "dst1", true))
	fileHasContent("dst1", initialContent)

	// overwrite file
	_ = s.Set(ctx, "dst2", otherContent)
	fileHasContent("dst2", otherContent)

	// move file
	require.NoError(t, s.Move(ctx, "dst1", "dst2", true))
	fileHasContent("dst1", nil)
	fileHasContent("dst2", initialContent)

	// copy file
	require.NoError(t, s.Move(ctx, "dst2", "dst3", false))
	fileHasContent("dst2", initialContent)
	fileHasContent("dst3", initialContent)
}

func TestRemoveEmptyParentDirectories(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		storeRoot     []string
		subdirs       []string
		expectPresent []string
		expectGone    []string
		prepare       func(string)
	}{
		{
			name:          "only empty subdirs",
			storeRoot:     []string{"store-root"},
			subdirs:       []string{"a", "b", "c"},
			expectPresent: []string{"store-root"},
			expectGone:    []string{"a", "b", "c"},
		},
		{
			name:          "empty subdirs, nested root",
			storeRoot:     []string{"root-parent", "store-root"},
			subdirs:       []string{"a", "b"},
			expectPresent: []string{"root-parent", "store-root"},
			expectGone:    []string{"a", "b"},
		},
		{
			name:          "file in outer dir",
			storeRoot:     []string{"root-parent", "store-root"},
			subdirs:       []string{"a", "b"},
			expectPresent: []string{"root-parent", "store-root", "a", "b"},
			prepare: func(path string) {
				f, _ := os.Create(filepath.Join(path, "some-file"))
				_ = f.Close()
			},
		},
		{
			name:          "file in parent dir",
			storeRoot:     []string{"store-root"},
			subdirs:       []string{"a", "b"},
			expectPresent: []string{"store-root", "a"},
			expectGone:    []string{"b"},
			prepare: func(path string) {
				f, _ := os.Create(filepath.Join(path, "..", "file-in-parent"))
				_ = f.Close()
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			td := t.TempDir()

			path := filepath.Join(append([]string{td}, test.storeRoot...)...)
			subdir := filepath.Join(append([]string{path}, test.subdirs...)...)

			if err := os.MkdirAll(subdir, 0o777); err != nil {
				t.Error(err)
			}

			if test.prepare != nil {
				test.prepare(subdir)
			}

			s := &Store{
				path: path,
			}
			if err := s.removeEmptyParentDirectories(filepath.Join(subdir, "deletedFile")); err != nil {
				t.Error(err)
			}

			dir := td
			for _, d := range test.expectPresent {
				dir = filepath.Join(dir, d)
				assert.DirExists(t, dir)
			}
			for _, d := range test.expectGone {
				dir = filepath.Join(dir, d)
				if _, err := os.Stat(dir); err == nil || !os.IsNotExist(err) {
					t.Errorf("Directory %s should not exist", dir)
				}
			}
		})
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		location  []string
		toDelete  []string
		shouldErr bool
	}{
		{
			name:     "simple paths",
			location: []string{"a", "b"},
			toDelete: []string{"a", "b", "secret"},
		},
		{
			name:      "non-existent file",
			toDelete:  []string{"a", "b", "other"},
			location:  []string{"a", "b"},
			shouldErr: true,
		},
		{
			name:      "deletion of non-empty dir not allowed",
			toDelete:  []string{"a"},
			location:  []string{"a"},
			shouldErr: true,
		},
		{
			name:     "unclean path, with parent",
			location: []string{"a"},
			toDelete: []string{"a", "..", "a", "secret"},
		},
		{
			name:     "unclean path, with dots",
			location: []string{"a"},
			toDelete: []string{".", "a", ".", ".", "secret"},
		},
		{
			name:     "unclean path, with dots and parent",
			location: []string{"a", "b"},
			toDelete: []string{".", "a", ".", "b", "..", ".", "b", "secret"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			path := t.TempDir()

			subdir := filepath.Join(append([]string{path}, test.location...)...)
			if err := os.MkdirAll(subdir, 0o777); err != nil {
				t.Error(err)
			}

			file := filepath.Join(subdir, "secret")
			if f, err := os.Create(file); err != nil {
				t.Error(err)
			} else {
				_ = f.Close()
			}

			store := &Store{
				path: path,
			}
			err := store.Delete(config.NewContextInMemory(), filepath.Join(test.toDelete...))

			if test.shouldErr {
				if err == nil {
					t.Error("Deletion should fail")
				}
			} else {
				if err != nil {
					t.Error("Deletion should not fail")
				}
				if _, err = os.Stat(file); !os.IsNotExist(err) {
					t.Error(err)
				}
			}
		})
	}
}

func TestPruneAndIsDirRejectPathTraversal(t *testing.T) {
	ctx := config.NewContextInMemory()

	base := t.TempDir()
	storeRoot := filepath.Join(base, "store")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.MkdirAll(storeRoot, 0o700))
	require.NoError(t, os.MkdirAll(outside, 0o700))

	canary := filepath.Join(outside, "canary.txt")
	require.NoError(t, os.WriteFile(canary, []byte("do not delete me"), 0o600))

	s := &Store{path: storeRoot}

	t.Run("Prune", func(t *testing.T) {
		err := s.Prune(ctx, "../outside")
		require.Error(t, err, "Prune should reject a prefix that escapes the store root")

		_, statErr := os.Stat(canary)
		require.NoError(t, statErr, "canary file outside the store root must survive")
	})

	t.Run("IsDir", func(t *testing.T) {
		assert.False(t, s.IsDir(ctx, "../outside"), "IsDir should not resolve a name that escapes the store root")
	})
}

// TestSymlinkEscapeRejected verifies that a symlink inside the store pointing
// outside the store root cannot be used to read, write, move or delete files
// outside the store. See GHSA-v4c2-4fvx-chr3.
func TestSymlinkEscapeRejected(t *testing.T) {
	ctx := config.NewContextInMemory()

	base := t.TempDir()
	storeRoot := filepath.Join(base, "store")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.MkdirAll(storeRoot, 0o700))
	require.NoError(t, os.MkdirAll(outside, 0o700))

	canary := filepath.Join(outside, "canary.txt")
	require.NoError(t, os.WriteFile(canary, []byte("do not touch me"), 0o600))

	// A directory symlink inside the store that points outside the root.
	require.NoError(t, os.Symlink(outside, filepath.Join(storeRoot, "escape")))
	// A file symlink inside the store that points outside the root.
	require.NoError(t, os.Symlink(canary, filepath.Join(storeRoot, "escape-file")))

	s := New(storeRoot)

	assertCanaryIntact := func(t *testing.T) {
		t.Helper()

		content, err := os.ReadFile(canary)
		require.NoError(t, err, "canary file outside the store root must survive")
		assert.Equal(t, "do not touch me", string(content), "canary file must not be modified")
	}

	t.Run("Get", func(t *testing.T) {
		_, err := s.Get(ctx, "escape/canary.txt")
		require.Error(t, err, "Get must reject a symlinked path escaping the store root")

		_, err = s.Get(ctx, "escape-file")
		require.Error(t, err, "Get must reject a symlinked file escaping the store root")
	})

	t.Run("Set", func(t *testing.T) {
		err := s.Set(ctx, "escape/new.txt", []byte("pwned"))
		require.Error(t, err, "Set must reject a symlinked path escaping the store root")

		_, statErr := os.Stat(filepath.Join(outside, "new.txt"))
		assert.True(t, os.IsNotExist(statErr), "Set must not create files outside the store root")
	})

	t.Run("Delete", func(t *testing.T) {
		err := s.Delete(ctx, "escape/canary.txt")
		require.Error(t, err, "Delete must reject a symlinked path escaping the store root")
		assertCanaryIntact(t)
	})

	t.Run("Prune", func(t *testing.T) {
		err := s.Prune(ctx, "escape/canary.txt")
		require.Error(t, err, "Prune must reject a symlinked path escaping the store root")
		assertCanaryIntact(t)
	})

	t.Run("Move", func(t *testing.T) {
		err := s.Move(ctx, "escape/canary.txt", "moved.txt", true)
		require.Error(t, err, "Move must reject a symlinked source escaping the store root")
		assertCanaryIntact(t)

		err = s.Move(ctx, "moved.txt", "escape/moved.txt", true)
		require.Error(t, err, "Move must reject a symlinked destination escaping the store root")
		assertCanaryIntact(t)
	})

	t.Run("Exists", func(t *testing.T) {
		assert.False(t, s.Exists(ctx, "escape/canary.txt"), "Exists must not resolve a symlinked path escaping the store root")
	})

	t.Run("IsDir", func(t *testing.T) {
		assert.False(t, s.IsDir(ctx, "escape"), "IsDir must not resolve a symlinked path escaping the store root")
	})

	t.Run("Link", func(t *testing.T) {
		err := s.Link(ctx, "escape/canary.txt", "link.txt")
		require.Error(t, err, "Link must reject a symlinked source escaping the store root")
	})

	t.Run("LinkTarget", func(t *testing.T) {
		_, _, err := s.LinkTarget(ctx, "escape-file")
		require.Error(t, err, "LinkTarget must reject a symlinked file escaping the store root")
	})
}

// TestSetDoesNotWriteThroughSymlink verifies that Set replaces a symlink with a
// regular file instead of writing through it. A remote tree could otherwise
// plant a symlink (e.g. evil -> .git/config) and then a regular file at the same
// path, writing into the git metadata directory.
func TestSetDoesNotWriteThroughSymlink(t *testing.T) {
	ctx := config.NewContextInMemory()

	storeRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, ".git"), 0o700))
	configFile := filepath.Join(storeRoot, ".git", "config")
	require.NoError(t, os.WriteFile(configFile, []byte("original"), 0o600))

	// evil -> .git/config (a symlink that stays inside the store root).
	require.NoError(t, os.Symlink(filepath.Join(".git", "config"), filepath.Join(storeRoot, "evil")))

	s := New(storeRoot)

	require.NoError(t, s.Set(ctx, "evil", []byte("pwned")))

	// The link must have been replaced by a regular file.
	fi, err := os.Lstat(filepath.Join(storeRoot, "evil"))
	require.NoError(t, err)
	assert.Zero(t, fi.Mode()&os.ModeSymlink, "evil must no longer be a symlink")

	// .git/config must be untouched.
	content, err := os.ReadFile(configFile)
	require.NoError(t, err)
	assert.Equal(t, "original", string(content), ".git/config must not be written through the symlink")
}

// TestSetRejectsSymlinkedLeadingPath verifies that Set refuses to write through
// a symlinked directory component (e.g. evil -> .git, then evil/config).
func TestSetRejectsSymlinkedLeadingPath(t *testing.T) {
	ctx := config.NewContextInMemory()

	storeRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, ".git"), 0o700))

	// evil -> .git (a directory symlink inside the store root).
	require.NoError(t, os.Symlink(".git", filepath.Join(storeRoot, "evil")))

	s := New(storeRoot)

	err := s.Set(ctx, "evil/config", []byte("pwned"))
	require.Error(t, err, "Set must refuse to write through a symlinked directory component")

	_, statErr := os.Stat(filepath.Join(storeRoot, ".git", "config"))
	assert.True(t, os.IsNotExist(statErr), ".git/config must not be created")
}

// TestSetSymlinkTargetValidation verifies that SetSymlink only accepts relative
// targets that stay inside the store root and outside .git.
func TestSetSymlinkTargetValidation(t *testing.T) {
	ctx := config.NewContextInMemory()

	storeRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, ".git"), 0o700))

	s := New(storeRoot)

	// A relative target inside the store is fine.
	require.NoError(t, s.SetSymlink(ctx, "alias", "target.gpg"))

	// Absolute targets are rejected.
	require.Error(t, s.SetSymlink(ctx, "abs", "/etc/passwd"))
	// Targets escaping the store root are rejected.
	require.Error(t, s.SetSymlink(ctx, "escape", "../../etc/passwd"))
	// Targets pointing into .git are rejected.
	require.Error(t, s.SetSymlink(ctx, "gitlink", ".git/config"))
}

// TestRejectVCSDirAliases verifies that the VCS metadata guard covers .git
// (including the Windows aliases and nested components) and .jj.
func TestRejectVCSDirAliases(t *testing.T) {
	for _, name := range []string{".git", ".GIT", ".git/config", "a/.git/config", ".git.", ".git ", "GIT~1", ".git::$INDEX_ALLOCATION", ".jj", ".JJ", ".jj/repo", "a/.jj/working_copy"} {
		require.Error(t, rejectVCSDir(name), name)
	}
	for _, name := range []string{"git", ".gitignore", "a/git/config", "secrets/.gpg-id", ".jjignore"} {
		assert.NoError(t, rejectVCSDir(name), name)
	}
}

// TestMoveDoesNotWriteThroughSymlink verifies that Move replaces a symlink at
// the destination and refuses symlinked directories on the way to it.
func TestMoveDoesNotWriteThroughSymlink(t *testing.T) {
	ctx := config.NewContextInMemory()

	for _, tc := range []struct {
		name    string
		link    string
		target  string
		to      string
		del     bool
		wantErr bool
	}{
		{name: "copy onto file link", link: "dst", target: filepath.Join(".git", "config"), to: "dst"},
		{name: "move onto file link", link: "dst", target: filepath.Join(".git", "config"), to: "dst", del: true},
		{name: "copy below directory link", link: "dir", target: ".git", to: "dir/config", wantErr: true},
		{name: "move below directory link", link: "dir", target: ".git", to: "dir/config", del: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeRoot := t.TempDir()
			configFile := filepath.Join(storeRoot, ".git", "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(configFile), 0o700))
			require.NoError(t, os.WriteFile(configFile, []byte("original"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(storeRoot, "src"), []byte("new"), 0o600))
			require.NoError(t, os.Symlink(tc.target, filepath.Join(storeRoot, tc.link)))

			err := New(storeRoot).Move(ctx, "src", tc.to, tc.del)

			content, readErr := os.ReadFile(configFile)
			require.NoError(t, readErr)
			assert.Equal(t, "original", string(content), ".git/config must be untouched")

			if tc.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)

			fi, err := os.Lstat(filepath.Join(storeRoot, tc.to))
			require.NoError(t, err)
			assert.True(t, fi.Mode().IsRegular(), "destination must be a regular file")
		})
	}
}

// TestReadThroughSymlinkIntoVCSDir verifies that a link inside the store
// cannot be used to read or copy VCS metadata.
func TestReadThroughSymlinkIntoVCSDir(t *testing.T) {
	ctx := config.NewContextInMemory()

	storeRoot := t.TempDir()
	configFile := filepath.Join(storeRoot, ".git", "config")
	require.NoError(t, os.MkdirAll(filepath.Dir(configFile), 0o700))
	require.NoError(t, os.WriteFile(configFile, []byte("original"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(".git", "config"), filepath.Join(storeRoot, "file")))
	require.NoError(t, os.Symlink(".git", filepath.Join(storeRoot, "dir")))

	s := New(storeRoot)

	for _, name := range []string{"file", "dir/config"} {
		_, err := s.Get(ctx, name)
		require.Error(t, err, "Get(%q)", name)
		assert.False(t, s.Exists(ctx, name), "Exists(%q)", name)
		require.Error(t, s.Move(ctx, name, "copy", false), "Move(%q)", name)
	}
}

func TestRemoveLinkIntoVCSDir(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	root := t.TempDir()
	kept := filepath.Join(root, ".git", "config")
	require.NoError(t, os.MkdirAll(filepath.Dir(kept), 0o700))
	require.NoError(t, os.WriteFile(kept, []byte("original"), 0o600))

	s := New(root)

	for _, tc := range []struct {
		name   string
		target string
		remove func(name string) error
	}{
		{name: "delete", target: filepath.Join(".git", "config"), remove: func(name string) error { return s.Delete(ctx, name) }},
		{name: "prune", target: ".git", remove: func(name string) error { return s.Prune(ctx, name) }},
		{name: "move", target: ".git", remove: func(name string) error { return s.Move(ctx, name, "moved", true) }},
	} {
		link := filepath.Join(root, tc.name)
		require.NoError(t, os.Symlink(tc.target, link))

		require.NoError(t, tc.remove(tc.name), tc.name)
		assert.NoFileExists(t, link, tc.name)
		assert.FileExists(t, kept, tc.name)
	}
}

func TestLinkTarget(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	root := t.TempDir()
	for _, file := range []string{"team/deep/file", "team/other", ".git/config"} {
		path := filepath.Join(root, filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("content"), 0o600))
	}
	require.NoError(t, os.Mkdir(filepath.Join(root, "own"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join("..", "team"), filepath.Join(root, "own", "dir")))
	require.NoError(t, os.Symlink("file", filepath.Join(root, "team", "deep", "link")))
	require.NoError(t, os.Symlink(".git", filepath.Join(root, "meta")))

	s := New(root)

	for _, tc := range []struct {
		name    string
		want    string // empty: not a link
		wantErr bool
	}{
		{name: "team/other"},
		{name: "/team/other"},
		{name: "team/missing"},
		{name: "own/dir/missing"},
		{name: "team/deep/link", want: "team/deep/file"},
		{name: "own/dir", want: "team"},
		{name: "own/dir/other", want: "team/other"},
		{name: "own/dir/deep/link", want: "team/deep/file"},
		{name: "meta/config", wantErr: true},
	} {
		got, linked, err := s.LinkTarget(ctx, tc.name)
		if tc.wantErr {
			require.Error(t, err, tc.name)

			continue
		}
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want != "", linked, "LinkTarget(%q) linked", tc.name)
		assert.Equal(t, tc.want, got, "LinkTarget(%q)", tc.name)
	}
}

// TestLinkTargetOtherCase only runs on a file system that ignores case.
func TestLinkTargetOtherCase(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "Team"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "Team", "Secret"), []byte("content"), 0o600))

	if _, err := os.Lstat(filepath.Join(root, "team", "secret")); err != nil {
		t.Skip("the file system is case-sensitive")
	}

	got, linked, err := New(root).LinkTarget(config.NewContextInMemory(), "team/secret")
	require.NoError(t, err)
	assert.False(t, linked, "LinkTarget(team/secret) = %q, want no link", got)
}

func TestRemoveAndReplaceUnresolvableLink(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	base := t.TempDir()
	root := filepath.Join(base, "store")
	outside := filepath.Join(base, "outside")
	kept := filepath.Join(outside, "kept")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sub"), 0o700))
	require.NoError(t, os.MkdirAll(outside, 0o700))
	require.NoError(t, os.WriteFile(kept, []byte("original"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "sub", "file"), []byte("content"), 0o600))

	s := New(root)

	targets := map[string]string{"dangling": "missing", "outside file": kept, "outside dir": outside}
	ops := map[string]func(name string) error{
		"delete":      func(name string) error { return s.Delete(ctx, name) },
		"prune":       func(name string) error { return s.Prune(ctx, name) },
		"set":         func(name string) error { return s.Set(ctx, name, []byte("new")) },
		"move onto":   func(name string) error { return s.Move(ctx, "sub/file", name, false) },
		"move away":   func(name string) error { return s.Move(ctx, name, "sub/moved", true) },
		"set symlink": func(name string) error { return s.SetSymlink(ctx, name, "sub/file") },
	}

	for targetDesc, target := range targets {
		for opDesc, op := range ops {
			desc := opDesc + " " + targetDesc
			link := filepath.Join(root, "link")
			require.NoError(t, os.Symlink(target, link), desc)

			require.NoError(t, op("link"), desc)

			if got, err := os.Readlink(link); err == nil {
				assert.Equal(t, filepath.Join("sub", "file"), got, desc)
			}
			content, err := os.ReadFile(kept)
			require.NoError(t, err, desc)
			assert.Equal(t, "original", string(content), desc)
			assert.NoFileExists(t, filepath.Join(root, "missing"), desc)

			require.NoError(t, os.RemoveAll(link), desc)
			require.NoError(t, os.RemoveAll(filepath.Join(root, "sub", "moved")), desc)
		}
	}
}

func TestValidateLinkTarget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		target  string
		wantErr bool
	}{
		{name: "alias", target: "target.gpg"},
		{name: "a/alias", target: "../b/target.gpg"},
		{name: "a/alias", target: "./target.gpg"},
		{name: "alias", target: "", wantErr: true},
		{name: "alias", target: "/etc/passwd", wantErr: true},
		{name: "alias", target: "../outside", wantErr: true},
		{name: "a/alias", target: "../../outside", wantErr: true},
		{name: "alias", target: ".git/config", wantErr: true},
		{name: "a/alias", target: "../.GIT/hooks", wantErr: true},
		{name: "alias", target: "a/b/../../outside", wantErr: true},
		{name: "alias", target: "a/../b", wantErr: true},
		// a backslash is a separator on Windows only
		{name: "alias", target: `\dir\target.gpg`, wantErr: runtime.GOOS == "windows"},
	} {
		err := ValidateLinkTarget(tc.name, tc.target)
		if tc.wantErr {
			require.Error(t, err, "ValidateLinkTarget(%q, %q)", tc.name, tc.target)

			continue
		}
		require.NoError(t, err, "ValidateLinkTarget(%q, %q)", tc.name, tc.target)
	}
}

// TestSetSymlinkResolvesTarget verifies that SetSymlink checks the target
// against the links already on disk, not only lexically.
func TestSetSymlinkResolvesTarget(t *testing.T) {
	ctx := config.NewContextInMemory()

	base := t.TempDir()
	storeRoot := filepath.Join(base, "store")
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, ".git"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, "a", "b"), 0o700))
	require.NoError(t, os.Symlink(base, filepath.Join(storeRoot, "out")))
	require.NoError(t, os.Symlink(".git", filepath.Join(storeRoot, "meta")))
	require.NoError(t, os.Symlink(".", filepath.Join(storeRoot, "self")))

	s := New(storeRoot)

	require.Error(t, s.SetSymlink(ctx, "l1", "out/file"), "target below a link that leaves the root")
	require.Error(t, s.SetSymlink(ctx, "l2", "meta/config"), "target below a link into .git")
	require.Error(t, s.SetSymlink(ctx, "self/self/l3", "../../file"), "link below a symlinked directory")
	require.NoError(t, s.SetSymlink(ctx, "a/b/l4", "../../file"))
}

func TestRemoveRejectsSymlinkedLeadingPath(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	root := t.TempDir()
	kept := filepath.Join(root, ".public-keys", "key")
	require.NoError(t, os.MkdirAll(filepath.Dir(kept), 0o700))
	require.NoError(t, os.WriteFile(kept, []byte("key"), 0o600))
	require.NoError(t, os.Symlink(".public-keys", filepath.Join(root, "link")))

	s := New(root)

	require.Error(t, s.Delete(ctx, "link/key"))
	require.Error(t, s.Prune(ctx, "link/key"))
	require.Error(t, s.Move(ctx, "link/key", "other/key", true))
	assert.FileExists(t, kept)
	assert.NoFileExists(t, filepath.Join(root, "other", "key"))

	// A copy leaves the entry in place.
	require.NoError(t, s.Move(ctx, "link/key", "copy/key", false))
	assert.FileExists(t, kept)
	require.NoError(t, s.Delete(ctx, "copy/key"))

	// The link itself is an entry of the store.
	require.NoError(t, s.Delete(ctx, "link"))
	assert.NoFileExists(t, filepath.Join(root, "link"))
	assert.FileExists(t, kept)
}

func TestSetBelowLinkedRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}

	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "store")
	require.NoError(t, os.Symlink(target, link))

	// A root that New could not resolve keeps its configured path.
	s := &Store{path: link}
	require.NoError(t, s.Set(t.Context(), "foo", []byte("bar")))

	got, err := os.ReadFile(filepath.Join(target, "foo"))
	require.NoError(t, err)
	assert.Equal(t, "bar", string(got))
}

func TestSetAtomicPermissions(t *testing.T) {
	ctx := config.NewContextInMemory()
	storeRoot := t.TempDir()
	s := New(storeRoot)

	t.Setenv("GOPASS_UMASK", "022")

	require.NoError(t, s.Set(ctx, "age-secret.age", []byte("ciphertext")))

	p := filepath.Join(storeRoot, "age-secret.age")
	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(p)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "store files must be created 0o600 even under 0o022 umask")

		require.NoError(t, os.Chmod(p, 0o644))
	}
	require.NoError(t, s.Set(ctx, "age-secret.age", []byte("ciphertext-v2")))

	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(p)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "atomic overwrite must enforce 0o600")
	}

	entries, err := os.ReadDir(storeRoot)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}
