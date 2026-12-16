//go:build linux

package secretservice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
)

// fakeStore is a minimal in-memory gopass.Store used to test gopassStore
// without GPG or a real password store. It round-trips raw bytes through
// secparse.Parse (or secrets.ParseAKV when ShowParsing is disabled), matching
// leaf.Store.Get in production.
type fakeStore struct {
	mu        sync.RWMutex
	entries   map[string][]byte
	getCalls  []string
	lockCalls int
}

func newFakeStore() *fakeStore {
	return &fakeStore{entries: make(map[string][]byte)}
}

func (f *fakeStore) String() string { return "fake" }

func (f *fakeStore) setRaw(name string, raw []byte) {
	f.mu.Lock()
	cp := make([]byte, len(raw))
	copy(cp, raw)
	f.entries[name] = cp
	f.mu.Unlock()
}

func (f *fakeStore) getCountFor(name string) int {
	f.mu.RLock()
	defer f.mu.RUnlock()

	n := 0
	for _, c := range f.getCalls {
		if c == name {
			n++
		}
	}

	return n
}

func (f *fakeStore) resetGetCalls() {
	f.mu.Lock()
	f.getCalls = nil
	f.mu.Unlock()
}

func (f *fakeStore) recordedGets() []string {
	f.mu.RLock()
	defer f.mu.RUnlock()

	out := make([]string, len(f.getCalls))
	copy(out, f.getCalls)

	return out
}

func (f *fakeStore) lockCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()

	return f.lockCalls
}

func (f *fakeStore) Lock() error {
	f.mu.Lock()
	f.lockCalls++
	f.mu.Unlock()

	return nil
}

func (f *fakeStore) List(context.Context) ([]string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()

	out := make([]string, 0, len(f.entries))
	for k := range f.entries {
		out = append(out, k)
	}

	return out, nil
}

func (f *fakeStore) AuditList(ctx context.Context) ([]string, error) { return f.List(ctx) }

func (f *fakeStore) Get(ctx context.Context, name, _ string) (gopass.Secret, error) {
	f.mu.Lock()
	f.getCalls = append(f.getCalls, name)
	raw, ok := f.entries[name]
	if !ok {
		f.mu.Unlock()

		return nil, store.ErrNotFound
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	f.mu.Unlock()

	if !ctxutil.IsShowParsing(ctx) {
		return secrets.ParseAKV(cp), nil
	}

	return secparse.Parse(cp)
}

func (f *fakeStore) Set(_ context.Context, name string, sec gopass.Byter) error {
	raw := sec.Bytes()
	cp := make([]byte, len(raw))
	copy(cp, raw)

	f.mu.Lock()
	f.entries[name] = cp
	f.mu.Unlock()

	return nil
}

func (f *fakeStore) Revisions(context.Context, string) ([]string, error) { return nil, nil }

func (f *fakeStore) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, ok := f.entries[name]; !ok {
		return fmt.Errorf("not found: %s", name)
	}
	delete(f.entries, name)

	return nil
}

func (f *fakeStore) RemoveAll(_ context.Context, prefix string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for k := range f.entries {
		if k == prefix || strings.HasPrefix(k, prefix+"/") {
			delete(f.entries, k)
		}
	}

	return nil
}

func (f *fakeStore) Rename(context.Context, string, string) error { return nil }

func (f *fakeStore) Sync(context.Context) error { return nil }

func (f *fakeStore) Close(context.Context) error { return nil }

func newTestStore() *gopassStore {
	return newGopassStoreWithBackend(newFakeStore(), "secret-service")
}

func TestStoreItemLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:      []byte("s3cr3t"),
		Label:       "GitHub",
		ContentType: "text/plain",
		Attributes:  map[string]string{"username": "octocat", "service": "github.com"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}
	if !strings.HasPrefix(id, "i") || strings.Contains(id, "-") {
		t.Fatalf("id = %q, want i-prefixed hyphen-free", id)
	}

	// GetSecret round-trips the password and attributes.
	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if string(got.Secret) != "s3cr3t" {
		t.Fatalf("secret = %q, want %q", got.Secret, "s3cr3t")
	}
	if got.Label != "GitHub" {
		t.Fatalf("label = %q, want %q", got.Label, "GitHub")
	}
	if got.Attributes["username"] != "octocat" {
		t.Fatalf("username = %q, want %q", got.Attributes["username"], "octocat")
	}
}

func TestStoreSearchAndCacheInvalidation(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("pw"),
		Label:      "One",
		Attributes: map[string]string{"app": "mail"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	hits, err := s.SearchItems(ctx, "default", map[string]string{"app": "mail"})
	if err != nil {
		t.Fatalf("SearchItems: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != id {
		t.Fatalf("search hits = %+v, want the created item", hits)
	}

	// A non-matching query returns nothing.
	hits, _ = s.SearchItems(ctx, "default", map[string]string{"app": "chat"})
	if len(hits) != 0 {
		t.Fatalf("non-matching search returned %d hits, want 0", len(hits))
	}

	// Updating attributes must invalidate the metadata cache.
	upd, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	upd.Attributes = map[string]string{"app": "chat"}
	if err := s.UpdateItem(ctx, "default", id, upd); err != nil {
		t.Fatalf("UpdateItem: %v", err)
	}

	hits, _ = s.SearchItems(ctx, "default", map[string]string{"app": "chat"})
	if len(hits) != 1 {
		t.Fatalf("post-update search returned %d hits, want 1", len(hits))
	}
	hits, _ = s.SearchItems(ctx, "default", map[string]string{"app": "mail"})
	if len(hits) != 0 {
		t.Fatalf("stale search returned %d hits, want 0", len(hits))
	}
}

func TestStoreAliases(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	if got, err := s.GetAlias(ctx, "default"); err != nil || got != "default" {
		t.Fatalf("default alias = %q, %v; want default, nil", got, err)
	}

	if err := s.SetAlias(ctx, "login", "default"); err != nil {
		t.Fatalf("SetAlias: %v", err)
	}
	if got, err := s.GetAlias(ctx, "login"); err != nil || got != "default" {
		t.Fatalf("login alias = %q, %v; want default, nil", got, err)
	}

	if err := s.SetAlias(ctx, "login", ""); err != nil {
		t.Fatalf("SetAlias(remove): %v", err)
	}
	if _, err := s.GetAlias(ctx, "login"); err == nil {
		t.Fatal("login alias still resolves after removal")
	}
}

func TestStoreLockState(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	if err := s.LockCollection(ctx, "default"); err != nil {
		t.Fatalf("LockCollection: %v", err)
	}
	if data, _ := s.GetCollection(ctx, "default"); !data.Locked {
		t.Fatal("collection not locked")
	}
	if err := s.UnlockCollection(ctx, "default"); err != nil {
		t.Fatalf("UnlockCollection: %v", err)
	}
	if data, _ := s.GetCollection(ctx, "default"); data.Locked {
		t.Fatal("collection still locked")
	}
}

func TestSanitizeName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"default", "default"},
		{"a/b", "a_b"},
		{"a b", "a_b"},
		{".", "_"},
		{"..", "__"},
	} {
		if got := SanitizeName(tc.in); got != tc.want {
			t.Fatalf("SanitizeName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStoreMetadataTimestamps(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	before := time.Now().Add(-time.Second)
	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret: []byte("pw"),
		Label:  "One",
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Created.Before(before) {
		t.Fatalf("created = %v, want >= %v", got.Created, before)
	}
	if got.ContentType != "text/plain" {
		t.Fatalf("content type = %q, want text/plain", got.ContentType)
	}
}

func TestStoreBinarySafeSecret(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	// Arbitrary bytes, including newlines and a line that looks like a gopass
	// key/value pair, must survive the round-trip unchanged.
	payload := []byte("line1\nline2: looks-like-attribute\n\x00\xffbinary")

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret: payload,
		Label:  "Binary",
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if string(got.Secret) != string(payload) {
		t.Fatalf("secret = %q, want %q", got.Secret, payload)
	}
	if len(got.Attributes) != 0 {
		t.Fatalf("attributes = %v, want none", got.Attributes)
	}
}

func TestStoreSimpleSecretStaysCLIReadable(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret: []byte("s3cr3t-value"),
		Label:  "Simple",
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	// A simple single-line secret must live in the password field so that
	// `gopass show` displays it directly, not as a base64 blob.
	backend, ok := s.store.(*fakeStore)
	if !ok {
		t.Fatalf("unexpected backend type %T", s.store)
	}
	sec, err := backend.Get(ctx, s.mapper.ItemPath("default", id), "latest")
	if err != nil {
		t.Fatalf("backend Get: %v", err)
	}
	if sec.Password() != "s3cr3t-value" {
		t.Fatalf("password field = %q, want %q", sec.Password(), "s3cr3t-value")
	}
	if _, ok := sec.Get(secretKey); ok {
		t.Fatal("simple secret was base64 encoded unnecessarily")
	}
}

func TestStoreReservedAttributeEscaping(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret: []byte("pw"),
		Label:  "Real Label",
		Attributes: map[string]string{
			"_ss_label": "attacker",
			"service":   "example.com",
		},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Label != "Real Label" {
		t.Fatalf("label = %q, want %q (reserved attribute overwrote it)", got.Label, "Real Label")
	}
	if got.Attributes["_ss_label"] != "attacker" {
		t.Fatalf("_ss_label attribute = %q, want %q", got.Attributes["_ss_label"], "attacker")
	}
	if got.Attributes["service"] != "example.com" {
		t.Fatalf("service attribute = %q, want %q", got.Attributes["service"], "example.com")
	}
}

func TestStoreAliasConcurrentUpdates(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	const n = 20

	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = s.SetAlias(ctx, fmt.Sprintf("alias%d", i), "default")
		}(i)
	}
	wg.Wait()

	aliases, err := s.Aliases(ctx)
	if err != nil {
		t.Fatalf("Aliases: %v", err)
	}
	for i := range n {
		key := fmt.Sprintf("alias%d", i)
		if aliases[key] != "default" {
			t.Fatalf("alias %q = %q, want default (lost update)", key, aliases[key])
		}
	}
}

func TestStoreAttributeRoundTripLossless(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	// Attribute names and values are arbitrary D-Bus strings. Names containing
	// the AKV separator and values containing newlines or the separator must
	// survive the round-trip unchanged.
	attrs := map[string]string{
		"a: b":       "line1\nline2",
		"service":    "example.com",
		"multi: key": "value: with: colons",
		"empty":      "",
	}

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("pw"),
		Label:      "Lossless",
		Attributes: attrs,
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if len(got.Attributes) != len(attrs) {
		t.Fatalf("attributes = %v, want %v", got.Attributes, attrs)
	}
	for k, v := range attrs {
		if got.Attributes[k] != v {
			t.Fatalf("attribute %q = %q, want %q", k, got.Attributes[k], v)
		}
	}

	// Search must match on the decoded values.
	hits, err := s.SearchItems(ctx, "default", map[string]string{"a: b": "line1\nline2"})
	if err != nil {
		t.Fatalf("SearchItems: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("search returned %d hits, want 1", len(hits))
	}
}

func TestStoreCollectionModifiedUpdatesOnLabelChange(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}

	before, err := s.GetCollection(ctx, "default")
	if err != nil {
		t.Fatalf("GetCollection: %v", err)
	}

	// Timestamps are stored with RFC3339 second precision, so wait long
	// enough for the label change to land in a later second.
	time.Sleep(1100 * time.Millisecond)
	if err := s.SetCollectionLabel(ctx, "default", "Renamed"); err != nil {
		t.Fatalf("SetCollectionLabel: %v", err)
	}

	after, err := s.GetCollection(ctx, "default")
	if err != nil {
		t.Fatalf("GetCollection: %v", err)
	}
	if after.Label != "Renamed" {
		t.Fatalf("label = %q, want Renamed", after.Label)
	}
	if !after.Modified.After(before.Modified) {
		t.Fatalf("modified = %v, want after %v", after.Modified, before.Modified)
	}
}

func TestStoreLabelRoundTripLossless(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	// Labels are arbitrary D-Bus strings. A label containing a line break must
	// not be truncated or inject reserved fields on reload.
	label := "line1\n_ss_secret: injected"

	if err := s.CreateCollection(ctx, "default", label); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	coll, err := s.GetCollection(ctx, "default")
	if err != nil {
		t.Fatalf("GetCollection: %v", err)
	}
	if coll.Label != label {
		t.Fatalf("collection label = %q, want %q", coll.Label, label)
	}

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret: []byte("pw"),
		Label:  label,
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}
	item, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if item.Label != label {
		t.Fatalf("item label = %q, want %q", item.Label, label)
	}
	if string(item.Secret) != "pw" {
		t.Fatalf("secret = %q, want pw", item.Secret)
	}
}

func TestStoreAliasRoundTripLossless(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	// Alias names are arbitrary D-Bus strings but are used as AKV keys, which
	// cannot contain the separator or a line break.
	alias := "a: b\nc"

	if err := s.SetAlias(ctx, alias, "default"); err != nil {
		t.Fatalf("SetAlias: %v", err)
	}
	got, err := s.GetAlias(ctx, alias)
	if err != nil {
		t.Fatalf("GetAlias: %v", err)
	}
	if got != "default" {
		t.Fatalf("alias = %q, want default", got)
	}

	aliases, err := s.Aliases(ctx)
	if err != nil {
		t.Fatalf("Aliases: %v", err)
	}
	if aliases[alias] != "default" {
		t.Fatalf("aliases[%q] = %q, want default", alias, aliases[alias])
	}
}

func TestStoreMarkerPrefixedValueRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	// A value that already starts with the base64 marker must be encoded too,
	// otherwise it would be decoded as if it were encoded data.
	value := attrValueEncodedPrefix + "YQ=="

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("pw"),
		Label:      "Marker",
		Attributes: map[string]string{"key": value},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}
	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Attributes["key"] != value {
		t.Fatalf("attribute = %q, want %q", got.Attributes["key"], value)
	}
}

func TestStoreFieldSpecificUpdatesPreserveOtherFields(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:      []byte("original"),
		Label:       "Original",
		ContentType: "text/plain",
		Attributes:  map[string]string{"service": "example.com"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	// Updating the label must not disturb the secret or attributes.
	if err := s.SetItemLabel(ctx, "default", id, "Renamed"); err != nil {
		t.Fatalf("SetItemLabel: %v", err)
	}
	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Label != "Renamed" {
		t.Fatalf("label = %q, want Renamed", got.Label)
	}
	if string(got.Secret) != "original" {
		t.Fatalf("secret = %q, want original", got.Secret)
	}
	if got.Attributes["service"] != "example.com" {
		t.Fatalf("attributes = %v, want service=example.com", got.Attributes)
	}

	// Updating the attributes must not disturb the label or secret.
	if err := s.SetItemAttributes(ctx, "default", id, map[string]string{"service": "other.com"}); err != nil {
		t.Fatalf("SetItemAttributes: %v", err)
	}
	got, err = s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Label != "Renamed" {
		t.Fatalf("label = %q, want Renamed", got.Label)
	}
	if string(got.Secret) != "original" {
		t.Fatalf("secret = %q, want original", got.Secret)
	}
	if got.Attributes["service"] != "other.com" {
		t.Fatalf("attributes = %v, want service=other.com", got.Attributes)
	}

	// Updating the secret must not disturb the label or attributes.
	if err := s.SetItemSecret(ctx, "default", id, []byte("updated"), "text/plain"); err != nil {
		t.Fatalf("SetItemSecret: %v", err)
	}
	got, err = s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Label != "Renamed" {
		t.Fatalf("label = %q, want Renamed", got.Label)
	}
	if string(got.Secret) != "updated" {
		t.Fatalf("secret = %q, want updated", got.Secret)
	}
	if got.Attributes["service"] != "other.com" {
		t.Fatalf("attributes = %v, want service=other.com", got.Attributes)
	}
}

func TestStoreConcurrentFieldUpdatesDoNotLoseData(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("original"),
		Label:      "Original",
		Attributes: map[string]string{"service": "example.com"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	// A label update and an attribute update racing on the same item must both
	// survive: a full read-modify-write of the whole item would revert one of
	// them.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = s.SetItemLabel(ctx, "default", id, "Renamed")
	}()
	go func() {
		defer wg.Done()
		_ = s.SetItemAttributes(ctx, "default", id, map[string]string{"service": "other.com"})
	}()
	wg.Wait()

	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Label != "Renamed" {
		t.Fatalf("label = %q, want Renamed (lost update)", got.Label)
	}
	if got.Attributes["service"] != "other.com" {
		t.Fatalf("attributes = %v, want service=other.com (lost update)", got.Attributes)
	}
	if string(got.Secret) != "original" {
		t.Fatalf("secret = %q, want original", got.Secret)
	}
}

func TestStoreAttributeAndAliasInjectionResistance(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	// Adversarial attribute names that previously injected reserved AKV lines,
	// collided via TrimSpace, or triggered YAML reclassification.
	evilAttrs := map[string]string{
		"_ss_x\n_ss_secret":      "cHduZWQ=",
		"_ss_x\n---\n_ss_secret": "cHduZWQ=",
		" _ss_secret":            "cHduZWQ=",
		"_ss_secret ":            "cHduZWQ=",
		"\t_ss_label":            "hijacked",
		"_ss_x: y":               "val",
		"---":                    "yaml-sep",
		"---foo":                 "yaml-prefix",
		"":                       "empty-key",
		"_ss_attr_nested":        "nested1",
		"_ss_attrb64_nested":     "nested2",
		"normal":                 "ok",
	}

	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("real-secret"),
		Label:      "Real Label",
		Attributes: evilAttrs,
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	got, err := s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if string(got.Secret) != "real-secret" {
		t.Fatalf("secret was corrupted/overwritten: got %q, want %q", got.Secret, "real-secret")
	}
	if got.Label != "Real Label" {
		t.Fatalf("label was corrupted/overwritten: got %q, want %q", got.Label, "Real Label")
	}
	if !attributesEqual(got.Attributes, evilAttrs) {
		t.Fatalf("attributes mismatch:\ngot:  %#v\nwant: %#v", got.Attributes, evilAttrs)
	}

	// Verify SetItemAttributes with the same adversarial keys preserves the secret.
	if err := s.SetItemAttributes(ctx, "default", id, map[string]string{
		" _ss_secret":            "b3ZlcndyaXR0ZW4=",
		"_ss_x\n---\n_ss_secret": "b3ZlcndyaXR0ZW4=",
	}); err != nil {
		t.Fatalf("SetItemAttributes: %v", err)
	}
	got, err = s.GetItem(ctx, "default", id)
	if err != nil {
		t.Fatalf("GetItem after SetItemAttributes: %v", err)
	}
	if string(got.Secret) != "real-secret" {
		t.Fatalf("SetItemAttributes overwrote secret: got %q, want %q", got.Secret, "real-secret")
	}
}

func TestStoreSpecialSecretPayloadsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	payloads := []string{
		"---",
		"  ---  ",
		"GOPASS-SECRET-1.0",
		"  GOPASS-SECRET-1.0  ",
		"GOPASS-SECRET-1.0\nContent-Type: text/plain",
		"gopass://other/secret",
	}

	for _, payload := range payloads {
		t.Run(fmt.Sprintf("payload_%q", payload), func(t *testing.T) {
			id, err := s.CreateItem(ctx, "default", &ItemData{
				Secret:     []byte(payload),
				Label:      "Special",
				Attributes: map[string]string{"kind": "edge"},
			})
			if err != nil {
				t.Fatalf("CreateItem(%q): %v", payload, err)
			}

			got, err := s.GetItem(ctx, "default", id)
			if err != nil {
				t.Fatalf("GetItem(%q): %v", payload, err)
			}
			if string(got.Secret) != payload {
				t.Fatalf("secret = %q, want %q", got.Secret, payload)
			}
			if got.Label != "Special" {
				t.Fatalf("label = %q, want Special", got.Label)
			}
			if got.Created.IsZero() {
				t.Fatal("created timestamp lost on round-trip")
			}
		})
	}
}

func TestStoreAliasInjectionAndYAMLNoPanic(t *testing.T) {
	ctx := context.Background()
	backend := newFakeStore()
	s := newGopassStoreWithBackend(backend, "secret-service")

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection(default): %v", err)
	}
	if err := s.CreateCollection(ctx, "other", "Other"); err != nil {
		t.Fatalf("CreateCollection(other): %v", err)
	}

	// Whitespace-padded and special aliases must not hijack "default".
	for _, alias := range []string{" default", "default ", "---", "", `a\`, "."} {
		if err := s.SetAlias(ctx, alias, "other"); err != nil {
			t.Fatalf("SetAlias(%q): %v", alias, err)
		}
		got, err := s.GetAlias(ctx, alias)
		if err != nil || got != "other" {
			t.Fatalf("GetAlias(%q) = (%q, %v), want (other, nil)", alias, got, err)
		}
	}

	if got, err := s.GetAlias(ctx, "default"); err != nil || got != "default" {
		t.Fatalf("default alias hijacked: got (%q, %v), want (default, nil)", got, err)
	}

	// Reject setting an alias target to session or invalid names.
	if err := s.SetAlias(ctx, "default", SessionCollectionName); err == nil {
		t.Fatal("SetAlias to session succeeded, want error")
	}
	if err := s.SetAlias(ctx, "evil", "_meta"); err == nil {
		t.Fatal("SetAlias to _meta succeeded, want error")
	}

	// Even if _aliases on disk was manually edited into YAML format, reading
	// special keys must not panic (WithShowParsing(ctx, false) parses as AKV).
	backend.setRaw("secret-service/_aliases", []byte("aliases\n---\ndefault: other\n"))
	for _, q := range []string{"", `a\`, ".", "default"} {
		_, _ = s.GetAlias(ctx, q)
	}
}

func TestStorePrefixConfinementDefenseInDepth(t *testing.T) {
	ctx := context.Background()
	backend := newFakeStore()
	backend.setRaw("personal/bank", []byte("super-secret\n"))
	backend.setRaw("secret-service", []byte("prefix-root-secret\n"))
	s := newGopassStoreWithBackend(backend, "secret-service")

	if _, err := s.GetItem(ctx, "default", ".."); !errors.Is(err, errInvalidPath) {
		t.Fatalf("GetItem(..) err = %v, want errInvalidPath", err)
	}
	if _, err := s.GetItem(ctx, "default", "."); !errors.Is(err, errInvalidPath) {
		t.Fatalf("GetItem(.) err = %v, want errInvalidPath", err)
	}
	if _, err := s.GetItem(ctx, "default", "../../personal/bank"); !errors.Is(err, errInvalidPath) {
		t.Fatalf("GetItem(../../personal/bank) err = %v, want errInvalidPath", err)
	}
	if _, err := s.GetItem(ctx, "default", "_meta"); !errors.Is(err, errInvalidPath) {
		t.Fatalf("GetItem(_meta) err = %v, want errInvalidPath", err)
	}
	if err := s.DeleteItem(ctx, "default", "../../personal/bank"); !errors.Is(err, errInvalidPath) {
		t.Fatalf("DeleteItem traversal err = %v, want errInvalidPath", err)
	}
	if err := s.CreateCollection(ctx, SessionCollectionName, "Session"); !errors.Is(err, errInvalidPath) {
		t.Fatalf("CreateCollection(session) err = %v, want errInvalidPath", err)
	}

	if gets := backend.recordedGets(); len(gets) != 0 {
		t.Fatalf("backend.Get called for rejected paths: %v", gets)
	}
}

func TestStoreLockedSkipsDecryptionAndLocksBackend(t *testing.T) {
	ctx := context.Background()
	backend := newFakeStore()
	s := newGopassStoreWithBackend(backend, "secret-service")

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection(default): %v", err)
	}
	if err := s.CreateCollection(ctx, "work", "Work"); err != nil {
		t.Fatalf("CreateCollection(work): %v", err)
	}
	id, err := s.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("topsecret"),
		Label:      "Secret",
		Attributes: map[string]string{"app": "mail"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	// Locking one of two collections must NOT lock the shared backend yet.
	if err := s.LockCollection(ctx, "default"); err != nil {
		t.Fatalf("LockCollection(default): %v", err)
	}
	if backend.lockCount() != 0 {
		t.Fatalf("backend.Lock called with unlocked collection remaining: count=%d", backend.lockCount())
	}

	// While locked, SearchItems/SearchAllItems/GetCollection must NOT decrypt.
	backend.resetGetCalls()
	hits, err := s.SearchItems(ctx, "default", map[string]string{"app": "mail"})
	if err != nil || len(hits) != 0 {
		t.Fatalf("SearchItems on locked collection = (%v, %v), want empty", hits, err)
	}
	if _, err := s.GetCollection(ctx, "default"); err != nil {
		t.Fatalf("GetCollection(locked): %v", err)
	}
	if gets := backend.recordedGets(); len(gets) != 0 {
		t.Fatalf("locked collection decrypted entries: %v", gets)
	}

	// Mutations against locked collection fail with errCollectionLocked.
	if err := s.SetCollectionLabel(ctx, "default", "New"); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("SetCollectionLabel(locked) = %v, want errCollectionLocked", err)
	}
	if err := s.DeleteCollection(ctx, "default"); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("DeleteCollection(locked) = %v, want errCollectionLocked", err)
	}
	if err := s.SetItemLabel(ctx, "default", id, "New"); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("SetItemLabel(locked) = %v, want errCollectionLocked", err)
	}
	if err := s.SetItemAttributes(ctx, "default", id, map[string]string{"k": "v"}); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("SetItemAttributes(locked) = %v, want errCollectionLocked", err)
	}
	if err := s.SetItemSecret(ctx, "default", id, []byte("x"), "text/plain"); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("SetItemSecret(locked) = %v, want errCollectionLocked", err)
	}
	if err := s.DeleteItem(ctx, "default", id); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("DeleteItem(locked) = %v, want errCollectionLocked", err)
	}

	// Locking the second (last remaining) persistent collection must call backend.Lock().
	if err := s.LockCollection(ctx, "work"); err != nil {
		t.Fatalf("LockCollection(work): %v", err)
	}
	if backend.lockCount() != 1 {
		t.Fatalf("backend.Lock count = %d, want 1", backend.lockCount())
	}
}

func TestStoreMetaCacheBoundsAndTTL(t *testing.T) {
	ctx := context.Background()
	backend := newFakeStore()
	s := newGopassStoreWithBackend(backend, "secret-service")

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.metaCacheMax = 2
	s.metaCacheTTL = 10 * time.Second

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}

	ids := make([]string, 3)
	for i := range 3 {
		now = now.Add(time.Second)
		id, err := s.CreateItem(ctx, "default", &ItemData{
			Secret:     []byte("pw"),
			Attributes: map[string]string{"idx": fmt.Sprintf("%d", i)},
		})
		if err != nil {
			t.Fatalf("CreateItem(%d): %v", i, err)
		}
		ids[i] = id
	}

	// Populate cache for all 3 items; max size must never exceed 2.
	for _, id := range ids {
		now = now.Add(time.Second)
		if _, err := s.GetItem(ctx, "default", id); err != nil {
			t.Fatalf("GetItem: %v", err)
		}
	}
	s.cacheMu.RLock()
	cacheLen := len(s.metaCache)
	s.cacheMu.RUnlock()
	if cacheLen > 2 {
		t.Fatalf("metaCache size = %d, want <= 2", cacheLen)
	}

	// Advance past TTL: SearchItems must re-read from backend instead of using expired cache.
	backend.resetGetCalls()
	now = now.Add(20 * time.Second)
	hits, err := s.SearchItems(ctx, "default", map[string]string{"idx": "2"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchItems after TTL = (%v, %v), want 1 hit", hits, err)
	}
	if backend.getCountFor(s.mapper.ItemPath("default", ids[2])) == 0 {
		t.Fatal("expired metaCache entry was not refreshed from backend")
	}
}

func TestStoreConcurrentCreateOrReplaceAndReadWriteClose(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	if err := s.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}

	// Concurrent CreateOrReplaceItem(replace=true) with identical attributes must
	// never create duplicate items.
	const workers = 16
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := s.CreateOrReplaceItem(ctx, "default", &ItemData{
				Secret:     []byte(fmt.Sprintf("pw-%d", i)),
				Label:      fmt.Sprintf("Label-%d", i),
				Attributes: map[string]string{"service": "example.com", "user": "alice"},
			}, true)
			if err != nil {
				t.Errorf("CreateOrReplaceItem(%d): %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	items, err := s.Items(ctx, "default")
	if err != nil {
		t.Fatalf("Items: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("CreateOrReplaceItem(replace=true) created %d items, want 1", len(items))
	}

	// Concurrent CreateCollection must succeed exactly once.
	var created int
	var mu sync.Mutex
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.CreateCollection(ctx, "raced", "Raced")
			if err == nil {
				mu.Lock()
				created++
				mu.Unlock()
			} else if !errors.Is(err, errCollectionExists) {
				t.Errorf("unexpected CreateCollection error: %v", err)
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("concurrent CreateCollection succeeded %d times, want 1", created)
	}

	// Concurrent reads, writes, and Close must remain race-free under -race.
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = s.SearchItems(ctx, "default", map[string]string{"service": "example.com"})
			_, _ = s.GetItem(ctx, "default", items[0])
			_, _ = s.Aliases(ctx)
		}()
		go func() {
			defer wg.Done()
			_ = s.SetItemLabel(ctx, "default", items[0], "Updated")
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = s.Close(ctx)
	}()
	wg.Wait()
}

func TestStoreSearchDebugLogRedactsAttributes(t *testing.T) {
	const sentinel = "sensitive-user@corp.example"

	if os.Getenv("GOPASS_TEST_SEARCH_DEBUG_HELPER") == "1" {
		ctx := context.Background()
		s := newTestStore()
		_ = s.CreateCollection(ctx, "default", "Default")
		_, _ = s.SearchItems(ctx, "default", map[string]string{"username": sentinel})

		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestStoreSearchDebugLogRedactsAttributes$")
	cmd.Env = append(os.Environ(),
		"GOPASS_TEST_SEARCH_DEBUG_HELPER=1",
		"GOPASS_DEBUG=true",
		"GOPASS_DEBUG_LOG_SECRETS=",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("debug helper failed: %v\n%s", err, out)
	}
	logStr := string(out)
	if !strings.Contains(logStr, "secret-service: search default for (elided)") {
		t.Fatalf("expected redacted search log line, got:\n%s", logStr)
	}
	if strings.Contains(logStr, sentinel) {
		t.Fatalf("raw search attribute leaked to debug log:\n%s", logStr)
	}
}

func TestStoreAliasTargets(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()

	sec := secrets.New()
	sec.SetPassword("aliases")
	for alias, target := range map[string]string{
		"default": "../x",
		"login":   "../work",
		"nested":  "a/b",
		"meta":    "_meta",
		"good":    "work",
	} {
		if err := sec.Set(encodeAliasKey(alias), target); err != nil {
			t.Fatalf("Set(%q): %v", alias, err)
		}
	}
	if err := s.store.Set(ctx, s.mapper.AliasesPath(), sec); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if got, err := s.GetAlias(ctx, "default"); err != nil || got != "default" {
		t.Errorf("GetAlias(default) = %q, %v; want default, nil", got, err)
	}
	if got, err := s.GetAlias(ctx, "good"); err != nil || got != "work" {
		t.Errorf("GetAlias(good) = %q, %v; want work, nil", got, err)
	}
	for _, alias := range []string{"login", "nested", "meta"} {
		if got, err := s.GetAlias(ctx, alias); err == nil {
			t.Errorf("GetAlias(%s) = %q, nil; want an error", alias, got)
		}
	}

	aliases, err := s.Aliases(ctx)
	if err != nil {
		t.Fatalf("Aliases: %v", err)
	}
	if len(aliases) != 2 || aliases["default"] != "default" || aliases["good"] != "work" {
		t.Errorf("Aliases() = %v; want default and good only", aliases)
	}
}
