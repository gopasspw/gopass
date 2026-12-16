//go:build linux

package secretservice

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestCollectionLockedEnforcement verifies AUD-048: a locked collection rejects
// Delete and Properties.Set(Label) with IsLocked, and SearchItems skips decrypting.
func TestCollectionLockedEnforcement(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	session := openPlainSession(t, env.client)
	svcObj := env.client.Object(ServiceName, ServicePath)
	collPath := CollectionDBusPath("default")
	collObj := env.client.Object(ServiceName, collPath)

	// Create an item while unlocked.
	var itemPath, prompt dbus.ObjectPath
	if err := collObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{
			ItemIface + ".Label":      dbus.MakeVariant("Account"),
			ItemIface + ".Attributes": dbus.MakeVariant(map[string]string{"service": "bank.example"}),
		},
		Secret{Session: session, Value: []byte("pw"), ContentType: "text/plain"},
		false,
	).Store(&itemPath, &prompt); err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	// Lock the collection.
	var locked []dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".Lock", 0, []dbus.ObjectPath{collPath}).Store(&locked, &prompt); err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if len(locked) != 1 {
		t.Fatalf("Lock returned %v, want 1 path", locked)
	}

	// Collection.Delete while locked must return IsLocked.
	var delPrompt dbus.ObjectPath
	err := collObj.Call(CollectionIface+".Delete", 0).Store(&delPrompt)
	assertDBusErrorName(t, err, errIsLocked)

	// Collection.Label Properties.Set while locked must return IsLocked.
	err = collObj.SetProperty(CollectionIface+".Label", dbus.MakeVariant("Hijacked"))
	assertDBusErrorName(t, err, errIsLocked)

	// Collection.SearchItems while locked must return empty without decrypting.
	env.backend.resetGetCalls()
	var results []dbus.ObjectPath
	if err := collObj.Call(CollectionIface+".SearchItems", 0, map[string]string{"service": "bank.example"}).Store(&results); err != nil {
		t.Fatalf("Collection.SearchItems(locked): %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("Collection.SearchItems(locked) = %v, want empty", results)
	}
	if gets := env.backend.recordedGets(); len(gets) != 0 {
		t.Fatalf("Collection.SearchItems(locked) decrypted entries: %v", gets)
	}
}

// TestCollectionLabelUsesEmitInvalidates verifies AUD-048: updating
// Collection.Label emits PropertiesChanged with Label invalidated rather than
// broadcasting the plaintext label value.
func TestCollectionLabelUsesEmitInvalidates(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	watcher := dialTestBus(t, env.addr)

	if err := watcher.AddMatchSignal(
		dbus.WithMatchInterface(PropertiesIface),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchObjectPath(CollectionDBusPath("default")),
	); err != nil {
		t.Fatalf("AddMatchSignal: %v", err)
	}
	sigCh := make(chan *dbus.Signal, 16)
	watcher.Signal(sigCh)

	collObj := env.client.Object(ServiceName, CollectionDBusPath("default"))
	if err := collObj.SetProperty(CollectionIface+".Label", dbus.MakeVariant("Sensitive Collection Name")); err != nil {
		t.Fatalf("SetProperty(Label): %v", err)
	}

	deadline := time.After(2 * time.Second)
	sawInvalidated := false
	for !sawInvalidated {
		select {
		case sig := <-sigCh:
			if len(sig.Body) != 3 {
				continue
			}
			iface, _ := sig.Body[0].(string)
			if iface != CollectionIface {
				continue
			}
			changed, _ := sig.Body[1].(map[string]dbus.Variant)
			invalidated, _ := sig.Body[2].([]string)
			if v, leaked := changed["Label"]; leaked {
				t.Fatalf("Collection.Label value was broadcast in PropertiesChanged: %v", v)
			}
			for _, name := range invalidated {
				if name == "Label" {
					sawInvalidated = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for Collection.Label PropertiesChanged invalidation")
		}
	}
}

// TestCollectionConcurrentCreateItemReplace verifies AUD-052: concurrent
// CreateItem(replace=true) calls with identical attributes never create
// duplicate items.
func TestCollectionConcurrentCreateItemReplace(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})

	const workers = 10
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		paths = make(map[dbus.ObjectPath]bool)
	)

	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()

			client := dialTestBus(t, env.addr)
			sess := openPlainSession(t, client)
			collObj := client.Object(ServiceName, CollectionDBusPath("default"))

			var itemPath, prompt dbus.ObjectPath
			err := collObj.Call(
				CollectionIface+".CreateItem",
				0,
				map[string]dbus.Variant{
					ItemIface + ".Label":      dbus.MakeVariant(fmt.Sprintf("Item-%d", i)),
					ItemIface + ".Attributes": dbus.MakeVariant(map[string]string{"app": "browser", "origin": "https://example.com"}),
				},
				Secret{Session: sess, Value: []byte(fmt.Sprintf("pw-%d", i)), ContentType: "text/plain"},
				true,
			).Store(&itemPath, &prompt)
			if err != nil {
				t.Errorf("CreateItem(replace=true) worker %d: %v", i, err)

				return
			}
			mu.Lock()
			paths[itemPath] = true
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	if len(paths) != 1 {
		t.Fatalf("CreateItem(replace=true) produced %d distinct item paths (%v), want 1", len(paths), paths)
	}
}
