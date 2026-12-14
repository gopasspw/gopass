//go:build linux

package secretservice

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
)

// Reserved metadata keys. Keys prefixed with metaPrefix are internal; every
// other key on an item is a user-visible search attribute.
const (
	metaPrefix     = "_ss_"
	secretKey      = "_ss_secret"
	labelKey       = "_ss_label"
	createdKey     = "_ss_created"
	modifiedKey    = "_ss_modified"
	contentTypeKey = "_ss_content_type"

	// attrPrefix escapes client attribute names that would otherwise collide
	// with the reserved metaPrefix namespace.
	attrPrefix = "_ss_attr_"

	// attrNameEncodedPrefix marks an attribute name that was base64 encoded
	// because it could not be used verbatim as an AKV key. It starts with
	// metaPrefix, so a verbatim name can never collide with it (such names are
	// escaped with attrPrefix instead).
	attrNameEncodedPrefix = "_ss_attrb64_"

	// attrValueEncodedPrefix marks a value that was base64 encoded because it
	// could not be stored verbatim in the line-oriented AKV format.
	attrValueEncodedPrefix = "_ss_b64_"

	// aliasKeyEncodedPrefix marks an alias name that was base64 encoded because
	// it could not be used verbatim as an AKV key.
	aliasKeyEncodedPrefix = "_ss_alias_"

	// kvSep is the key/value separator used by gopass's AKV secret format.
	kvSep = ": "

	collLabelKey    = "_ss_coll_label"
	collCreatedKey  = "_ss_coll_created"
	collModifiedKey = "_ss_coll_modified"

	defaultMetaCacheMaxEntries = 1024
	defaultMetaCacheTTL        = 5 * time.Minute
)

// ItemData is a Secret Service item backed by a gopass secret.
type ItemData struct {
	ID          string
	Secret      []byte
	Label       string
	Created     time.Time
	Modified    time.Time
	ContentType string
	Attributes  map[string]string
}

// CollectionData is a Secret Service collection.
type CollectionData struct {
	Name     string
	Label    string
	Created  time.Time
	Modified time.Time
	Locked   bool
}

// Store is the persistence backend used by the service. It is implemented by
// gopassStore (durable) and, for the volatile session collection, by
// keyringStore.
type Store interface {
	Collections(ctx context.Context) ([]string, error)
	GetCollection(ctx context.Context, name string) (*CollectionData, error)
	CreateCollection(ctx context.Context, name, label string) error
	DeleteCollection(ctx context.Context, name string) error
	SetCollectionLabel(ctx context.Context, name, label string) error

	Items(ctx context.Context, collection string) ([]string, error)
	GetItem(ctx context.Context, collection, id string) (*ItemData, error)
	CreateItem(ctx context.Context, collection string, item *ItemData) (string, error)
	// CreateOrReplaceItem atomically creates a new item or, when replace is
	// true and an existing item has an identical attribute set, overwrites that
	// item in place. The returned bool reports whether an existing item was
	// replaced.
	CreateOrReplaceItem(ctx context.Context, collection string, item *ItemData, replace bool) (string, bool, error)
	UpdateItem(ctx context.Context, collection, id string, item *ItemData) error
	// SetItemLabel, SetItemAttributes and SetItemSecret update a single field
	// of an item. They exist so that concurrent property updates cannot lose
	// one another: a full read-modify-write of the whole item would revert a
	// concurrent update to a different field.
	SetItemLabel(ctx context.Context, collection, id, label string) error
	SetItemAttributes(ctx context.Context, collection, id string, attrs map[string]string) error
	SetItemSecret(ctx context.Context, collection, id string, secret []byte, contentType string) error
	DeleteItem(ctx context.Context, collection, id string) error
	SearchItems(ctx context.Context, collection string, attrs map[string]string) ([]*ItemData, error)
	SearchAllItems(ctx context.Context, attrs map[string]string) (map[string][]*ItemData, error)

	LockCollection(ctx context.Context, name string) error
	UnlockCollection(ctx context.Context, name string) error

	GetAlias(ctx context.Context, alias string) (string, error)
	SetAlias(ctx context.Context, alias, collection string) error
	Aliases(ctx context.Context) (map[string]string, error)

	Close(ctx context.Context) error
}

// storeLocker is implemented by backends (such as *api.Gopass) that support
// clearing cached crypto credentials when all persistent collections are locked.
type storeLocker interface {
	Lock() error
}

type metaCacheEntry struct {
	meta      map[string]string
	expiresAt time.Time
}

// gopassStore implements Store on top of the public gopass Go API. It never
// shells out to the CLI.
//
// Lock ordering (outermost to innermost): aliasMu -> opMu -> mu -> cacheMu.
type gopassStore struct {
	store  gopass.Store
	mapper mapper

	mu     sync.RWMutex
	locked map[string]bool

	// aliasMu serializes the read-modify-write cycle of SetAlias so that two
	// concurrent alias updates cannot lose one another.
	aliasMu sync.Mutex

	// opMu serializes persistence operations against the shared gopass store.
	// Read operations hold RLock; write operations, lock transitions, and
	// Close hold Lock so readers never observe half-written files or race with
	// shutdown.
	opMu   sync.RWMutex
	closed bool

	// metaCache memoizes the decrypted *metadata* of an item, keyed by store
	// path. It never holds the secret payload: SearchItems only needs
	// attributes to match, and decryption dominates its latency, so caching
	// metadata turns a per-lookup O(N) decryption of a collection into a
	// single decryption per entry. Entries are bounded by metaCacheMax and
	// expire after metaCacheTTL, and are invalidated on local mutations and
	// collection locks.
	//
	// gen is bumped on every invalidation. A cache fill only commits if gen is
	// unchanged since the read started, so a concurrent mutation cannot be
	// overwritten by a stale in-flight read.
	cacheMu      sync.RWMutex
	metaCache    map[string]metaCacheEntry
	metaCacheMax int
	metaCacheTTL time.Duration
	now          func() time.Time
	gen          uint64
}

// NewGopassStore creates a gopass-backed store under the given path prefix.
func NewGopassStore(ctx context.Context, prefix string) (*gopassStore, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}

	gp, err := api.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize gopass: %w", err)
	}

	return newGopassStoreWithBackend(gp, prefix), nil
}

// newGopassStoreWithBackend is the dependency-injection seam used by tests.
func newGopassStoreWithBackend(backend gopass.Store, prefix string) *gopassStore {
	return &gopassStore{
		store:        backend,
		mapper:       mapper{prefix: prefix},
		locked:       make(map[string]bool),
		metaCache:    make(map[string]metaCacheEntry),
		metaCacheMax: defaultMetaCacheMaxEntries,
		metaCacheTTL: defaultMetaCacheTTL,
		now:          time.Now,
	}
}

func (s *gopassStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}

	return time.Now()
}

// metaFromSecret extracts an item's searchable metadata. It copies only
// gopass Keys(), never Password() or Body(), so the result is safe to cache.
// The secret payload key is excluded so it never enters the metadata cache.
func metaFromSecret(sec gopass.Secret) map[string]string {
	keys := sec.Keys()
	m := make(map[string]string, len(keys))
	for _, k := range keys {
		if k == secretKey {
			continue
		}
		if v, ok := sec.Get(k); ok {
			m[k] = v
		}
	}

	return m
}

// putMetaCacheLocked inserts m into metaCache while enforcing metaCacheMax and
// metaCacheTTL. The caller must hold cacheMu.Lock().
func (s *gopassStore) putMetaCacheLocked(p string, m map[string]string, now time.Time) {
	maxEntries := s.metaCacheMax
	if maxEntries <= 0 {
		maxEntries = defaultMetaCacheMaxEntries
	}
	ttl := s.metaCacheTTL
	if ttl <= 0 {
		ttl = defaultMetaCacheTTL
	}

	if _, exists := s.metaCache[p]; !exists && len(s.metaCache) >= maxEntries {
		for k, entry := range s.metaCache {
			if !now.Before(entry.expiresAt) {
				delete(s.metaCache, k)
			}
		}
	}

	if _, exists := s.metaCache[p]; !exists && len(s.metaCache) >= maxEntries {
		var (
			oldestKey string
			oldestExp time.Time
			found     bool
		)
		for k, entry := range s.metaCache {
			if !found || entry.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = entry.expiresAt
				found = true
			}
		}
		if found {
			delete(s.metaCache, oldestKey)
		}
	}

	s.metaCache[p] = metaCacheEntry{
		meta:      m,
		expiresAt: now.Add(ttl),
	}
}

// metaFor returns an item's cached metadata, decrypting and caching it on first
// access. The caller must hold at least opMu.RLock().
func (s *gopassStore) metaFor(ctx context.Context, p string) (map[string]string, error) {
	now := s.currentTime()

	s.cacheMu.RLock()
	entry, ok := s.metaCache[p]
	gen := s.gen
	s.cacheMu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.meta, nil
	}

	sec, err := s.store.Get(ctx, p, "latest")
	if err != nil {
		return nil, err
	}
	m := metaFromSecret(sec)

	s.cacheMu.Lock()
	// Only commit the fill if no mutation invalidated the cache while we were
	// decrypting; otherwise a concurrent write would be overwritten by this
	// stale read.
	if s.gen == gen {
		s.putMetaCacheLocked(p, m, s.currentTime())
	}
	s.cacheMu.Unlock()

	return m, nil
}

func (s *gopassStore) invalidateMeta(p string) {
	s.cacheMu.Lock()
	delete(s.metaCache, p)
	s.gen++
	s.cacheMu.Unlock()
}

func (s *gopassStore) invalidateMetaPrefix(prefix string) {
	s.cacheMu.Lock()
	for k := range s.metaCache {
		if k == prefix || strings.HasPrefix(k, prefix+"/") {
			delete(s.metaCache, k)
		}
	}
	s.gen++
	s.cacheMu.Unlock()
}

func (s *gopassStore) clearMetaCache() {
	s.cacheMu.Lock()
	s.metaCache = make(map[string]metaCacheEntry)
	s.gen++
	s.cacheMu.Unlock()
}

// applyItemMeta fills an ItemData's metadata from a metadata map. It never
// touches ItemData.Secret.
func applyItemMeta(item *ItemData, meta map[string]string) {
	for key, val := range meta {
		switch key {
		case secretKey:
			// The payload is decoded separately by decodeSecret.
		case labelKey:
			item.Label = decodeMetaValue(val)
		case createdKey:
			if ts, err := time.Parse(time.RFC3339, val); err == nil {
				item.Created = ts
			}
		case modifiedKey:
			if ts, err := time.Parse(time.RFC3339, val); err == nil {
				item.Modified = ts
			}
		case contentTypeKey:
			item.ContentType = decodeMetaValue(val)
		default:
			// Escaped client attributes (attrPrefix) and encoded attribute
			// names (attrNameEncodedPrefix) must be handled before the
			// reserved-namespace check, since their storage key also starts
			// with metaPrefix.
			if strings.HasPrefix(key, attrPrefix) || strings.HasPrefix(key, attrNameEncodedPrefix) {
				item.Attributes[attributeNameFromStorageKey(key)] = decodeAttrValue(val)

				continue
			}
			if strings.HasPrefix(key, metaPrefix) {
				continue
			}
			item.Attributes[key] = decodeAttrValue(val)
		}
	}
}

// isUnsafeAKVKey reports whether name cannot be safely used verbatim as an AKV
// key without risking key trimming collisions, YAML document-separator
// reclassification, or line/separator injection.
func isUnsafeAKVKey(name string) bool {
	if name == "" {
		return true
	}
	if strings.TrimSpace(name) != name {
		return true
	}
	if strings.HasPrefix(name, "---") {
		return true
	}
	if strings.ContainsAny(name, "\n\r\x00") || strings.Contains(name, kvSep) {
		return true
	}

	return false
}

// attributeKey maps a client attribute name to its storage key. Names that
// cannot be used verbatim as an AKV key (empty, leading/trailing whitespace,
// "---" prefix, line breaks, NUL bytes, or the ": " separator) are checked
// first and base64 encoded. Safe names that use the reserved metaPrefix
// namespace are escaped with an extra prefix. The mapping is reversible.
func attributeKey(name string) string {
	if isUnsafeAKVKey(name) {
		return attrNameEncodedPrefix + base64.StdEncoding.EncodeToString([]byte(name))
	}

	if strings.HasPrefix(name, metaPrefix) {
		return attrPrefix + name
	}

	return name
}

// attributeNameFromStorageKey reverses attributeKey.
func attributeNameFromStorageKey(key string) string {
	if strings.HasPrefix(key, attrPrefix) {
		return strings.TrimPrefix(key, attrPrefix)
	}

	if strings.HasPrefix(key, attrNameEncodedPrefix) {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(key, attrNameEncodedPrefix))
		if err == nil {
			return string(raw)
		}
	}

	return key
}

// encodeAttrValue makes an arbitrary attribute value safe to store as a gopass
// AKV field. AKV is line-oriented and splits each line at the first ": ", so a
// value containing a line break or the separator would not survive the
// round-trip. Values that are already safe are stored verbatim; all others are
// base64 encoded with a marker prefix. The encoding is reversible.
func encodeAttrValue(value string) string {
	// Values that already start with the marker prefix must be encoded too,
	// otherwise decodeAttrValue would misinterpret them as encoded data.
	if !strings.HasPrefix(value, attrValueEncodedPrefix) &&
		!strings.ContainsAny(value, "\n\r\x00") && !strings.Contains(value, kvSep) {
		return value
	}

	return attrValueEncodedPrefix + base64.StdEncoding.EncodeToString([]byte(value))
}

// decodeAttrValue reverses encodeAttrValue.
func decodeAttrValue(value string) string {
	if !strings.HasPrefix(value, attrValueEncodedPrefix) {
		return value
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, attrValueEncodedPrefix))
	if err != nil {
		return value
	}

	return string(raw)
}

// encodeMetaValue makes an arbitrary metadata value (a label or content type)
// safe to store as a gopass AKV field. It uses the same reversible encoding as
// attribute values, so a label containing a line break cannot truncate the
// value or inject reserved fields.
func encodeMetaValue(value string) string {
	return encodeAttrValue(value)
}

// decodeMetaValue reverses encodeMetaValue.
func decodeMetaValue(value string) string {
	return decodeAttrValue(value)
}

// encodeAliasKey makes an arbitrary alias name safe to use as a gopass AKV key.
// Unsafe keys (empty, leading/trailing whitespace, "---" prefix, line breaks,
// NUL bytes, ": ", or the marker prefix) are base64 encoded with a marker
// prefix. The encoding is reversible.
func encodeAliasKey(name string) string {
	if isUnsafeAKVKey(name) || strings.HasPrefix(name, aliasKeyEncodedPrefix) {
		return aliasKeyEncodedPrefix + base64.StdEncoding.EncodeToString([]byte(name))
	}

	return name
}

// decodeAliasKey reverses encodeAliasKey.
func decodeAliasKey(key string) string {
	if !strings.HasPrefix(key, aliasKeyEncodedPrefix) {
		return key
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(key, aliasKeyEncodedPrefix))
	if err != nil {
		return key
	}

	return string(raw)
}

// isSimpleSecret reports whether a payload can be stored verbatim in gopass's
// password field. That field is a single line, so anything containing a line
// break, a NUL byte, invalid UTF-8, a gopass reference prefix, or a YAML/MIME
// header marker must instead be base64 encoded to survive the round-trip.
func isSimpleSecret(secret []byte) bool {
	if !utf8.Valid(secret) {
		return false
	}
	if bytes.ContainsAny(secret, "\n\r\x00") {
		return false
	}

	str := string(secret)
	if strings.HasPrefix(str, "gopass://") {
		return false
	}
	trimmed := strings.TrimSpace(str)
	if trimmed == "---" {
		return false
	}
	if strings.HasPrefix(trimmed, "GOPASS-SECRET-1.0") {
		return false
	}

	return true
}

// decodeSecret recovers the raw secret payload. Payloads that cannot be stored
// verbatim are base64 encoded under secretKey; simple single-line payloads are
// kept in the password field so that `gopass show` displays them directly.
// Items written by older versions or out of band fall back to the password
// field.
func decodeSecret(sec gopass.Secret) []byte {
	if enc, ok := sec.Get(secretKey); ok {
		if raw, err := base64.StdEncoding.DecodeString(enc); err == nil {
			return raw
		}
	}

	return []byte(sec.Password())
}

// Collections returns all collection names under the store prefix.
func (s *gopassStore) Collections(ctx context.Context) ([]string, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	return s.collectionsLocked(ctx)
}

func (s *gopassStore) collectionsLocked(ctx context.Context) ([]string, error) {
	allPaths, err := s.store.List(ctx)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	for _, p := range allPaths {
		if !strings.HasPrefix(p, s.mapper.prefix+"/") {
			continue
		}
		rest := strings.TrimPrefix(p, s.mapper.prefix+"/")
		parts := strings.SplitN(rest, "/", 2)
		name := parts[0]
		if !isValidPersistentCollectionName(name) {
			if name != "" && !strings.HasPrefix(name, "_") && name != SessionCollectionName {
				debug.Log("secret-service: skipping collection %q: not a valid D-Bus path element", name)
			}

			continue
		}
		seen[name] = true
	}

	res := make([]string, 0, len(seen))
	for name := range seen {
		res = append(res, name)
	}
	sort.Strings(res)

	return res, nil
}

// collectionExistsLocked checks whether a collection has a _meta entry or any
// item without decrypting anything. Caller must hold at least opMu.RLock().
func (s *gopassStore) collectionExistsLocked(ctx context.Context, name string) (bool, error) {
	collPath, err := s.mapper.safeCollectionPath(name)
	if err != nil {
		return false, err
	}
	metaPath, err := s.mapper.safeMetaPath(name)
	if err != nil {
		return false, err
	}

	allPaths, err := s.store.List(ctx)
	if err != nil {
		return false, err
	}

	prefix := collPath + "/"
	for _, p := range allPaths {
		if p == metaPath {
			return true, nil
		}
		if strings.HasPrefix(p, prefix) {
			id := strings.TrimPrefix(p, prefix)
			if isValidItemName(id) {
				return true, nil
			}
		}
	}

	return false, nil
}

// GetCollection returns a collection's data.
func (s *gopassStore) GetCollection(ctx context.Context, name string) (*CollectionData, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	return s.getCollectionLocked(ctx, name)
}

func (s *gopassStore) getCollectionLocked(ctx context.Context, name string) (*CollectionData, error) {
	if !isValidPersistentCollectionName(name) {
		return nil, fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	metaPath, err := s.mapper.safeMetaPath(name)
	if err != nil {
		return nil, err
	}

	// Avoid decrypting metadata for a locked collection; verify existence using
	// the file listing only.
	if s.isLocked(name) {
		exists, lerr := s.collectionExistsLocked(ctx, name)
		if lerr != nil || !exists {
			return nil, fmt.Errorf("collection not found: %s", name)
		}

		return &CollectionData{Name: name, Label: name, Locked: true}, nil
	}

	meta, err := s.metaFor(ctxutil.WithShowParsing(ctx, false), metaPath)
	if err != nil {
		// No metadata entry: the collection still exists if it has any items.
		items, ierr := s.itemsLocked(ctx, name)
		if ierr != nil || len(items) == 0 {
			return nil, fmt.Errorf("collection not found: %s", name)
		}

		return &CollectionData{Name: name, Label: name, Created: s.currentTime(), Locked: false}, nil
	}

	data := &CollectionData{Name: name, Label: name, Locked: false}
	for key, val := range meta {
		switch key {
		case collLabelKey:
			data.Label = decodeMetaValue(val)
		case collCreatedKey:
			if ts, err := time.Parse(time.RFC3339, val); err == nil {
				data.Created = ts
			}
		case collModifiedKey:
			if ts, err := time.Parse(time.RFC3339, val); err == nil {
				data.Modified = ts
			}
		}
	}

	return data, nil
}

// CreateCollection atomically checks that the collection does not exist and
// writes its metadata entry under opMu.Lock().
func (s *gopassStore) CreateCollection(ctx context.Context, name, label string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(name) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	if _, err := s.getCollectionLocked(ctx, name); err == nil {
		return fmt.Errorf("%w: %s", errCollectionExists, name)
	}

	return s.createCollectionLocked(ctx, name, label)
}

// createCollectionLocked writes a collection's metadata entry. The caller must
// hold opMu.Lock().
func (s *gopassStore) createCollectionLocked(ctx context.Context, name, label string) error {
	if !isValidPersistentCollectionName(name) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	metaPath, err := s.mapper.safeMetaPath(name)
	if err != nil {
		return err
	}

	now := s.currentTime().Format(time.RFC3339)

	sec := secrets.New()
	sec.SetPassword("collection-metadata")
	for _, kv := range []struct{ k, v string }{
		{collLabelKey, encodeMetaValue(label)},
		{collCreatedKey, now},
		{collModifiedKey, now},
	} {
		if err := sec.Set(kv.k, kv.v); err != nil {
			return fmt.Errorf("set %s: %w", kv.k, err)
		}
	}

	if err := s.store.Set(ctx, metaPath, sec); err != nil {
		return err
	}
	s.invalidateMeta(metaPath)

	return nil
}

// DeleteCollection removes a collection and all of its items.
func (s *gopassStore) DeleteCollection(ctx context.Context, name string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(name) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	if s.isLocked(name) {
		return fmt.Errorf("%w: %s", errCollectionLocked, name)
	}

	collPath, err := s.mapper.safeCollectionPath(name)
	if err != nil {
		return err
	}

	if err := s.store.RemoveAll(ctx, collPath); err != nil {
		return err
	}
	s.invalidateMetaPrefix(collPath)

	s.mu.Lock()
	delete(s.locked, name)
	s.mu.Unlock()

	return nil
}

// SetCollectionLabel updates a collection's label.
func (s *gopassStore) SetCollectionLabel(ctx context.Context, name, label string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(name) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	if s.isLocked(name) {
		return fmt.Errorf("%w: %s", errCollectionLocked, name)
	}

	existing, err := s.getCollectionLocked(ctx, name)
	if err != nil {
		return err
	}

	metaPath, err := s.mapper.safeMetaPath(name)
	if err != nil {
		return err
	}

	sec := secrets.New()
	sec.SetPassword("collection-metadata")
	for _, kv := range []struct{ k, v string }{
		{collLabelKey, encodeMetaValue(label)},
		{collCreatedKey, existing.Created.Format(time.RFC3339)},
		{collModifiedKey, s.currentTime().Format(time.RFC3339)},
	} {
		if err := sec.Set(kv.k, kv.v); err != nil {
			return fmt.Errorf("set %s: %w", kv.k, err)
		}
	}

	if err := s.store.Set(ctx, metaPath, sec); err != nil {
		return err
	}
	s.invalidateMeta(metaPath)

	return nil
}

// Items returns all item IDs within a collection.
func (s *gopassStore) Items(ctx context.Context, collection string) ([]string, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	return s.itemsLocked(ctx, collection)
}

func (s *gopassStore) itemsLocked(ctx context.Context, collection string) ([]string, error) {
	if !isValidPersistentCollectionName(collection) {
		return nil, fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	collPath, err := s.mapper.safeCollectionPath(collection)
	if err != nil {
		return nil, err
	}

	allPaths, err := s.store.List(ctx)
	if err != nil {
		return nil, err
	}

	var items []string
	prefix := collPath + "/"
	for _, p := range allPaths {
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		id := strings.TrimPrefix(p, prefix)
		if !isValidItemName(id) {
			continue
		}
		items = append(items, id)
	}
	sort.Strings(items)

	return items, nil
}

// GetItem returns an item, decrypting its secret fresh (never cached).
func (s *gopassStore) GetItem(ctx context.Context, collection, id string) (*ItemData, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	return s.getItemLocked(ctx, collection, id)
}

func (s *gopassStore) getItemLocked(ctx context.Context, collection, id string) (*ItemData, error) {
	if !isValidPersistentCollectionName(collection) {
		return nil, fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	itemPath, err := s.mapper.safeItemPath(collection, id)
	if err != nil {
		return nil, err
	}

	// Capture the generation before reading so a concurrent mutation that
	// invalidates the cache while we decrypt cannot be overwritten by this
	// stale read.
	s.cacheMu.RLock()
	gen := s.gen
	s.cacheMu.RUnlock()

	sec, err := s.store.Get(ctx, itemPath, "latest")
	if err != nil {
		return nil, fmt.Errorf("%w: %s/%s", errItemNotFound, collection, id)
	}

	meta := metaFromSecret(sec)
	s.cacheMu.Lock()
	if s.gen == gen {
		s.putMetaCacheLocked(itemPath, meta, s.currentTime())
	}
	s.cacheMu.Unlock()

	item := &ItemData{
		ID:          id,
		Secret:      decodeSecret(sec),
		ContentType: "text/plain",
		Attributes:  make(map[string]string),
	}
	applyItemMeta(item, meta)

	return item, nil
}

// CreateItem writes a new item and returns its generated ID.
func (s *gopassStore) CreateItem(ctx context.Context, collection string, item *ItemData) (string, error) {
	id, _, err := s.CreateOrReplaceItem(ctx, collection, item, false)

	return id, err
}

// CreateOrReplaceItem atomically creates a new item or replaces an existing
// item with an identical attribute set under opMu.Lock().
func (s *gopassStore) CreateOrReplaceItem(ctx context.Context, collection string, item *ItemData, replace bool) (string, bool, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return "", false, fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(collection) {
		return "", false, fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return "", false, fmt.Errorf("%w: %s", errCollectionLocked, collection)
	}

	if replace {
		id, replaced, err := s.replaceMatchingItemLocked(ctx, collection, item)
		if err != nil || replaced {
			return id, replaced, err
		}
	}

	if item.ID == "" {
		id, err := newID('i')
		if err != nil {
			return "", false, err
		}
		item.ID = id
	}

	if _, err := s.mapper.safeItemPath(collection, item.ID); err != nil {
		return "", false, err
	}

	if _, err := s.getCollectionLocked(ctx, collection); err != nil {
		if cerr := s.createCollectionLocked(ctx, collection, collection); cerr != nil {
			return "", false, fmt.Errorf("create collection: %w", cerr)
		}
	}

	now := s.currentTime()
	if item.Created.IsZero() {
		item.Created = now
	}
	item.Modified = now
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	if err := s.writeItemLocked(ctx, collection, item); err != nil {
		return "", false, err
	}

	return item.ID, false, nil
}

// replaceMatchingItemLocked overwrites the first item in collection whose
// attributes match item.Attributes identically. Caller must hold opMu.Lock().
func (s *gopassStore) replaceMatchingItemLocked(ctx context.Context, collection string, item *ItemData) (string, bool, error) {
	matched, err := s.searchItemsLocked(ctx, collection, item.Attributes)
	if err != nil {
		return "", false, nil
	}

	for _, m := range matched {
		if !attributesEqual(m.Attributes, item.Attributes) {
			continue
		}
		if uerr := s.updateItemLocked(ctx, collection, m.ID, item); uerr != nil {
			return "", false, uerr
		}

		return m.ID, true, nil
	}

	return "", false, nil
}

// UpdateItem overwrites an existing item, preserving its creation time.
func (s *gopassStore) UpdateItem(ctx context.Context, collection, id string, item *ItemData) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(collection) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return fmt.Errorf("%w: %s", errCollectionLocked, collection)
	}

	return s.updateItemLocked(ctx, collection, id, item)
}

func (s *gopassStore) updateItemLocked(ctx context.Context, collection, id string, item *ItemData) error {
	existing, err := s.getItemLocked(ctx, collection, id)
	if err != nil {
		return err
	}

	item.ID = id
	item.Created = existing.Created
	if item.ContentType == "" {
		item.ContentType = existing.ContentType
	}

	return s.persistItemLocked(ctx, collection, item)
}

// persistItemLocked stamps item with a fresh modification time and writes it.
// The caller must hold opMu.Lock() and must have loaded item from the store so
// its creation time and content type are preserved.
func (s *gopassStore) persistItemLocked(ctx context.Context, collection string, item *ItemData) error {
	item.Modified = s.currentTime()
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	return s.writeItemLocked(ctx, collection, item)
}

// SetItemLabel updates only an item's label. The read-modify-write runs under
// opMu so a concurrent update to another field cannot be reverted.
func (s *gopassStore) SetItemLabel(ctx context.Context, collection, id, label string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(collection) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return fmt.Errorf("%w: %s", errCollectionLocked, collection)
	}

	item, err := s.getItemLocked(ctx, collection, id)
	if err != nil {
		return err
	}
	item.Label = label

	return s.persistItemLocked(ctx, collection, item)
}

// SetItemAttributes updates only an item's attributes.
func (s *gopassStore) SetItemAttributes(ctx context.Context, collection, id string, attrs map[string]string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(collection) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return fmt.Errorf("%w: %s", errCollectionLocked, collection)
	}

	item, err := s.getItemLocked(ctx, collection, id)
	if err != nil {
		return err
	}
	item.Attributes = attrs

	return s.persistItemLocked(ctx, collection, item)
}

// SetItemSecret updates only an item's secret payload and content type.
func (s *gopassStore) SetItemSecret(ctx context.Context, collection, id string, secret []byte, contentType string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(collection) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return fmt.Errorf("%w: %s", errCollectionLocked, collection)
	}

	item, err := s.getItemLocked(ctx, collection, id)
	if err != nil {
		return err
	}
	item.Secret = secret
	if contentType != "" {
		item.ContentType = contentType
	}

	return s.persistItemLocked(ctx, collection, item)
}

// writeItemLocked serializes an ItemData into a gopass secret. Simple
// single-line payloads are stored in the password field so the CLI can display
// them; anything else is base64 encoded under secretKey so arbitrary bytes
// survive the line-oriented format. Client attributes that use unsafe keys or
// the reserved _ss_ namespace are escaped. Caller must hold opMu.Lock().
func (s *gopassStore) writeItemLocked(ctx context.Context, collection string, item *ItemData) error {
	itemPath, err := s.mapper.safeItemPath(collection, item.ID)
	if err != nil {
		return err
	}

	sec := secrets.New()
	if isSimpleSecret(item.Secret) {
		sec.SetPassword(string(item.Secret))
	} else {
		sec.SetPassword("secret-service")
		if err := sec.Set(secretKey, base64.StdEncoding.EncodeToString(item.Secret)); err != nil {
			return fmt.Errorf("set %s: %w", secretKey, err)
		}
	}

	for _, kv := range []struct{ k, v string }{
		{labelKey, encodeMetaValue(item.Label)},
		{createdKey, item.Created.Format(time.RFC3339)},
		{modifiedKey, item.Modified.Format(time.RFC3339)},
		{contentTypeKey, encodeMetaValue(item.ContentType)},
	} {
		if err := sec.Set(kv.k, kv.v); err != nil {
			return fmt.Errorf("set %s: %w", kv.k, err)
		}
	}

	keys := make([]string, 0, len(item.Attributes))
	for k := range item.Attributes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := sec.Set(attributeKey(k), encodeAttrValue(item.Attributes[k])); err != nil {
			return fmt.Errorf("set attribute %s: %w", k, err)
		}
	}

	if err := s.store.Set(ctx, itemPath, sec); err != nil {
		return err
	}
	s.invalidateMeta(itemPath)

	return nil
}

// DeleteItem removes an item.
func (s *gopassStore) DeleteItem(ctx context.Context, collection, id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(collection) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return fmt.Errorf("%w: %s", errCollectionLocked, collection)
	}

	itemPath, err := s.mapper.safeItemPath(collection, id)
	if err != nil {
		return err
	}

	if err := s.store.Remove(ctx, itemPath); err != nil {
		return err
	}
	s.invalidateMeta(itemPath)

	return nil
}

// SearchItems returns items in a collection matching all given attributes.
// Locked collections are not decrypted and return no matches.
func (s *gopassStore) SearchItems(ctx context.Context, collection string, attrs map[string]string) ([]*ItemData, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	return s.searchItemsLocked(ctx, collection, attrs)
}

func (s *gopassStore) searchItemsLocked(ctx context.Context, collection string, attrs map[string]string) ([]*ItemData, error) {
	if !isValidPersistentCollectionName(collection) {
		return nil, fmt.Errorf("%w: invalid collection name %q", errInvalidPath, collection)
	}

	if s.isLocked(collection) {
		return nil, nil
	}

	ids, err := s.itemsLocked(ctx, collection)
	if err != nil {
		return nil, err
	}

	var results []*ItemData
	for _, id := range ids {
		itemPath, perr := s.mapper.safeItemPath(collection, id)
		if perr != nil {
			continue
		}
		meta, err := s.metaFor(ctx, itemPath)
		if err != nil {
			debug.Log("secret-service: skipping item %s/%s: %s", collection, id, err)

			continue
		}
		item := &ItemData{ID: id, ContentType: "text/plain", Attributes: make(map[string]string)}
		applyItemMeta(item, meta)
		if matchesAttributes(item, attrs) {
			results = append(results, item)
		}
	}

	debug.Log("secret-service: search %s for %s matched %d/%d", collection, out.Secret(fmt.Sprintf("%v", attrs)), len(results), len(ids))

	return results, nil
}

// SearchAllItems searches every unlocked collection for matching items.
func (s *gopassStore) SearchAllItems(ctx context.Context, attrs map[string]string) (map[string][]*ItemData, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	collections, err := s.collectionsLocked(ctx)
	if err != nil {
		return nil, err
	}

	results := make(map[string][]*ItemData)
	for _, coll := range collections {
		if s.isLocked(coll) {
			continue
		}
		items, err := s.searchItemsLocked(ctx, coll, attrs)
		if err != nil {
			continue
		}
		if len(items) > 0 {
			results[coll] = items
		}
	}

	return results, nil
}

// LockCollection marks a collection locked in memory, evicts its cached
// metadata, and locks the underlying store backends when all persistent
// collections are locked.
func (s *gopassStore) LockCollection(ctx context.Context, name string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(name) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	collPath, err := s.mapper.safeCollectionPath(name)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.locked[name] = true
	s.mu.Unlock()

	s.invalidateMetaPrefix(collPath)

	colls, err := s.collectionsLocked(ctx)
	if err == nil && len(colls) > 0 && s.allLocked(colls) {
		s.clearMetaCache()
		if locker, ok := s.store.(storeLocker); ok {
			if lerr := locker.Lock(); lerr != nil {
				debug.Log("secret-service: locking store backend: %s", lerr)
			}
		}
	}

	return nil
}

// UnlockCollection marks a collection unlocked in memory.
func (s *gopassStore) UnlockCollection(_ context.Context, name string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if !isValidPersistentCollectionName(name) {
		return fmt.Errorf("%w: invalid collection name %q", errInvalidPath, name)
	}

	s.mu.Lock()
	s.locked[name] = false
	s.mu.Unlock()

	return nil
}

func (s *gopassStore) isLocked(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.locked[name]
}

func (s *gopassStore) allLocked(names []string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, name := range names {
		if !s.locked[name] {
			return false
		}
	}

	return true
}

// GetAlias resolves a collection alias. The "default" alias always exists.
func (s *gopassStore) GetAlias(ctx context.Context, alias string) (string, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return "", fmt.Errorf("store is closed")
	}

	sec, err := s.store.Get(ctxutil.WithShowParsing(ctx, false), s.mapper.AliasesPath(), "latest")
	if err != nil {
		if alias == "default" {
			return "default", nil
		}

		return "", fmt.Errorf("alias not found: %s", alias)
	}

	if val, ok := sec.Get(encodeAliasKey(alias)); ok && isValidPersistentCollectionName(val) {
		return val, nil
	}
	if alias == "default" {
		return "default", nil
	}

	return "", fmt.Errorf("alias not found: %s", alias)
}

// SetAlias sets or removes (empty collection) a collection alias. The whole
// read-modify-write cycle is serialized so concurrent updates cannot lose one
// another.
func (s *gopassStore) SetAlias(ctx context.Context, alias, collection string) error {
	s.aliasMu.Lock()
	defer s.aliasMu.Unlock()

	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return fmt.Errorf("store is closed")
	}

	if collection != "" && !isValidPersistentCollectionName(collection) {
		return fmt.Errorf("%w: invalid alias target %q", errInvalidPath, collection)
	}

	aliases, err := s.aliasesLocked(ctx)
	if err != nil {
		return fmt.Errorf("read aliases: %w", err)
	}

	if collection == "" {
		delete(aliases, alias)
	} else {
		aliases[alias] = collection
	}

	keys := make([]string, 0, len(aliases))
	for k := range aliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sec := secrets.New()
	sec.SetPassword("aliases")
	for _, k := range keys {
		v := aliases[k]
		if !isValidPersistentCollectionName(v) {
			continue
		}
		if err := sec.Set(encodeAliasKey(k), v); err != nil {
			return fmt.Errorf("set alias %q: %w", k, err)
		}
	}

	return s.store.Set(ctx, s.mapper.AliasesPath(), sec)
}

// Aliases returns the full alias map. The "default" alias is always present.
// A missing alias store yields the default map; any other read error (e.g. a
// decryption or I/O failure) is propagated so callers do not mistake it for an
// empty store and overwrite existing aliases.
func (s *gopassStore) Aliases(ctx context.Context) (map[string]string, error) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("store is closed")
	}

	return s.aliasesLocked(ctx)
}

func (s *gopassStore) aliasesLocked(ctx context.Context) (map[string]string, error) {
	aliases := make(map[string]string)

	sec, err := s.store.Get(ctxutil.WithShowParsing(ctx, false), s.mapper.AliasesPath(), "latest")
	switch {
	case err == nil:
		for _, key := range sec.Keys() {
			if val, ok := sec.Get(key); ok && isValidPersistentCollectionName(val) {
				aliases[decodeAliasKey(key)] = val
			}
		}
	case errors.Is(err, store.ErrNotFound):
		// No alias store yet: fall through with an empty map.
	default:
		return nil, fmt.Errorf("read aliases: %w", err)
	}

	if _, ok := aliases["default"]; !ok {
		aliases["default"] = "default"
	}

	return aliases, nil
}

// Close closes the underlying store.
func (s *gopassStore) Close(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.closed {
		return nil
	}
	s.closed = true
	s.clearMetaCache()

	return s.store.Close(ctx)
}

// matchesAttributes reports whether item has every key/value in attrs.
func matchesAttributes(item *ItemData, attrs map[string]string) bool {
	for k, v := range attrs {
		if item.Attributes[k] != v {
			return false
		}
	}

	return true
}

// attributesEqual reports whether two attribute maps are identical, i.e. they
// have the same keys and values. It is stricter than matchesAttributes, which
// only checks that the requested subset is present.
func attributesEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}

	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}

	return true
}
