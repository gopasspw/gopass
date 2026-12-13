package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

// ErrNotSupported is returned by backends for unsupported calls.
var ErrNotSupported = fmt.Errorf("not supported")

// StorageBackend is a type of storage backend.
type StorageBackend int

const (
	// FS is a filesystem-backed storage.
	FS StorageBackend = iota
	// GitFS is a filesystem-backed storage with Git.
	GitFS
	// FossilFS is a filesystem-backed storage with Fossil.
	FossilFS
	// JJ is a filesystem-backed storage with Jujutsu.
	JJFS
	// CryptFS is a filename encrypting storage.
	CryptFS
	// GoGit is a filesystem-backed storage with Git using the pure-Go go-git
	// implementation instead of the git binary.
	GoGit
)

func (s StorageBackend) String() string {
	if be, err := StorageRegistry.BackendName(s); err == nil {
		return be
	}

	return ""
}

// envGitBackend returns the raw value of the GOPASS_GIT_BACKEND environment
// variable. It is a thin wrapper so the docs lint test (TestEnvVarsInDocs) can
// see the os.Getenv("GOPASS_GIT_BACKEND") call.
func envGitBackend() string {
	return os.Getenv("GOPASS_GIT_BACKEND")
}

// GitBackendFromEnv returns the git backend named by the GOPASS_GIT_BACKEND
// environment variable, if any. It accepts "gogit" for the pure-Go backend and
// "gitfs"/"cli"/"cmd" for the git CLI backend.
func GitBackendFromEnv() (StorageBackend, bool) {
	switch strings.ToLower(strings.TrimSpace(envGitBackend())) {
	case "gogit":
		return GoGit, true
	case "gitfs", "cli", "cmd":
		return GitFS, true
	default:
		return FS, false
	}
}

// ResolveStorageBackend downgrades a requested GitFS backend to the pure-Go
// go-git backend when no git binary is available. This keeps a .git-backed
// store versioned on git-less systems instead of degrading to the unversioned
// fs backend. Any other requested backend is returned unchanged.
//
// It is intentionally quiet: it is called once per mount during detection, so
// the user-facing warning is emitted by ResolveGitBackend on the init/clone
// paths instead.
func ResolveStorageBackend(ctx context.Context, requested StorageBackend) StorageBackend {
	if requested != GitFS {
		return requested
	}

	if _, err := exec.LookPath("git"); err != nil {
		if _, rerr := StorageRegistry.Get(GoGit); rerr == nil {
			debug.Log("git binary not found; falling back to pure-Go go-git backend")

			return GoGit
		}
	}

	return requested
}

// isGitFamily reports whether the backend is one of the git-backed backends.
func isGitFamily(be StorageBackend) bool {
	return be == GitFS || be == GoGit
}

// GitBackendFromEnvOrConfig returns the git backend selected by the
// GOPASS_GIT_BACKEND environment variable or the storage.backend config value,
// falling back to def. GitFS is downgraded to GoGit when no git binary is
// available.
func GitBackendFromEnvOrConfig(ctx context.Context, def StorageBackend) StorageBackend {
	if envBE, ok := GitBackendFromEnv(); ok {
		return ResolveStorageBackend(ctx, envBE)
	}

	if key, ok := configuredGitBackend(ctx); ok {
		return ResolveStorageBackend(ctx, key)
	}

	return ResolveStorageBackend(ctx, def)
}

// configuredGitBackend returns the git backend storage.backend names. A store
// config that names anything else leaves the choice to the user-level config.
func configuredGitBackend(ctx context.Context) (StorageBackend, bool) {
	for _, name := range []string{config.String(ctx, "storage.backend"), config.UserString(ctx, "storage.backend")} {
		if key, err := StorageRegistry.Backend(name); err == nil && isGitFamily(key) {
			return key, true
		}
	}

	return 0, false
}

// ResolveGitBackend applies the full backend precedence for git-family
// operations: an explicit backend in the context (e.g. the --storage flag) wins
// over GOPASS_GIT_BACKEND, which wins over the storage.backend config, which
// wins over def. GitFS is downgraded to GoGit when no git binary is available.
// It warns once when the fallback happens.
func ResolveGitBackend(ctx context.Context, def StorageBackend) StorageBackend {
	requested := def
	if HasStorageBackend(ctx) {
		requested = GetStorageBackend(ctx)
	} else if envBE, ok := GitBackendFromEnv(); ok {
		requested = envBE
	} else if key, ok := configuredGitBackend(ctx); ok {
		requested = key
	}

	resolved := ResolveStorageBackend(ctx, requested)
	if resolved != requested {
		out.Warningf(ctx, "git binary not found in PATH, falling back to the pure-Go go-git backend")
	}

	return resolved
}

// Storage is an storage backend.
type Storage interface {
	fmt.Stringer
	rcs
	Get(ctx context.Context, name string) ([]byte, error)
	Set(ctx context.Context, name string, value []byte) error
	Delete(ctx context.Context, name string) error
	Exists(ctx context.Context, name string) bool
	Move(ctx context.Context, from, to string, del bool) error
	List(ctx context.Context, prefix string) ([]string, error)
	IsDir(ctx context.Context, name string) bool
	Prune(ctx context.Context, prefix string) error
	Link(ctx context.Context, from, to string) error

	Name() string
	Path() string
	Version(context.Context) semver.Version
	Fsck(context.Context) error
}

// OpenStorage opens the storage of the store at path with the backend
// SelectStorage chooses. recorded is the backend the store was used with, if
// any. It returns the value to record for the store, empty for none.
func OpenStorage(ctx context.Context, path, recorded string) (Storage, string, error) {
	in := StorageInputs{
		Recorded: recorded,
		User:     config.UserString(ctx, "storage.backend"),
		Store:    config.String(ctx, "storage.backend"),
		Files:    storageFiles(ctx, path),
	}
	// The call to HasStorageBackend is important since GetStorageBackend will always return FS
	// if nothing is found in the context.
	if HasStorageBackend(ctx) {
		in.Requested = StorageBackendName(GetStorageBackend(ctx))
	}

	choice, err := SelectStorage(in)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	if in.Requested != "" {
		st, err := detectRequestedStorage(ctx, path)

		return st, choice.Record, err
	}

	key, err := StorageRegistry.Backend(choice.Backend)
	if err != nil {
		return nil, "", fmt.Errorf("unknown backend %q: %w", choice.Backend, err)
	}
	keys := []StorageBackend{key}
	if isGitFamily(key) {
		// The preferred git backend first, then whichever opens the repository.
		keys = []StorageBackend{GitBackendFromEnvOrConfig(ctx, GitFS), GitFS, GoGit}
	}

	var st Storage
	for _, key := range keys {
		if st, err = NewStorage(ctx, key, path); err == nil {
			break
		}
		debug.Log("failed to open %s with %s: %s", path, key, err)
	}

	return st, choice.Record, err
}

func storageFiles(ctx context.Context, path string) StorageFiles {
	handles := func(key StorageBackend) bool {
		be, err := StorageRegistry.Get(key)

		return err == nil && be.Handles(ctx, path) == nil
	}

	return StorageFiles{
		CryptFS: handles(CryptFS),
		Git:     handles(GoGit),
		JJ:      handles(JJFS),
		Fossil:  handles(FossilFS),
	}
}

// detectRequestedStorage tries the backend explicitly set in the context,
// falling back to FS when it cannot be opened. A requested GitFS backend is
// downgraded to the pure-Go go-git backend when no git binary is available.
func detectRequestedStorage(ctx context.Context, path string) (Storage, error) {
	requested := ResolveStorageBackend(ctx, GetStorageBackend(ctx))
	be, err := StorageRegistry.Get(requested)
	if err != nil {
		return nil, err
	}

	debug.V(1).Log("Trying requested storage backend %q for %q", be, path)
	if st, err := be.New(ctx, path); err == nil {
		debug.Log("Successfully loaded requested storage backend %q for %q", be, path)

		return st, nil
	} else {
		debug.Log("Failed to use requested storage backend %q for %s: %q", be, path, err)
	}

	// fallback to FS
	fsBE, err := StorageRegistry.Get(FS)
	if err != nil {
		return nil, err
	}
	debug.Log("Using fallback %q for %q", fsBE, path)

	return fsBE.Init(ctx, path)
}

// NewStorage initializes an existing storage backend.
func NewStorage(ctx context.Context, id StorageBackend, path string) (Storage, error) {
	if be, err := StorageRegistry.Get(id); err == nil {
		debug.Log("Using storage backend %q for %q", be, path)

		return be.New(ctx, path)
	}

	return nil, fmt.Errorf("unknown backend %q: %w", path, ErrNotFound)
}

// InitStorage initilizes a new storage location.
func InitStorage(ctx context.Context, id StorageBackend, path string) (Storage, error) {
	if be, err := StorageRegistry.Get(id); err == nil {
		debug.Log("Using %s for %s", be, path)

		return be.Init(ctx, path)
	}

	return nil, fmt.Errorf("unknown backend %q: %w", path, ErrNotFound)
}
