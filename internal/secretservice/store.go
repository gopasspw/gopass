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

	"github.com/gopasspw/gopass/internal/store"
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
// gopassStore (durable) and, for the volatile session collection, by memStore.
type Store interface {
	Collections(ctx context.Context) ([]string, error)
	GetCollection(ctx context.Context, name string) (*CollectionData, error)
	CreateCollection(ctx context.Context, name, label string) error
	DeleteCollection(ctx context.Context, name string) error
	SetCollectionLabel(ctx context.Context, name, label string) error

	Items(ctx context.Context, collection string) ([]string, error)
	GetItem(ctx context.Context, collection, id string) (*ItemData, error)
	CreateItem(ctx context.Context, collection string, item *ItemData) (string, error)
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

// gopassStore implements Store on top of the public gopass Go API. It never
// shells out to the CLI.
type gopassStore struct {
	store  gopass.Store
	mapper mapper

	mu     sync.RWMutex
	locked map[string]bool

	// aliasMu serializes the read-modify-write cycle of SetAlias so that two
	// concurrent alias updates cannot lose one another.
	aliasMu sync.Mutex

	// opMu serializes persistence operations against the shared gopass store.
	// godbus dispatches method calls concurrently, but the leaf store cannot
	// perform concurrent git add/commit operations, so simultaneous Secret
	// Service writes must not overlap.
	opMu sync.Mutex

	// metaCache memoizes the decrypted *metadata* of an item, keyed by store
	// path. It never holds the secret payload: SearchItems only needs
	// attributes to match, and decryption dominates its latency, so caching
	// metadata turns a per-lookup O(N) decryption of a collection into a
	// single decryption per entry. Entries are invalidated on every local
	// mutation; there is no TTL, so out-of-process changes require a daemon
	// restart.
	//
	// gen is bumped on every invalidation. A cache fill only commits if gen is
	// unchanged since the read started, so a concurrent mutation cannot be
	// overwritten by a stale in-flight read.
	cacheMu   sync.RWMutex
	metaCache map[string]map[string]string
	gen       uint64
}

// NewGopassStore creates a gopass-backed store under the given path prefix.
func NewGopassStore(ctx context.Context, prefix string) (*gopassStore, error) {
	gp, err := api.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize gopass: %w", err)
	}

	return newGopassStoreWithBackend(gp, prefix), nil
}

// newGopassStoreWithBackend is the dependency-injection seam used by tests.
func newGopassStoreWithBackend(backend gopass.Store, prefix string) *gopassStore {
	return &gopassStore{
		store:     backend,
		mapper:    mapper{prefix: prefix},
		locked:    make(map[string]bool),
		metaCache: make(map[string]map[string]string),
	}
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

// metaFor returns an item's cached metadata, decrypting and caching it on first
// access.
func (s *gopassStore) metaFor(ctx context.Context, p string) (map[string]string, error) {
	s.cacheMu.RLock()
	m, ok := s.metaCache[p]
	gen := s.gen
	s.cacheMu.RUnlock()
	if ok {
		return m, nil
	}

	sec, err := s.store.Get(ctx, p, "latest")
	if err != nil {
		return nil, err
	}
	m = metaFromSecret(sec)

	s.cacheMu.Lock()
	// Only commit the fill if no mutation invalidated the cache while we were
	// decrypting; otherwise a concurrent write would be overwritten by this
	// stale read.
	if s.gen == gen {
		s.metaCache[p] = m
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

// attributeKey maps a client attribute name to its storage key. Client
// attributes may not collide with the reserved metaPrefix namespace, so names
// that use it are escaped with an extra prefix. Names that cannot be used
// verbatim as an AKV key (they contain the separator or a line break) are
// base64 encoded. The mapping is reversible.
func attributeKey(name string) string {
	if strings.HasPrefix(name, metaPrefix) {
		return attrPrefix + name
	}

	if !strings.ContainsAny(name, "\n\r\x00") && !strings.Contains(name, kvSep) {
		return name
	}

	return attrNameEncodedPrefix + base64.StdEncoding.EncodeToString([]byte(name))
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
// AKV keys are split at the first ": " and cannot contain line breaks, so names
// that would not round-trip are base64 encoded with a marker prefix. The
// encoding is reversible.
func encodeAliasKey(name string) string {
	if !strings.HasPrefix(name, aliasKeyEncodedPrefix) &&
		!strings.ContainsAny(name, "\n\r\x00") && !strings.Contains(name, kvSep) {
		return name
	}

	return aliasKeyEncodedPrefix + base64.StdEncoding.EncodeToString([]byte(name))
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
// break, a NUL byte, invalid UTF-8, or a gopass reference prefix must instead
// be base64 encoded to survive the round-trip.
func isSimpleSecret(secret []byte) bool {
	if !utf8.Valid(secret) {
		return false
	}
	if bytes.ContainsAny(secret, "\n\r\x00") {
		return false
	}

	return !bytes.HasPrefix(secret, []byte("gopass://"))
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
		if name == "" || strings.HasPrefix(name, "_") {
			continue
		}
		// Collection names become D-Bus object path elements, so only names
		// that are already path-safe can be served. Directories created out of
		// band with other characters are skipped.
		if !isPathSafe(name) {
			debug.Log("secret-service: skipping collection %q: not a valid D-Bus path element", name)

			continue
		}
		seen[name] = true
	}

	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)

	return out, nil
}

// GetCollection returns a collection's data.
func (s *gopassStore) GetCollection(ctx context.Context, name string) (*CollectionData, error) {
	name = SanitizeName(name)
	meta, err := s.metaFor(ctx, s.mapper.MetaPath(name))
	if err != nil {
		// No metadata entry: the collection still exists if it has any items.
		items, ierr := s.Items(ctx, name)
		if ierr != nil || len(items) == 0 {
			return nil, fmt.Errorf("collection not found: %s", name)
		}

		return &CollectionData{Name: name, Label: name, Created: time.Now(), Locked: s.isLocked(name)}, nil
	}

	data := &CollectionData{Name: name, Label: name, Locked: s.isLocked(name)}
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

// CreateCollection writes a collection's metadata entry.
func (s *gopassStore) CreateCollection(ctx context.Context, name, label string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	return s.createCollectionLocked(ctx, name, label)
}

// createCollectionLocked writes a collection's metadata entry. The caller must
// hold opMu.
func (s *gopassStore) createCollectionLocked(ctx context.Context, name, label string) error {
	name = SanitizeName(name)
	now := time.Now().Format(time.RFC3339)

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

	metaPath := s.mapper.MetaPath(name)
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

	collPath := s.mapper.CollectionPath(name)
	if err := s.store.RemoveAll(ctx, collPath); err != nil {
		return err
	}
	s.invalidateMetaPrefix(collPath)

	return nil
}

// SetCollectionLabel updates a collection's label.
func (s *gopassStore) SetCollectionLabel(ctx context.Context, name, label string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	existing, err := s.GetCollection(ctx, name)
	if err != nil {
		return err
	}

	sec := secrets.New()
	sec.SetPassword("collection-metadata")
	for _, kv := range []struct{ k, v string }{
		{collLabelKey, encodeMetaValue(label)},
		{collCreatedKey, existing.Created.Format(time.RFC3339)},
		{collModifiedKey, time.Now().Format(time.RFC3339)},
	} {
		if err := sec.Set(kv.k, kv.v); err != nil {
			return fmt.Errorf("set %s: %w", kv.k, err)
		}
	}

	metaPath := s.mapper.MetaPath(name)
	if err := s.store.Set(ctx, metaPath, sec); err != nil {
		return err
	}
	s.invalidateMeta(metaPath)

	return nil
}

// Items returns all item IDs within a collection.
func (s *gopassStore) Items(ctx context.Context, collection string) ([]string, error) {
	allPaths, err := s.store.List(ctx)
	if err != nil {
		return nil, err
	}

	collPath := s.mapper.CollectionPath(collection)

	var items []string
	for _, p := range allPaths {
		if !strings.HasPrefix(p, collPath+"/") {
			continue
		}
		id := strings.TrimPrefix(p, collPath+"/")
		if id == "" || strings.Contains(id, "/") || strings.HasPrefix(id, "_") {
			continue
		}
		items = append(items, id)
	}
	sort.Strings(items)

	return items, nil
}

// GetItem returns an item, decrypting its secret fresh (never cached).
func (s *gopassStore) GetItem(ctx context.Context, collection, id string) (*ItemData, error) {
	itemPath := s.mapper.ItemPath(collection, id)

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
		s.metaCache[itemPath] = meta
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
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if item.ID == "" {
		id, err := newID('i')
		if err != nil {
			return "", err
		}
		item.ID = id
	}

	if _, err := s.GetCollection(ctx, collection); err != nil {
		if cerr := s.createCollectionLocked(ctx, collection, collection); cerr != nil {
			return "", fmt.Errorf("create collection: %w", cerr)
		}
	}

	now := time.Now()
	if item.Created.IsZero() {
		item.Created = now
	}
	item.Modified = now
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	if err := s.writeItem(ctx, collection, item); err != nil {
		return "", err
	}

	return item.ID, nil
}

// UpdateItem overwrites an existing item, preserving its creation time.
func (s *gopassStore) UpdateItem(ctx context.Context, collection, id string, item *ItemData) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	existing, err := s.GetItem(ctx, collection, id)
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
// The caller must hold opMu and must have loaded item from the store so its
// creation time and content type are preserved.
func (s *gopassStore) persistItemLocked(ctx context.Context, collection string, item *ItemData) error {
	item.Modified = time.Now()
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	return s.writeItem(ctx, collection, item)
}

// SetItemLabel updates only an item's label. The read-modify-write runs under
// opMu so a concurrent update to another field cannot be reverted.
func (s *gopassStore) SetItemLabel(ctx context.Context, collection, id, label string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	item, err := s.GetItem(ctx, collection, id)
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

	item, err := s.GetItem(ctx, collection, id)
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

	item, err := s.GetItem(ctx, collection, id)
	if err != nil {
		return err
	}
	item.Secret = secret
	if contentType != "" {
		item.ContentType = contentType
	}

	return s.persistItemLocked(ctx, collection, item)
}

// writeItem serializes an ItemData into a gopass secret. Simple single-line
// payloads are stored in the password field so the CLI can display them;
// anything else is base64 encoded under secretKey so arbitrary bytes survive
// the line-oriented format. Client attributes that use the reserved _ss_
// namespace are escaped.
func (s *gopassStore) writeItem(ctx context.Context, collection string, item *ItemData) error {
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

	itemPath := s.mapper.ItemPath(collection, item.ID)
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

	itemPath := s.mapper.ItemPath(collection, id)
	if err := s.store.Remove(ctx, itemPath); err != nil {
		return err
	}
	s.invalidateMeta(itemPath)

	return nil
}

// SearchItems returns items in a collection matching all given attributes.
func (s *gopassStore) SearchItems(ctx context.Context, collection string, attrs map[string]string) ([]*ItemData, error) {
	ids, err := s.Items(ctx, collection)
	if err != nil {
		return nil, err
	}

	var results []*ItemData
	for _, id := range ids {
		meta, err := s.metaFor(ctx, s.mapper.ItemPath(collection, id))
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

	debug.Log("secret-service: search %s for %v matched %d/%d", collection, attrs, len(results), len(ids))

	return results, nil
}

// SearchAllItems searches every collection for matching items.
func (s *gopassStore) SearchAllItems(ctx context.Context, attrs map[string]string) (map[string][]*ItemData, error) {
	collections, err := s.Collections(ctx)
	if err != nil {
		return nil, err
	}

	results := make(map[string][]*ItemData)
	for _, coll := range collections {
		items, err := s.SearchItems(ctx, coll, attrs)
		if err != nil {
			continue
		}
		if len(items) > 0 {
			results[coll] = items
		}
	}

	return results, nil
}

// LockCollection marks a collection locked in memory.
func (s *gopassStore) LockCollection(_ context.Context, name string) error {
	s.mu.Lock()
	s.locked[name] = true
	s.mu.Unlock()

	return nil
}

// UnlockCollection marks a collection unlocked in memory.
func (s *gopassStore) UnlockCollection(_ context.Context, name string) error {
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

// isAliasTarget reports whether a stored alias value names a collection that
// can be served. The value is used as a store path segment and as an object
// path element, so any other value is treated as if the alias was not set.
func isAliasTarget(name string) bool {
	return isPathSafe(name) && !strings.HasPrefix(name, "_")
}

// GetAlias resolves a collection alias. The "default" alias always exists.
func (s *gopassStore) GetAlias(ctx context.Context, alias string) (string, error) {
	sec, err := s.store.Get(ctx, s.mapper.AliasesPath(), "latest")
	if err != nil {
		if alias == "default" {
			return "default", nil
		}

		return "", fmt.Errorf("alias not found: %s", alias)
	}

	if val, ok := sec.Get(encodeAliasKey(alias)); ok && isAliasTarget(val) {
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

	aliases, err := s.Aliases(ctx)
	if err != nil {
		return fmt.Errorf("read aliases: %w", err)
	}

	if collection == "" {
		delete(aliases, alias)
	} else {
		aliases[alias] = collection
	}

	sec := secrets.New()
	sec.SetPassword("aliases")
	for k, v := range aliases {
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
	aliases := make(map[string]string)

	sec, err := s.store.Get(ctx, s.mapper.AliasesPath(), "latest")
	switch {
	case err == nil:
		for _, key := range sec.Keys() {
			if val, ok := sec.Get(key); ok && isAliasTarget(val) {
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
