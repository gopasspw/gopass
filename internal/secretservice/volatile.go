//go:build linux

package secretservice

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/gopasspw/gopass/pkg/debug"
	"golang.org/x/sys/unix"
)

// SessionCollectionName is the well-known name and alias of the volatile
// session collection. Its object path is
// /org/freedesktop/secrets/collection/session.
const SessionCollectionName = "session"

const (
	// keyringPosAllPerm grants full permissions strictly to the possessor
	// (VIEW|READ|WRITE|SEARCH|LINK|SETATTR = 0x3f000000) and strips all
	// user/group/other bits (including KEY_USR_VIEW 0x00010000) so /proc/keys
	// does not expose key descriptions or exact payload lengths to other
	// processes of the same UID.
	keyringPosAllPerm = 0x3f000000

	// keyringPayloadTag prefixes every payload stored in the Linux kernel
	// keyring so 0-byte secrets are stored as a 1-byte tagged blob rather than
	// failing add_key(2) with EINVAL.
	keyringPayloadTag byte = 0x01

	// defaultMaxVolatileItems and defaultMaxVolatileBytes bound the volatile
	// session collection below Linux's default per-UID kernel keyring quota
	// (200 keys / 20000 bytes) so one client cannot starve other UID services
	// or exhaust daemon memory under memVault.
	defaultMaxVolatileItems = 64
	defaultMaxVolatileBytes = 12 * 1024
)

// vault stores secret payloads for the volatile session collection. The
// kernel-keyring implementation keeps payloads out of a long-lived Go map so
// they are not retained on the heap for the daemon's lifetime; memVault is a
// fallback for environments where the keyctl syscalls are unavailable (e.g.
// some sandboxes). Note that the payload still passes through Go byte slices
// while it is decoded from D-Bus, decrypted and handed to the AddKey syscall,
// so this is not a guarantee that it never reaches the heap.
type vault interface {
	put(id string, payload []byte) error
	get(id string) ([]byte, error)
	remove(id string)
	close()
}

// keyringVault stores payloads in the process kernel keyring. All keyring
// syscalls run on one dedicated, runtime.LockOSThread-pinned OS thread because
// Linux keeps keyring references in the per-task struct cred, so the syscalls
// must not migrate between threads.
type keyringVault struct {
	calls chan func()

	mu     sync.RWMutex
	closed bool
	once   sync.Once
}

// keyType is the keyring key type used for payloads.
const keyType = "user"

// newKeyringVault starts the pinned worker thread and ensures the process
// keyring exists with possessor-only permissions.
func newKeyringVault() (*keyringVault, error) {
	v := &keyringVault{calls: make(chan func())}

	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()

		// Create the process keyring if it does not exist yet.
		ringID, err := unix.KeyctlGetKeyringID(unix.KEY_SPEC_PROCESS_KEYRING, true)
		if err != nil {
			ready <- err

			return
		}
		if err := unix.KeyctlSetperm(ringID, keyringPosAllPerm); err != nil {
			ready <- fmt.Errorf("set process keyring permissions: %w", err)

			return
		}
		ready <- nil

		for fn := range v.calls {
			fn()
		}
	}()

	if err := <-ready; err != nil {
		return nil, fmt.Errorf("kernel keyring unavailable: %w", err)
	}

	return v, nil
}

// keyDesc is the keyring description for a session item.
func keyDesc(id string) string {
	return "gopass-secret-service:" + id
}

// do runs fn on the pinned thread and returns its error.
func (v *keyringVault) do(fn func() error) error {
	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.closed {
		return fmt.Errorf("vault is closed")
	}

	done := make(chan error, 1)
	v.calls <- func() { done <- fn() }

	return <-done
}

// unlinkLocked removes any existing key for id. Must run on the pinned thread.
func (v *keyringVault) unlinkLocked(id string) {
	keyID, err := unix.KeyctlSearch(unix.KEY_SPEC_PROCESS_KEYRING, keyType, keyDesc(id), 0)
	if err != nil {
		return
	}

	// Unlink from the process keyring and then invalidate the key itself.
	_, _ = unix.KeyctlInt(unix.KEYCTL_UNLINK, keyID, unix.KEY_SPEC_PROCESS_KEYRING, 0, 0)
	_, _ = unix.KeyctlInt(unix.KEYCTL_INVALIDATE, keyID, 0, 0, 0)
}

func (v *keyringVault) put(id string, payload []byte) error {
	wire := make([]byte, 1+len(payload))
	wire[0] = keyringPayloadTag
	copy(wire[1:], payload)
	defer clear(wire)

	return v.do(func() error {
		// If a key already exists, update it in place. KEYCTL_UPDATE replaces
		// the payload atomically, so a failure (for example because the key
		// quota is exhausted) leaves the previous secret intact instead of
		// destroying it before the new value is committed.
		if keyID, err := unix.KeyctlSearch(unix.KEY_SPEC_PROCESS_KEYRING, keyType, keyDesc(id), 0); err == nil {
			if _, err := unix.KeyctlBuffer(unix.KEYCTL_UPDATE, keyID, wire, 0); err != nil {
				return fmt.Errorf("update key: %w", err)
			}
			if err := unix.KeyctlSetperm(keyID, keyringPosAllPerm); err != nil {
				return fmt.Errorf("set key permissions: %w", err)
			}

			return nil
		}

		keyID, err := unix.AddKey(keyType, keyDesc(id), wire, unix.KEY_SPEC_PROCESS_KEYRING)
		if err != nil {
			return fmt.Errorf("add key: %w", err)
		}
		if err := unix.KeyctlSetperm(keyID, keyringPosAllPerm); err != nil {
			v.unlinkLocked(id)

			return fmt.Errorf("set key permissions: %w", err)
		}

		return nil
	})
}

func (v *keyringVault) get(id string) ([]byte, error) {
	var out []byte

	err := v.do(func() error {
		keyID, err := unix.KeyctlSearch(unix.KEY_SPEC_PROCESS_KEYRING, keyType, keyDesc(id), 0)
		if err != nil {
			return err
		}

		// A nil buffer makes KEYCTL_READ return the payload size.
		size, err := unix.KeyctlBuffer(unix.KEYCTL_READ, keyID, nil, 0)
		if err != nil {
			return err
		}
		if size < 1 {
			return fmt.Errorf("corrupted keyring payload")
		}

		buf := make([]byte, size)
		defer clear(buf)

		n, err := unix.KeyctlBuffer(unix.KEYCTL_READ, keyID, buf, 0)
		if err != nil {
			return err
		}
		if n < 1 || buf[0] != keyringPayloadTag {
			return fmt.Errorf("invalid keyring payload header")
		}

		cp := make([]byte, n-1)
		copy(cp, buf[1:n])
		out = cp

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (v *keyringVault) remove(id string) {
	_ = v.do(func() error {
		v.unlinkLocked(id)

		return nil
	})
}

func (v *keyringVault) close() {
	v.once.Do(func() {
		v.mu.Lock()
		v.closed = true
		close(v.calls)
		v.mu.Unlock()
	})
}

// memVault is an in-memory fallback used when the kernel keyring is
// unavailable. Payloads live on the Go heap and are zeroed on removal.
type memVault struct {
	mu     sync.Mutex
	closed bool
	m      map[string][]byte
}

func newMemVault() *memVault {
	return &memVault{m: make(map[string][]byte)}
}

func (v *memVault) put(id string, payload []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		return fmt.Errorf("vault is closed")
	}

	// Zero the previous payload before replacing it so the old secret does not
	// linger on the heap.
	if old, ok := v.m[id]; ok {
		clear(old)
	}

	cp := make([]byte, len(payload))
	copy(cp, payload)
	v.m[id] = cp

	return nil
}

func (v *memVault) get(id string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		return nil, fmt.Errorf("vault is closed")
	}

	payload, ok := v.m[id]
	if !ok {
		return nil, fmt.Errorf("not found: %s", id)
	}

	cp := make([]byte, len(payload))
	copy(cp, payload)

	return cp, nil
}

func (v *memVault) remove(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if payload, ok := v.m[id]; ok {
		clear(payload)
		delete(v.m, id)
	}
}

func (v *memVault) close() {
	v.mu.Lock()
	defer v.mu.Unlock()

	v.closed = true
	for _, payload := range v.m {
		clear(payload)
	}
	v.m = nil
}

// newVault returns a kernel-keyring vault if the syscalls are available, or an
// in-memory fallback otherwise.
func newVault() vault {
	kv, err := newKeyringVault()
	if err != nil {
		debug.Log("secret-service: %s; falling back to in-memory vault", err)

		return newMemVault()
	}

	return kv
}

// volatileItem is the metadata of a session collection item. The secret payload
// itself is not held here; it lives in the vault.
type volatileItem struct {
	label       string
	created     time.Time
	modified    time.Time
	contentType string
	attributes  map[string]string
	payloadLen  int
}

// keyringStore implements Store for the volatile session collection. It never
// touches the gopass store: payloads go to the vault and metadata is kept in
// memory only.
type keyringStore struct {
	vault    vault
	label    string
	created  time.Time
	maxItems int
	maxBytes int

	mu         sync.RWMutex
	items      map[string]*volatileItem
	totalBytes int
}

// newKeyringStore creates the volatile store for the session collection.
func newKeyringStore() *keyringStore {
	return &keyringStore{
		vault:    newVault(),
		label:    "Session",
		created:  time.Now(),
		maxItems: defaultMaxVolatileItems,
		maxBytes: defaultMaxVolatileBytes,
		items:    make(map[string]*volatileItem),
	}
}

func (s *keyringStore) checkQuotaLocked(deltaItems, deltaBytes int) error {
	maxItems := s.maxItems
	if maxItems <= 0 {
		maxItems = defaultMaxVolatileItems
	}
	maxBytes := s.maxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxVolatileBytes
	}

	if len(s.items)+deltaItems > maxItems {
		return fmt.Errorf("session collection item limit exceeded (max %d)", maxItems)
	}
	if s.totalBytes+deltaBytes > maxBytes {
		return fmt.Errorf("session collection byte quota exceeded (max %d bytes)", maxBytes)
	}

	return nil
}

// sessionOnly rejects any collection but the well-known session collection.
func sessionOnly(name string) error {
	if name != SessionCollectionName {
		return fmt.Errorf("volatile store only serves the session collection, got %q", name)
	}

	return nil
}

// Collections returns the single session collection.
func (s *keyringStore) Collections(context.Context) ([]string, error) {
	return []string{SessionCollectionName}, nil
}

// GetCollection returns the session collection's data.
func (s *keyringStore) GetCollection(_ context.Context, name string) (*CollectionData, error) {
	if err := sessionOnly(name); err != nil {
		return nil, err
	}

	s.mu.RLock()
	label := s.label
	s.mu.RUnlock()

	return &CollectionData{
		Name:     SessionCollectionName,
		Label:    label,
		Created:  s.created,
		Modified: time.Now(),
		Locked:   false,
	}, nil
}

// CreateCollection is not supported: the session collection always exists.
func (s *keyringStore) CreateCollection(context.Context, string, string) error {
	return fmt.Errorf("the session collection cannot be created")
}

// DeleteCollection is not supported: the session collection cannot be deleted.
func (s *keyringStore) DeleteCollection(context.Context, string) error {
	return fmt.Errorf("the session collection cannot be deleted")
}

// SetCollectionLabel updates the session collection label.
func (s *keyringStore) SetCollectionLabel(_ context.Context, name, label string) error {
	if err := sessionOnly(name); err != nil {
		return err
	}

	s.mu.Lock()
	s.label = label
	s.mu.Unlock()

	return nil
}

// Items returns the IDs of all session items.
func (s *keyringStore) Items(_ context.Context, collection string) ([]string, error) {
	if err := sessionOnly(collection); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]string, 0, len(s.items))
	for id := range s.items {
		out = append(out, id)
	}
	sort.Strings(out)

	return out, nil
}

// GetItem reads an item and its payload from the vault.
func (s *keyringStore) GetItem(_ context.Context, collection, id string) (*ItemData, error) {
	if err := sessionOnly(collection); err != nil {
		return nil, err
	}

	s.mu.RLock()
	it, ok := s.items[id]
	if !ok {
		s.mu.RUnlock()

		return nil, fmt.Errorf("%w: %s", errItemNotFound, id)
	}

	label := it.label
	created := it.created
	modified := it.modified
	contentType := it.contentType
	attrs := cloneStringMap(it.attributes)
	s.mu.RUnlock()

	payload, err := s.vault.get(id)
	if err != nil {
		return nil, err
	}

	return &ItemData{
		ID:          id,
		Secret:      payload,
		Label:       label,
		Created:     created,
		Modified:    modified,
		ContentType: contentType,
		Attributes:  attrs,
	}, nil
}

// CreateItem stores a new session item.
func (s *keyringStore) CreateItem(_ context.Context, collection string, item *ItemData) (string, error) {
	id, _, err := s.CreateOrReplaceItem(context.Background(), collection, item, false)

	return id, err
}

// CreateOrReplaceItem atomically creates a new session item or replaces an
// existing item with identical attributes under s.mu.Lock().
func (s *keyringStore) CreateOrReplaceItem(_ context.Context, collection string, item *ItemData, replace bool) (string, bool, error) {
	if err := sessionOnly(collection); err != nil {
		return "", false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if replace {
		if id, replaced, err := s.replaceMatchingLocked(item); err != nil || replaced {
			return id, replaced, err
		}
	}

	if err := s.checkQuotaLocked(1, len(item.Secret)); err != nil {
		return "", false, err
	}

	if item.ID == "" {
		id, err := newID('i')
		if err != nil {
			return "", false, err
		}
		item.ID = id
	}

	if _, ok := s.items[item.ID]; ok {
		return "", false, fmt.Errorf("item already exists: %s", item.ID)
	}

	if err := s.vault.put(item.ID, item.Secret); err != nil {
		return "", false, err
	}

	now := time.Now()
	if item.Created.IsZero() {
		item.Created = now
	}
	item.Modified = now
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	s.items[item.ID] = cloneVolatile(item)
	s.totalBytes += len(item.Secret)

	return item.ID, false, nil
}

func (s *keyringStore) replaceMatchingLocked(item *ItemData) (string, bool, error) {
	ids := make([]string, 0, len(s.items))
	for id := range s.items {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		existing := s.items[id]
		if !attributesEqual(existing.attributes, item.Attributes) {
			continue
		}

		deltaBytes := len(item.Secret) - existing.payloadLen
		if err := s.checkQuotaLocked(0, deltaBytes); err != nil {
			return "", false, err
		}

		if err := s.vault.put(id, item.Secret); err != nil {
			return "", false, err
		}

		item.ID = id
		item.Created = existing.created
		item.Modified = time.Now()
		if item.ContentType == "" {
			item.ContentType = existing.contentType
		}
		if item.ContentType == "" {
			item.ContentType = "text/plain"
		}

		s.items[id] = cloneVolatile(item)
		s.totalBytes += deltaBytes

		return id, true, nil
	}

	return "", false, nil
}

// UpdateItem overwrites an existing session item.
func (s *keyringStore) UpdateItem(_ context.Context, collection, id string, item *ItemData) error {
	if err := sessionOnly(collection); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.items[id]
	if !ok {
		return fmt.Errorf("%w: %s", errItemNotFound, id)
	}

	deltaBytes := len(item.Secret) - existing.payloadLen
	if err := s.checkQuotaLocked(0, deltaBytes); err != nil {
		return err
	}

	if err := s.vault.put(id, item.Secret); err != nil {
		return err
	}

	item.ID = id
	item.Created = existing.created
	item.Modified = time.Now()
	if item.ContentType == "" {
		item.ContentType = existing.contentType
	}
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	s.items[id] = cloneVolatile(item)
	s.totalBytes += deltaBytes

	return nil
}

// SetItemLabel updates only a session item's label.
func (s *keyringStore) SetItemLabel(_ context.Context, collection, id, label string) error {
	if err := sessionOnly(collection); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	it, ok := s.items[id]
	if !ok {
		return fmt.Errorf("%w: %s", errItemNotFound, id)
	}
	it.label = label
	it.modified = time.Now()

	return nil
}

// SetItemAttributes updates only a session item's attributes.
func (s *keyringStore) SetItemAttributes(_ context.Context, collection, id string, attrs map[string]string) error {
	if err := sessionOnly(collection); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	it, ok := s.items[id]
	if !ok {
		return fmt.Errorf("%w: %s", errItemNotFound, id)
	}
	it.attributes = cloneStringMap(attrs)
	it.modified = time.Now()

	return nil
}

// SetItemSecret updates only a session item's payload and content type.
func (s *keyringStore) SetItemSecret(_ context.Context, collection, id string, secret []byte, contentType string) error {
	if err := sessionOnly(collection); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	it, ok := s.items[id]
	if !ok {
		return fmt.Errorf("%w: %s", errItemNotFound, id)
	}

	deltaBytes := len(secret) - it.payloadLen
	if err := s.checkQuotaLocked(0, deltaBytes); err != nil {
		return err
	}

	if err := s.vault.put(id, secret); err != nil {
		return err
	}

	it.payloadLen = len(secret)
	s.totalBytes += deltaBytes
	if contentType != "" {
		it.contentType = contentType
	}
	it.modified = time.Now()

	return nil
}

// DeleteItem removes a session item.
func (s *keyringStore) DeleteItem(_ context.Context, collection, id string) error {
	if err := sessionOnly(collection); err != nil {
		return err
	}

	s.mu.Lock()
	existing, ok := s.items[id]
	if ok {
		delete(s.items, id)
		s.totalBytes -= existing.payloadLen
		if s.totalBytes < 0 {
			s.totalBytes = 0
		}
	}
	s.mu.Unlock()

	if !ok {
		return fmt.Errorf("%w: %s", errItemNotFound, id)
	}
	s.vault.remove(id)

	return nil
}

// SearchItems returns metadata for session items matching all given attributes.
// It filters directly against in-memory attributes under RLock without reading
// secret payloads out of the vault.
func (s *keyringStore) SearchItems(_ context.Context, collection string, attrs map[string]string) ([]*ItemData, error) {
	if err := sessionOnly(collection); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	ids := make([]string, 0, len(s.items))
	for id := range s.items {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var out []*ItemData
	for _, id := range ids {
		it := s.items[id]
		if !matchesAttrMap(it.attributes, attrs) {
			continue
		}
		out = append(out, &ItemData{
			ID:          id,
			Label:       it.label,
			Created:     it.created,
			Modified:    it.modified,
			ContentType: it.contentType,
			Attributes:  cloneStringMap(it.attributes),
		})
	}

	return out, nil
}

// matchesAttrMap reports whether itemAttrs contains every key/value pair in query.
func matchesAttrMap(itemAttrs, query map[string]string) bool {
	for k, v := range query {
		if got, ok := itemAttrs[k]; !ok || got != v {
			return false
		}
	}

	return true
}

// SearchAllItems searches the session collection only.
func (s *keyringStore) SearchAllItems(ctx context.Context, attrs map[string]string) (map[string][]*ItemData, error) {
	items, err := s.SearchItems(ctx, SessionCollectionName, attrs)
	if err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return map[string][]*ItemData{}, nil
	}

	return map[string][]*ItemData{SessionCollectionName: items}, nil
}

// LockCollection is not supported: the session collection is always unlocked
// while the session exists, so reporting it as locked would be misleading.
func (s *keyringStore) LockCollection(context.Context, string) error {
	return fmt.Errorf("the session collection cannot be locked")
}

// UnlockCollection is a no-op.
func (s *keyringStore) UnlockCollection(context.Context, string) error { return nil }

// GetAlias resolves the session alias.
func (s *keyringStore) GetAlias(_ context.Context, alias string) (string, error) {
	if alias != SessionCollectionName {
		return "", fmt.Errorf("alias not found: %s", alias)
	}

	return SessionCollectionName, nil
}

// SetAlias rejects changes to the session alias.
func (s *keyringStore) SetAlias(context.Context, string, string) error {
	return fmt.Errorf("the session alias is read-only")
}

// Aliases returns the well-known session alias.
func (s *keyringStore) Aliases(context.Context) (map[string]string, error) {
	return map[string]string{SessionCollectionName: SessionCollectionName}, nil
}

// Close wipes the vault. Every tracked payload is removed from the keyring
// before the worker stops, so an embedded service that is stopped without
// process exit does not leave secrets behind.
func (s *keyringStore) Close(context.Context) error {
	s.mu.Lock()
	ids := make([]string, 0, len(s.items))
	for id := range s.items {
		ids = append(ids, id)
	}
	s.items = make(map[string]*volatileItem)
	s.totalBytes = 0
	s.mu.Unlock()

	for _, id := range ids {
		s.vault.remove(id)
	}

	s.vault.close()

	return nil
}

// cloneVolatile makes a private copy of an item's metadata (never its payload,
// which is held by the vault).
func cloneVolatile(item *ItemData) *volatileItem {
	return &volatileItem{
		label:       item.Label,
		created:     item.Created,
		modified:    item.Modified,
		contentType: item.ContentType,
		attributes:  cloneStringMap(item.Attributes),
		payloadLen:  len(item.Secret),
	}
}
