package fossilfs

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
)

const (
	name = "fossilfs"
)

func init() {
	backend.StorageRegistry.Register(backend.FossilFS, name, &loader{})
}

type loader struct{}

func (l loader) New(ctx context.Context, path string) (backend.Storage, error) {
	return New(path)
}

func (l loader) Open(ctx context.Context, path string) (backend.Storage, error) {
	return New(path)
}

func (l loader) Clone(ctx context.Context, repo, path string) (backend.Storage, error) {
	return Clone(ctx, repo, path)
}

func (l loader) Init(ctx context.Context, path string) (backend.Storage, error) {
	return Init(ctx, path, "", "")
}

func (l loader) Handles(ctx context.Context, path string) error {
	return fmt.Errorf("fossilfs does not support auto-detection: %w", backend.ErrNotSupported)
}

func (l loader) Priority() int {
	// Highest among the VCS backends so a fossil checkout is never preferred
	// over a colocated .git repository.
	return 20
}

func (l loader) String() string {
	return name
}
