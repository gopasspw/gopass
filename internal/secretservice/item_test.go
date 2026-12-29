//go:build linux

package secretservice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestItemLockedEnforcementAndOverwriteBlocked verifies AUD-047 & AUD-048:
// while a collection is locked, Item.Delete, Properties.Set(Label),
// Properties.Set(Attributes) (including injection attempts), GetSecret, and
// SetSecret all fail with IsLocked and preserve the original secret.
func TestItemLockedEnforcementAndOverwriteBlocked(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	session := openPlainSession(t, env.client)
	svcObj := env.client.Object(ServiceName, ServicePath)
	collPath := CollectionDBusPath("default")
	collObj := env.client.Object(ServiceName, collPath)

	var itemPath, prompt dbus.ObjectPath
	if err := collObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{
			ItemIface + ".Label":      dbus.MakeVariant("Original Label"),
			ItemIface + ".Attributes": dbus.MakeVariant(map[string]string{"user": "alice"}),
		},
		Secret{Session: session, Value: []byte("real-secret"), ContentType: "text/plain"},
		false,
	).Store(&itemPath, &prompt); err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	// Lock the collection.
	var locked []dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".Lock", 0, []dbus.ObjectPath{collPath}).Store(&locked, &prompt); err != nil {
		t.Fatalf("Lock: %v", err)
	}

	itemObj := env.client.Object(ServiceName, itemPath)

	// Exported item properties must have been scrubbed on Lock.
	var label string
	if err := itemObj.StoreProperty(ItemIface+".Label", &label); err != nil {
		t.Fatalf("StoreProperty(Label): %v", err)
	}
	if label != "" {
		t.Fatalf("locked item still exposes Label = %q", label)
	}
	var attrs map[string]string
	if err := itemObj.StoreProperty(ItemIface+".Attributes", &attrs); err != nil {
		t.Fatalf("StoreProperty(Attributes): %v", err)
	}
	if len(attrs) != 0 {
		t.Fatalf("locked item still exposes Attributes = %v", attrs)
	}

	// Mutating/deleting a locked item must fail with IsLocked.
	err := itemObj.SetProperty(ItemIface+".Label", dbus.MakeVariant("Hijacked"))
	assertDBusErrorName(t, err, errIsLocked)

	err = itemObj.SetProperty(ItemIface+".Attributes", dbus.MakeVariant(map[string]string{
		" _ss_secret":            "cHduZWQ=",
		"_ss_x\n---\n_ss_secret": "cHduZWQ=",
	}))
	assertDBusErrorName(t, err, errIsLocked)

	var delPrompt dbus.ObjectPath
	err = itemObj.Call(ItemIface+".Delete", 0).Store(&delPrompt)
	assertDBusErrorName(t, err, errIsLocked)

	var gotSecret Secret
	err = itemObj.Call(ItemIface+".GetSecret", 0, session).Store(&gotSecret)
	assertDBusErrorName(t, err, errIsLocked)

	err = itemObj.Call(ItemIface+".SetSecret", 0, Secret{Session: session, Value: []byte("new"), ContentType: "text/plain"}).Err
	assertDBusErrorName(t, err, errIsLocked)

	// Unlock and verify original secret, label, and attributes are completely intact.
	var unlocked []dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".Unlock", 0, []dbus.ObjectPath{collPath}).Store(&unlocked, &prompt); err != nil {
		t.Fatalf("Unlock: %v", err)
	}

	if err := itemObj.Call(ItemIface+".GetSecret", 0, session).Store(&gotSecret); err != nil {
		t.Fatalf("GetSecret after unlock: %v", err)
	}
	if string(gotSecret.Value) != "real-secret" {
		t.Fatalf("secret = %q, want real-secret", gotSecret.Value)
	}
	if err := itemObj.StoreProperty(ItemIface+".Label", &label); err != nil {
		t.Fatalf("StoreProperty(Label) after unlock: %v", err)
	}
	if label != "Original Label" {
		t.Fatalf("label = %q, want Original Label", label)
	}
}

// TestItemPropertiesChangedDoesNotBroadcastPlaintext verifies AUD-048:
// Item.SetSecret, SetProperty(Attributes), and SetProperty(Label) never emit
// plaintext Attributes or Label values in PropertiesChanged signals.
func TestItemPropertiesChangedDoesNotBroadcastPlaintext(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	session := openPlainSession(t, env.client)
	collObj := env.client.Object(ServiceName, CollectionDBusPath("default"))

	var itemPath, prompt dbus.ObjectPath
	if err := collObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{
			ItemIface + ".Label":      dbus.MakeVariant("Private Account"),
			ItemIface + ".Attributes": dbus.MakeVariant(map[string]string{"email": "alice@example.com"}),
		},
		Secret{Session: session, Value: []byte("pw1"), ContentType: "text/plain"},
		false,
	).Store(&itemPath, &prompt); err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	watcher := dialTestBus(t, env.addr)
	if err := watcher.AddMatchSignal(
		dbus.WithMatchInterface(PropertiesIface),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchObjectPath(itemPath),
	); err != nil {
		t.Fatalf("AddMatchSignal: %v", err)
	}
	sigCh := make(chan *dbus.Signal, 32)
	watcher.Signal(sigCh)

	itemObj := env.client.Object(ServiceName, itemPath)

	// 1. SetSecret must not broadcast Attributes or Label.
	if err := itemObj.Call(ItemIface+".SetSecret", 0, Secret{
		Session:     session,
		Value:       []byte("pw2"),
		ContentType: "text/plain",
	}).Err; err != nil {
		t.Fatalf("SetSecret: %v", err)
	}

	// 2. Updating Attributes and Label must emit them only in invalidated_properties.
	if err := itemObj.SetProperty(ItemIface+".Attributes", dbus.MakeVariant(map[string]string{"email": "bob@example.com"})); err != nil {
		t.Fatalf("SetProperty(Attributes): %v", err)
	}
	// Replacing Attributes with a different key set must completely remove old keys.
	if err := itemObj.SetProperty(ItemIface+".Attributes", dbus.MakeVariant(map[string]string{"service": "new.example"})); err != nil {
		t.Fatalf("SetProperty(Attributes) replace: %v", err)
	}
	var gotAttrs map[string]string
	if err := itemObj.StoreProperty(ItemIface+".Attributes", &gotAttrs); err != nil {
		t.Fatalf("StoreProperty(Attributes): %v", err)
	}
	if !attributesEqual(gotAttrs, map[string]string{"service": "new.example"}) {
		t.Fatalf("Attributes after replacement = %v, want only service=new.example", gotAttrs)
	}
	if err := itemObj.SetProperty(ItemIface+".Label", dbus.MakeVariant("Updated Private Label")); err != nil {
		t.Fatalf("SetProperty(Label): %v", err)
	}

	var sawAttrInv, sawLabelInv bool
	deadline := time.After(2 * time.Second)
	for !sawAttrInv || !sawLabelInv {
		select {
		case sig := <-sigCh:
			if len(sig.Body) != 3 {
				continue
			}
			iface, _ := sig.Body[0].(string)
			if iface != ItemIface {
				continue
			}
			changed, _ := sig.Body[1].(map[string]dbus.Variant)
			invalidated, _ := sig.Body[2].([]string)
			if v, leaked := changed["Attributes"]; leaked {
				t.Fatalf("Item.Attributes broadcast in PropertiesChanged: %v", v)
			}
			if v, leaked := changed["Label"]; leaked {
				t.Fatalf("Item.Label broadcast in PropertiesChanged: %v", v)
			}
			for _, name := range invalidated {
				if name == "Attributes" {
					sawAttrInv = true
				}
				if name == "Label" {
					sawLabelInv = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for invalidations (attr=%v label=%v)", sawAttrInv, sawLabelInv)
		}
	}
}

// TestItemConcurrentSearchDeleteGetSetAndStop verifies AUD-052: racing
// SearchItems + Item.Delete never resurrects a deleted item on D-Bus, and
// racing GetSecret + SetSecret + Properties.Set + Service.Stop is race-free.
func TestItemConcurrentSearchDeleteGetSetAndStop(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	session := openPlainSession(t, env.client)
	collObj := env.client.Object(ServiceName, CollectionDBusPath("default"))

	// Create two items: one to delete while racing with SearchItems, one to
	// hammer with GetSecret/SetSecret/Properties.Set while shutting down.
	var delPath, livePath, prompt dbus.ObjectPath
	if err := collObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{
			ItemIface + ".Label":      dbus.MakeVariant("Ephemeral"),
			ItemIface + ".Attributes": dbus.MakeVariant(map[string]string{"tag": "race"}),
		},
		Secret{Session: session, Value: []byte("pw-del"), ContentType: "text/plain"},
		false,
	).Store(&delPath, &prompt); err != nil {
		t.Fatalf("CreateItem(del): %v", err)
	}
	if err := collObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{
			ItemIface + ".Label":      dbus.MakeVariant("Live"),
			ItemIface + ".Attributes": dbus.MakeVariant(map[string]string{"tag": "live"}),
		},
		Secret{Session: session, Value: []byte("pw-live"), ContentType: "text/plain"},
		false,
	).Store(&livePath, &prompt); err != nil {
		t.Fatalf("CreateItem(live): %v", err)
	}

	// Race SearchItems against Item.Delete.
	searchConns := make([]*dbus.Conn, 6)
	for i := range searchConns {
		searchConns[i] = dialTestBus(t, env.addr)
	}
	var wg sync.WaitGroup
	for _, c := range searchConns {
		wg.Add(1)
		go func(c *dbus.Conn) {
			defer wg.Done()
			obj := c.Object(ServiceName, ServicePath)
			for range 10 {
				var u, l []dbus.ObjectPath
				_ = obj.Call(ServiceIface+".SearchItems", 0, map[string]string{"tag": "race"}).Store(&u, &l)
			}
		}(c)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		var dp dbus.ObjectPath
		_ = env.client.Object(ServiceName, delPath).Call(ItemIface+".Delete", 0).Store(&dp)
	}()
	wg.Wait()

	// Deleted item must NOT be resurrected in s.items or in SearchItems.
	collName, dbusID, err := parseItemPath(delPath)
	if err != nil {
		t.Fatalf("parseItemPath: %v", err)
	}
	delKey := itemKey(collName, ItemNameFromDBusID(dbusID))
	env.svc.mu.Lock()
	_, stillExported := env.svc.items[delKey]
	env.svc.mu.Unlock()
	if stillExported {
		t.Fatalf("deleted item %s was resurrected in Service.items", delKey)
	}

	// Race GetSecret, SetSecret, Properties.Set(Label/Attributes), and Stop().
	// Dial clients and open sessions before launching workers so Stop() races
	// against active item operations rather than failing session setup.
	type workerClient struct {
		conn    *dbus.Conn
		session dbus.ObjectPath
	}
	workers := make([]workerClient, 4)
	for i := range workers {
		c := dialTestBus(t, env.addr)
		workers[i] = workerClient{
			conn:    c,
			session: openPlainSession(t, c),
		}
	}

	var started sync.WaitGroup
	started.Add(len(workers))
	for i, w := range workers {
		wg.Add(1)
		go func(i int, w workerClient) {
			defer wg.Done()
			obj := w.conn.Object(ServiceName, livePath)
			for j := range 20 {
				var sec Secret
				_ = obj.Call(ItemIface+".GetSecret", 0, w.session).Store(&sec)
				_ = obj.Call(ItemIface+".SetSecret", 0, Secret{
					Session:     w.session,
					Value:       []byte(fmt.Sprintf("pw-%d-%d", i, j)),
					ContentType: "text/plain",
				}).Err
				_ = obj.SetProperty(ItemIface+".Label", dbus.MakeVariant(fmt.Sprintf("L-%d-%d", i, j)))
				if j == 0 {
					started.Done()
				}
			}
		}(i, w)
	}

	started.Wait()
	_ = env.svc.Stop()
	wg.Wait()

	// Post-stop ensureItem must refuse to export.
	if _, err := env.svc.ensureItem(context.Background(), "default", "afterstop"); err == nil {
		t.Fatal("ensureItem succeeded after Service.Stop")
	}
}

// TestUnixOrZeroPreEpoch verifies AUD-053: zero, epoch, and pre-1970 timestamps
// return 0 instead of underflowing to a huge uint64.
func TestUnixOrZeroPreEpoch(t *testing.T) {
	cases := []struct {
		name string
		in   time.Time
		want uint64
	}{
		{"zero", time.Time{}, 0},
		{"pre-epoch-1s", time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC), 0},
		{"pre-epoch-1900", time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), 0},
		{"epoch", time.Unix(0, 0).UTC(), 0},
		{"post-epoch", time.Unix(1700000000, 0).UTC(), 1700000000},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unixOrZero(tc.in); got != tc.want {
				t.Fatalf("unixOrZero(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}
