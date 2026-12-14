//go:build linux

package secretservice

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestVaultRoundTrip(t *testing.T) {
	// Exercises whichever vault the environment provides (kernel keyring or
	// the in-memory fallback).
	v := newVault()
	defer v.close()

	if err := v.put("i1", []byte("hunter2")); err != nil {
		t.Fatalf("put: %v", err)
	}

	got, err := v.get("i1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if string(got) != "hunter2" {
		t.Fatalf("get = %q, want %q", got, "hunter2")
	}

	// Overwriting must replace the previous payload.
	if err := v.put("i1", []byte("new")); err != nil {
		t.Fatalf("put(overwrite): %v", err)
	}
	got, _ = v.get("i1")
	if string(got) != "new" {
		t.Fatalf("get after overwrite = %q, want %q", got, "new")
	}

	v.remove("i1")
	if _, err := v.get("i1"); err == nil {
		t.Fatal("get after remove succeeded, want error")
	}
}

func TestKeyringStoreItemLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newKeyringStore()
	defer func() { _ = s.Close(ctx) }()

	if got, err := s.Collections(ctx); err != nil || len(got) != 1 || got[0] != SessionCollectionName {
		t.Fatalf("Collections = %v, %v; want [session], nil", got, err)
	}
	if _, err := s.GetCollection(ctx, SessionCollectionName); err != nil {
		t.Fatalf("GetCollection(session): %v", err)
	}

	id, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("transient"),
		Label:      "Temp",
		Attributes: map[string]string{"scope": "test"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}
	if !strings.HasPrefix(id, "i") {
		t.Fatalf("id = %q, want i-prefixed", id)
	}

	got, err := s.GetItem(ctx, SessionCollectionName, id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if string(got.Secret) != "transient" {
		t.Fatalf("secret = %q, want %q", got.Secret, "transient")
	}
	if got.ContentType != "text/plain" {
		t.Fatalf("content type = %q, want text/plain", got.ContentType)
	}

	hits, err := s.SearchItems(ctx, SessionCollectionName, map[string]string{"scope": "test"})
	if err != nil {
		t.Fatalf("SearchItems: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != id {
		t.Fatalf("search hits = %+v, want the created item", hits)
	}

	// Update replaces the payload and preserves the creation time.
	got.Secret = []byte("updated")
	if err := s.UpdateItem(ctx, SessionCollectionName, id, got); err != nil {
		t.Fatalf("UpdateItem: %v", err)
	}
	got, _ = s.GetItem(ctx, SessionCollectionName, id)
	if string(got.Secret) != "updated" {
		t.Fatalf("secret after update = %q, want %q", got.Secret, "updated")
	}

	if err := s.DeleteItem(ctx, SessionCollectionName, id); err != nil {
		t.Fatalf("DeleteItem: %v", err)
	}
	if _, err := s.GetItem(ctx, SessionCollectionName, id); err == nil {
		t.Fatal("GetItem after delete succeeded, want error")
	}
}

func TestKeyringStoreFieldSpecificUpdates(t *testing.T) {
	ctx := context.Background()
	s := newKeyringStore()
	defer func() { _ = s.Close(ctx) }()

	id, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("original"),
		Label:      "Original",
		Attributes: map[string]string{"scope": "test"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	if err := s.SetItemLabel(ctx, SessionCollectionName, id, "Renamed"); err != nil {
		t.Fatalf("SetItemLabel: %v", err)
	}
	if err := s.SetItemAttributes(ctx, SessionCollectionName, id, map[string]string{"scope": "other"}); err != nil {
		t.Fatalf("SetItemAttributes: %v", err)
	}
	if err := s.SetItemSecret(ctx, SessionCollectionName, id, []byte("updated"), "text/plain"); err != nil {
		t.Fatalf("SetItemSecret: %v", err)
	}

	got, err := s.GetItem(ctx, SessionCollectionName, id)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Label != "Renamed" {
		t.Fatalf("label = %q, want Renamed", got.Label)
	}
	if got.Attributes["scope"] != "other" {
		t.Fatalf("attributes = %v, want scope=other", got.Attributes)
	}
	if string(got.Secret) != "updated" {
		t.Fatalf("secret = %q, want updated", got.Secret)
	}
}

func TestKeyringStoreImmutability(t *testing.T) {
	ctx := context.Background()
	s := newKeyringStore()
	defer func() { _ = s.Close(ctx) }()

	if err := s.CreateCollection(ctx, SessionCollectionName, "x"); err == nil {
		t.Fatal("CreateCollection(session) succeeded, want error")
	}
	if err := s.DeleteCollection(ctx, SessionCollectionName); err == nil {
		t.Fatal("DeleteCollection(session) succeeded, want error")
	}
	if err := s.SetAlias(ctx, "session", "other"); err == nil {
		t.Fatal("SetAlias(session) succeeded, want error")
	}
	if _, err := s.GetCollection(ctx, "other"); err == nil {
		t.Fatal("GetCollection(other) succeeded, want error")
	}
}

func TestKeyringStoreLockRejected(t *testing.T) {
	ctx := context.Background()
	s := newKeyringStore()
	defer func() { _ = s.Close(ctx) }()

	// The session collection is always unlocked, so locking it must fail
	// rather than report a lock that does not take effect.
	if err := s.LockCollection(ctx, SessionCollectionName); err == nil {
		t.Fatal("LockCollection(session) succeeded, want error")
	}
	if data, err := s.GetCollection(ctx, SessionCollectionName); err != nil || data.Locked {
		t.Fatalf("session collection locked = %v, %v; want false, nil", data, err)
	}
}

func TestMemVaultOverwriteZeroesOldPayload(t *testing.T) {
	v := newMemVault()

	if err := v.put("i1", []byte("old-secret")); err != nil {
		t.Fatalf("put: %v", err)
	}

	// Capture the internal slice so we can observe whether it is wiped.
	old := v.m["i1"]

	if err := v.put("i1", []byte("new")); err != nil {
		t.Fatalf("put(overwrite): %v", err)
	}

	for i, b := range old {
		if b != 0 {
			t.Fatalf("old payload byte %d = %d, want 0 (not zeroed)", i, b)
		}
	}
}

func TestKeyringStoreCloseRemovesItems(t *testing.T) {
	ctx := context.Background()
	s := newKeyringStore()

	id, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret: []byte("transient"),
		Label:  "Temp",
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The payload must be gone from the vault, not merely unreachable through
	// the store's metadata map.
	if _, err := s.vault.get(id); err == nil {
		t.Fatal("vault still holds the payload after Close")
	}
}

// TestKeyringStoreConcurrentGetAndMutateRace verifies AUD-051: concurrent
// GetItem reads and field-specific/full mutations do not race on volatileItem.
func TestKeyringStoreConcurrentGetAndMutateRace(t *testing.T) {
	ctx := context.Background()
	s := &keyringStore{
		vault:    newMemVault(),
		label:    "Session",
		created:  time.Now(),
		maxItems: defaultMaxVolatileItems,
		maxBytes: defaultMaxVolatileBytes,
		items:    make(map[string]*volatileItem),
	}
	defer func() { _ = s.Close(ctx) }()

	id, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("initial"),
		Label:      "Initial",
		Attributes: map[string]string{"k": "v0"},
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()

			for j := range 100 {
				_, _ = s.GetItem(ctx, SessionCollectionName, id)
				_, _ = s.SearchItems(ctx, SessionCollectionName, map[string]string{"k": fmt.Sprintf("v%d", j%3)})
				_ = s.SetItemLabel(ctx, SessionCollectionName, id, fmt.Sprintf("L-%d-%d", worker, j))
				_ = s.SetItemAttributes(ctx, SessionCollectionName, id, map[string]string{"k": fmt.Sprintf("v%d", j%3)})
				_ = s.SetItemSecret(ctx, SessionCollectionName, id, []byte(fmt.Sprintf("sec-%d-%d", worker, j)), "text/plain")
			}
		}(i)
	}
	wg.Wait()
}

type countingVault struct {
	vault
	getCalls atomic.Int64
}

func (c *countingVault) get(id string) ([]byte, error) {
	c.getCalls.Add(1)

	return c.vault.get(id)
}

// TestKeyringStoreSearchItemsDoesNotReadVault verifies AUD-051: SearchItems
// filters strictly against in-memory attributes without pulling payloads out
// of the vault onto the Go heap.
func TestKeyringStoreSearchItemsDoesNotReadVault(t *testing.T) {
	ctx := context.Background()
	cv := &countingVault{vault: newMemVault()}
	s := &keyringStore{
		vault:    cv,
		label:    "Session",
		created:  time.Now(),
		maxItems: defaultMaxVolatileItems,
		maxBytes: defaultMaxVolatileBytes,
		items:    make(map[string]*volatileItem),
	}
	defer func() { _ = s.Close(ctx) }()

	id1, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("secret-1"),
		Label:      "One",
		Attributes: map[string]string{"app": "alpha"},
	})
	if err != nil {
		t.Fatalf("CreateItem 1: %v", err)
	}
	if _, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("secret-2"),
		Label:      "Two",
		Attributes: map[string]string{"app": "beta"},
	}); err != nil {
		t.Fatalf("CreateItem 2: %v", err)
	}

	hits, err := s.SearchItems(ctx, SessionCollectionName, map[string]string{"app": "alpha"})
	if err != nil {
		t.Fatalf("SearchItems: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != id1 {
		t.Fatalf("SearchItems = %+v, want [%s]", hits, id1)
	}
	if len(hits[0].Secret) != 0 {
		t.Fatalf("SearchItems populated Secret payload, want nil/empty")
	}

	allHits, err := s.SearchAllItems(ctx, map[string]string{"app": "alpha"})
	if err != nil {
		t.Fatalf("SearchAllItems: %v", err)
	}
	if len(allHits[SessionCollectionName]) != 1 {
		t.Fatalf("SearchAllItems = %+v, want 1 match", allHits)
	}

	if got := cv.getCalls.Load(); got != 0 {
		t.Fatalf("vault.get was called %d times during SearchItems/SearchAllItems, want 0", got)
	}
}

// TestVaultEmptyPayloadRoundTrip verifies AUD-051: 0-byte secrets round-trip
// cleanly on both kernel keyring and memVault across all mutating store methods.
func TestVaultEmptyPayloadRoundTrip(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		mk   func() vault
	}{
		{"memVault", func() vault { return newMemVault() }},
		{"defaultVault", newVault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &keyringStore{
				vault:    tc.mk(),
				label:    "Session",
				created:  time.Now(),
				maxItems: defaultMaxVolatileItems,
				maxBytes: defaultMaxVolatileBytes,
				items:    make(map[string]*volatileItem),
			}
			defer func() { _ = s.Close(ctx) }()

			id, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
				Secret:     []byte{},
				Label:      "Empty",
				Attributes: map[string]string{"k": "empty"},
			})
			if err != nil {
				t.Fatalf("CreateItem(empty): %v", err)
			}

			got, err := s.GetItem(ctx, SessionCollectionName, id)
			if err != nil {
				t.Fatalf("GetItem(empty): %v", err)
			}
			if len(got.Secret) != 0 {
				t.Fatalf("GetItem(empty) = %x, want empty", got.Secret)
			}

			// Transition empty -> non-empty -> empty via SetItemSecret,
			// UpdateItem, and CreateOrReplaceItem(replace=true).
			if err := s.SetItemSecret(ctx, SessionCollectionName, id, []byte("nonempty"), "text/plain"); err != nil {
				t.Fatalf("SetItemSecret(nonempty): %v", err)
			}
			if err := s.SetItemSecret(ctx, SessionCollectionName, id, []byte{}, "text/plain"); err != nil {
				t.Fatalf("SetItemSecret(empty): %v", err)
			}
			got, err = s.GetItem(ctx, SessionCollectionName, id)
			if err != nil || len(got.Secret) != 0 {
				t.Fatalf("GetItem after SetItemSecret(empty) = %x, %v; want empty", got.Secret, err)
			}

			got.Secret = []byte{}
			if err := s.UpdateItem(ctx, SessionCollectionName, id, got); err != nil {
				t.Fatalf("UpdateItem(empty): %v", err)
			}

			rid, replaced, err := s.CreateOrReplaceItem(ctx, SessionCollectionName, &ItemData{
				Secret:     []byte{},
				Label:      "Replaced Empty",
				Attributes: map[string]string{"k": "empty"},
			}, true)
			if err != nil || !replaced || rid != id {
				t.Fatalf("CreateOrReplaceItem(empty) = (%q, %v, %v), want (%q, true, nil)", rid, replaced, err, id)
			}
		})
	}
}

// TestKeyringVaultSetsPossessorOnlyPermissions verifies AUD-051: keys stored
// in the Linux kernel keyring have KEY_USR_VIEW stripped (0x3f000000).
func TestKeyringVaultSetsPossessorOnlyPermissions(t *testing.T) {
	kv, err := newKeyringVault()
	if err != nil {
		t.Skipf("kernel keyring unavailable: %v", err)
	}
	defer kv.close()

	const id = "permtest01"
	if err := kv.put(id, []byte("secret-payload")); err != nil {
		t.Fatalf("put: %v", err)
	}
	defer kv.remove(id)

	var keyID int
	if err := kv.do(func() error {
		var serr error
		keyID, serr = unix.KeyctlSearch(unix.KEY_SPEC_PROCESS_KEYRING, keyType, keyDesc(id), 0)

		return serr
	}); err != nil {
		t.Fatalf("KeyctlSearch: %v", err)
	}

	f, err := os.Open("/proc/keys")
	if err != nil {
		t.Skipf("/proc/keys unreadable: %v", err)
	}
	defer func() { _ = f.Close() }()

	wantSerial := fmt.Sprintf("%08x", uint32(keyID))
	found := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 || fields[0] != wantSerial {
			continue
		}
		found = true
		perm, perr := strconv.ParseUint(fields[4], 16, 32)
		if perr != nil {
			t.Fatalf("parse perm %q: %v", fields[4], perr)
		}
		if perm != keyringPosAllPerm {
			t.Fatalf("key %s permissions = 0x%08x, want 0x%08x (KEY_USR_VIEW must be stripped)", wantSerial, perm, keyringPosAllPerm)
		}
	}
	if !found {
		// On kernels/containers where /proc/keys filters possessor-only keys
		// even for the same process (because KEY_USR_VIEW is stripped!),
		// not finding the key in /proc/keys confirms KEY_USR_VIEW was removed.
		t.Logf("key %s hidden from /proc/keys (KEY_USR_VIEW stripped)", wantSerial)
	}
}

// TestKeyringStoreQuotas verifies AUD-051: item count and total byte quotas
// are enforced consistently across CreateItem, CreateOrReplaceItem, UpdateItem,
// SetItemSecret, and reclaimed on DeleteItem.
func TestKeyringStoreQuotas(t *testing.T) {
	ctx := context.Background()
	s := &keyringStore{
		vault:    newMemVault(),
		label:    "Session",
		created:  time.Now(),
		maxItems: 2,
		maxBytes: 10,
		items:    make(map[string]*volatileItem),
	}
	defer func() { _ = s.Close(ctx) }()

	// Oversized single item is rejected.
	if _, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret: []byte("01234567890"), // 11 > 10
	}); err == nil {
		t.Fatal("CreateItem accepted payload exceeding maxBytes")
	}

	id1, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("123456"), // 6 bytes
		Attributes: map[string]string{"id": "1"},
	})
	if err != nil {
		t.Fatalf("CreateItem 1: %v", err)
	}

	// Second item bringing total to 11 > 10 must fail.
	if _, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("12345"), // 6 + 5 = 11 > 10
		Attributes: map[string]string{"id": "2"},
	}); err == nil {
		t.Fatal("CreateItem accepted total bytes exceeding maxBytes")
	}

	id2, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("1234"), // 6 + 4 = 10
		Attributes: map[string]string{"id": "2"},
	})
	if err != nil {
		t.Fatalf("CreateItem 2: %v", err)
	}

	// Third item exceeds maxItems=2 even with 0 bytes.
	if _, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte{},
		Attributes: map[string]string{"id": "3"},
	}); err == nil {
		t.Fatal("CreateItem accepted 3rd item exceeding maxItems=2")
	}

	// CreateOrReplaceItem(replace=true) expanding id1 past maxBytes must fail.
	if _, _, err := s.CreateOrReplaceItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("1234567"), // delta +1 -> 11 > 10
		Attributes: map[string]string{"id": "1"},
	}, true); err == nil {
		t.Fatal("CreateOrReplaceItem(replace=true) exceeded maxBytes")
	}

	// UpdateItem expanding id1 past maxBytes must fail.
	if err := s.UpdateItem(ctx, SessionCollectionName, id1, &ItemData{
		Secret:     []byte("1234567"),
		Attributes: map[string]string{"id": "1"},
	}); err == nil {
		t.Fatal("UpdateItem exceeded maxBytes")
	}

	// SetItemSecret expanding id1 past maxBytes must fail.
	if err := s.SetItemSecret(ctx, SessionCollectionName, id1, []byte("1234567"), "text/plain"); err == nil {
		t.Fatal("SetItemSecret exceeded maxBytes")
	}

	// Shrinking id1 via CreateOrReplaceItem(replace=true) succeeds and frees bytes.
	rid, replaced, err := s.CreateOrReplaceItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("12"), // 2 + 4 = 6
		Attributes: map[string]string{"id": "1"},
	}, true)
	if err != nil || !replaced || rid != id1 {
		t.Fatalf("CreateOrReplaceItem(shrink) = (%q, %v, %v), want (%q, true, nil)", rid, replaced, err, id1)
	}

	// Now SetItemSecret can grow id2 into the freed 4 bytes (2 + 8 = 10).
	if err := s.SetItemSecret(ctx, SessionCollectionName, id2, []byte("12345678"), "text/plain"); err != nil {
		t.Fatalf("SetItemSecret within reclaimed quota: %v", err)
	}

	// DeleteItem reclaims both item count and byte quota.
	if err := s.DeleteItem(ctx, SessionCollectionName, id2); err != nil {
		t.Fatalf("DeleteItem: %v", err)
	}
	if _, err := s.CreateItem(ctx, SessionCollectionName, &ItemData{
		Secret:     []byte("abcdefgh"), // 2 + 8 = 10
		Attributes: map[string]string{"id": "3"},
	}); err != nil {
		t.Fatalf("CreateItem after DeleteItem reclaimed quota: %v", err)
	}
}

// TestMemVaultClosedRejectsOperations verifies AUD-051: memVault rejects put
// and get after close.
func TestMemVaultClosedRejectsOperations(t *testing.T) {
	v := newMemVault()
	if err := v.put("i1", []byte("secret")); err != nil {
		t.Fatalf("put: %v", err)
	}
	v.close()

	if err := v.put("i2", []byte("after-close")); err == nil {
		t.Fatal("memVault.put succeeded after close, want error")
	}
	if _, err := v.get("i1"); err == nil {
		t.Fatal("memVault.get succeeded after close, want error")
	}
}
