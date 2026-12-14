package ghssh

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gopasspw/gopass/internal/cache"
)

// Cache is a disk-backed GitHub SSH public key cache.
type Cache struct {
	disk *cache.OnDisk
	// accepted remembers, per user, the keys that may be used. It never expires.
	accepted *cache.OnDisk
	// pending holds, per user, the keys that wait for Confirm.
	pending *cache.OnDisk
	Timeout time.Duration
	// Confirm reports whether keys that GitHub newly lists for a user may be
	// used. If it is nil, such keys are not used.
	Confirm func(ctx context.Context, user string, added []string) bool

	mu sync.Mutex
	// refetch is nil until Refresh is called. It then holds the users whose
	// keys were fetched since.
	refetch map[string]bool
	// done holds the users whose keys this Cache fetched.
	done map[string]bool
	// errs holds, per user, the error of the last fetch that left no keys.
	errs map[string]error
}

// Refresh makes the next ListKeys call for each user fetch the keys again
// instead of using the cached list.
func (c *Cache) Refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.refetch = map[string]bool{}
}

// stale reports whether the cached keys of the user must not be used: Refresh
// was called and the keys were not fetched since, or keys wait for Confirm.
func (c *Cache) stale(user string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.refetch != nil && !c.refetch[user] {
		return true
	}

	// Keys that wait for Confirm are fetched and offered once per run.
	waiting, _ := c.pending.Get(user)

	return len(waiting) > 0 && !c.done[user]
}

func (c *Cache) fetched(user string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.refetch != nil {
		c.refetch[user] = true
	}
	if c.done == nil {
		c.done = map[string]bool{}
	}
	c.done[user] = true
}

// failed records the outcome of the last fetch for the user, so that a run
// fetches and asks once per user also when it gets no keys.
func (c *Cache) failed(user string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.errs == nil {
		c.errs = map[string]error{}
	}
	c.errs[user] = err
}

func (c *Cache) failure(user string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.errs[user]
}

// New creates a new github cache.
func New() (*Cache, error) {
	cDir, err := cache.NewOnDisk("github-ssh", 6*time.Hour)
	if err != nil {
		return nil, err
	}

	accepted, err := cache.NewOnDisk("github-ssh-accepted", 0)
	if err != nil {
		return nil, err
	}

	pending, err := cache.NewOnDisk("github-ssh-pending", 0)
	if err != nil {
		return nil, err
	}

	return &Cache{
		disk:     cDir,
		accepted: accepted,
		pending:  pending,
		Timeout:  30 * time.Second,
	}, nil
}

func (c *Cache) String() string {
	return fmt.Sprintf("Github SSH key cache (OnDisk: %s)", c.disk.String())
}
