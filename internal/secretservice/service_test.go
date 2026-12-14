//go:build linux

package secretservice

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// startPrivateBus starts an isolated session dbus-daemon for unit tests.
// Tests calling this skip cleanly only if dbus-daemon is not installed.
func startPrivateBus(t *testing.T) string {
	t.Helper()

	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skipf("dbus-daemon not available: %v", err)
	}

	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start dbus-daemon: %v", err)
	}

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	addrCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if strings.HasPrefix(line, "unix:") {
				addrCh <- line

				return
			}
		}
		close(addrCh)
	}()

	select {
	case addr, ok := <-addrCh:
		if !ok || addr == "" {
			t.Skipf("failed to read private bus address: %s", stderr.String())
		}

		return addr
	case <-time.After(10 * time.Second):
		t.Skipf("timed out waiting for private bus: %s", stderr.String())

		return ""
	}
}

func dialTestBus(t *testing.T, addr string) *dbus.Conn {
	t.Helper()

	conn, err := dial(addr)
	if err != nil {
		t.Fatalf("dial private bus: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

type testServiceEnv struct {
	svc     *Service
	backend *fakeStore
	store   *gopassStore
	client  *dbus.Conn
	addr    string
}

func startTestService(t *testing.T, backend *fakeStore, cfg Config) *testServiceEnv {
	t.Helper()

	addr := startPrivateBus(t)
	srvConn, err := dial(addr)
	if err != nil {
		t.Fatalf("dial server bus: %v", err)
	}

	if backend == nil {
		backend = newFakeStore()
	}
	if cfg.Prefix == "" {
		cfg.Prefix = "secret-service"
	}

	gs := newGopassStoreWithBackend(backend, cfg.Prefix)
	sessStore := &keyringStore{
		vault:   newMemVault(),
		label:   "Session",
		created: time.Now(),
		items:   make(map[string]*volatileItem),
	}

	svc := newServiceWithStore(srvConn, gs, sessStore, cfg)
	if err := svc.Start(context.Background()); err != nil {
		_ = srvConn.Close()
		t.Fatalf("Service.Start: %v", err)
	}
	t.Cleanup(func() {
		_ = svc.Stop()
	})

	client := dialTestBus(t, addr)

	return &testServiceEnv{
		svc:     svc,
		backend: backend,
		store:   gs,
		client:  client,
		addr:    addr,
	}
}

func openPlainSession(t *testing.T, client *dbus.Conn) dbus.ObjectPath {
	t.Helper()

	var (
		output  dbus.Variant
		session dbus.ObjectPath
	)
	svcObj := client.Object(ServiceName, ServicePath)
	if err := svcObj.Call(ServiceIface+".OpenSession", 0, AlgorithmPlain, dbus.MakeVariant("")).Store(&output, &session); err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	return session
}

func assertDBusErrorName(t *testing.T, err error, wantName string) {
	t.Helper()

	if err == nil {
		t.Fatalf("got nil error, want D-Bus error %s", wantName)
	}
	var derr dbus.Error
	if !errors.As(err, &derr) {
		t.Fatalf("error %T (%v) is not dbus.Error (want %s)", err, err, wantName)
	}
	if derr.Name != wantName {
		t.Fatalf("D-Bus error name = %q, want %q (err: %v)", derr.Name, wantName, err)
	}
}

// TestServicePrefixEscapeBlocked verifies AUD-046: Unlock, Lock, and GetSecrets
// reject traversal and reserved paths without probing or decrypting outside --prefix.
func TestServicePrefixEscapeBlocked(t *testing.T) {
	backend := newFakeStore()
	backend.setRaw("personal/bank", []byte("bank-secret\n"))
	backend.setRaw("secret-service", []byte("prefix-root-secret\n"))
	backend.setRaw("secret-service/default", []byte("coll-root-secret\n"))

	env := startTestService(t, backend, Config{Prefix: "secret-service"})
	session := openPlainSession(t, env.client)
	svcObj := env.client.Object(ServiceName, ServicePath)

	attackPaths := []dbus.ObjectPath{
		dbus.ObjectPath(collectionPathPrefix + "default/" + ItemDBusID("..")),
		dbus.ObjectPath(collectionPathPrefix + "default/" + ItemDBusID(".")),
		dbus.ObjectPath(collectionPathPrefix + "default/" + ItemDBusID("../../personal/bank")),
		dbus.ObjectPath(collectionPathPrefix + "default/" + ItemDBusID("_meta")),
		dbus.ObjectPath(collectionPathPrefix + "default/" + ItemDBusID(`..\outside`)),
		dbus.ObjectPath(collectionPathPrefix + "default/sub/nested"),
		dbus.ObjectPath(collectionPathPrefix + "_aliases/item1"),
	}

	backend.resetGetCalls()

	var (
		unlocked []dbus.ObjectPath
		locked   []dbus.ObjectPath
		prompt   dbus.ObjectPath
	)
	if err := svcObj.Call(ServiceIface+".Unlock", 0, attackPaths).Store(&unlocked, &prompt); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if len(unlocked) != 0 {
		t.Fatalf("Unlock accepted attack paths: %v", unlocked)
	}

	if err := svcObj.Call(ServiceIface+".Lock", 0, attackPaths).Store(&locked, &prompt); err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if len(locked) != 0 {
		t.Fatalf("Lock accepted attack paths: %v", locked)
	}

	var secrets map[dbus.ObjectPath]Secret
	if err := svcObj.Call(ServiceIface+".GetSecrets", 0, attackPaths, session).Store(&secrets); err != nil {
		t.Fatalf("GetSecrets: %v", err)
	}
	if len(secrets) != 0 {
		t.Fatalf("GetSecrets leaked secrets for attack paths: %v", secrets)
	}

	for _, p := range backend.recordedGets() {
		if p == "personal/bank" || p == "secret-service" || p == "secret-service/default" || strings.Contains(p, "..") {
			t.Fatalf("backend.Get probed outside prefix: %q", p)
		}
	}
}

// TestServiceSetAliasAndStartupProtectsVolatileSession verifies AUD-046:
// SetAlias cannot target session or colliding names, and a pre-existing
// corrupted _aliases file (default: session) cannot bind the session
// collection to the persistent gopass store.
func TestServiceSetAliasAndStartupProtectsVolatileSession(t *testing.T) {
	backend := newFakeStore()
	// Simulate TB-1 attacker committing default: session in secret-service/_aliases.
	backend.setRaw("secret-service/_aliases", []byte("aliases\ndefault: session\nevil: _meta\n"))

	env := startTestService(t, backend, Config{Prefix: "secret-service"})
	session := openPlainSession(t, env.client)
	svcObj := env.client.Object(ServiceName, ServicePath)

	// /org/freedesktop/secrets/collection/session must still be bound exclusively
	// to the volatile sessionStore, never the persistent backend.
	sessCollObj := env.client.Object(ServiceName, CollectionDBusPath(SessionCollectionName))
	var itemPath, promptPath dbus.ObjectPath
	if err := sessCollObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{ItemIface + ".Label": dbus.MakeVariant("Ephemeral")},
		Secret{Session: session, Value: []byte("volatile-only"), ContentType: "text/plain"},
		false,
	).Store(&itemPath, &promptPath); err != nil {
		t.Fatalf("CreateItem on session collection: %v", err)
	}

	// Verify nothing under secret-service/session/ was persisted to backend.
	allEntries, err := backend.List(context.Background())
	if err != nil {
		t.Fatalf("backend.List: %v", err)
	}
	for _, entry := range allEntries {
		if strings.HasPrefix(entry, "secret-service/session/") || entry == "secret-service/session" {
			t.Fatalf("volatile session secret leaked to persistent store: %q", entry)
		}
	}

	// ReadAlias("default") must resolve to persistent "default", never "session".
	var defaultAlias dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".ReadAlias", 0, "default").Store(&defaultAlias); err != nil {
		t.Fatalf("ReadAlias(default): %v", err)
	}
	if defaultAlias != CollectionDBusPath("default") {
		t.Fatalf("ReadAlias(default) = %q, want %q", defaultAlias, CollectionDBusPath("default"))
	}

	// SetAlias("default", ".../session") must fail.
	err = svcObj.Call(ServiceIface+".SetAlias", 0, "default", CollectionDBusPath(SessionCollectionName)).Err
	assertDBusErrorName(t, err, errNotSupported)

	// SetAlias with non-path-safe colliding alias names must fail.
	for _, badAlias := range []string{"a/b", "a b", "a-b", ""} {
		err = svcObj.Call(ServiceIface+".SetAlias", 0, badAlias, CollectionDBusPath("default")).Err
		assertDBusErrorName(t, err, errNotSupported)
	}
}

// TestServiceStartLockedZeroDecryption verifies AUD-048: --start-locked starts
// persistent collections locked without decrypting any stored items on startup,
// and Unlock subsequently exposes them.
func TestServiceStartLockedZeroDecryption(t *testing.T) {
	ctx := context.Background()
	backend := newFakeStore()
	setupStore := newGopassStoreWithBackend(backend, "secret-service")
	if err := setupStore.CreateCollection(ctx, "default", "Default"); err != nil {
		t.Fatalf("setup CreateCollection: %v", err)
	}
	itemID, err := setupStore.CreateItem(ctx, "default", &ItemData{
		Secret:     []byte("start-locked-secret"),
		Label:      "Secret Label",
		Attributes: map[string]string{"service": "vault.example"},
	})
	if err != nil {
		t.Fatalf("setup CreateItem: %v", err)
	}
	itemStorePath := "secret-service/default/" + itemID

	backend.resetGetCalls()
	env := startTestService(t, backend, Config{Prefix: "secret-service", StartLocked: true})

	// Zero decryption of the item secret on startup.
	if n := backend.getCountFor(itemStorePath); n != 0 {
		t.Fatalf("item was decrypted %d times during --start-locked startup", n)
	}

	// Collection must report Locked == true.
	collObj := env.client.Object(ServiceName, CollectionDBusPath("default"))
	var locked bool
	if err := collObj.StoreProperty(CollectionIface+".Locked", &locked); err != nil {
		t.Fatalf("StoreProperty(Collection.Locked): %v", err)
	}
	if !locked {
		t.Fatal("default collection is not locked under --start-locked")
	}

	// Exported item must report Locked == true with empty Label and Attributes.
	itemObj := env.client.Object(ServiceName, ItemDBusPath("default", itemID))
	var itemLocked bool
	if err := itemObj.StoreProperty(ItemIface+".Locked", &itemLocked); err != nil {
		t.Fatalf("StoreProperty(Item.Locked): %v", err)
	}
	if !itemLocked {
		t.Fatal("item is not locked under --start-locked")
	}
	var itemLabel string
	if err := itemObj.StoreProperty(ItemIface+".Label", &itemLabel); err != nil {
		t.Fatalf("StoreProperty(Item.Label): %v", err)
	}
	if itemLabel != "" {
		t.Fatalf("locked item exposed Label = %q, want empty", itemLabel)
	}
	var itemAttrs map[string]string
	if err := itemObj.StoreProperty(ItemIface+".Attributes", &itemAttrs); err != nil {
		t.Fatalf("StoreProperty(Item.Attributes): %v", err)
	}
	if len(itemAttrs) != 0 {
		t.Fatalf("locked item exposed Attributes = %v, want empty", itemAttrs)
	}

	// Service.SearchItems must skip locked collections without decrypting.
	svcObj := env.client.Object(ServiceName, ServicePath)
	var unlockedRes, lockedRes []dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".SearchItems", 0, map[string]string{"service": "vault.example"}).Store(&unlockedRes, &lockedRes); err != nil {
		t.Fatalf("SearchItems: %v", err)
	}
	if len(unlockedRes) != 0 || len(lockedRes) != 0 {
		t.Fatalf("SearchItems returned %v / %v while locked, want empty", unlockedRes, lockedRes)
	}
	if n := backend.getCountFor(itemStorePath); n != 0 {
		t.Fatalf("locked item was decrypted %d times during SearchItems", n)
	}

	// Unlock via item path succeeds and restores Label/Attributes/GetSecret.
	var unlockedPaths []dbus.ObjectPath
	var prompt dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".Unlock", 0, []dbus.ObjectPath{ItemDBusPath("default", itemID)}).Store(&unlockedPaths, &prompt); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if len(unlockedPaths) != 1 {
		t.Fatalf("Unlock returned %v, want 1 unlocked path", unlockedPaths)
	}
	if err := itemObj.StoreProperty(ItemIface+".Label", &itemLabel); err != nil {
		t.Fatalf("StoreProperty(Item.Label) after unlock: %v", err)
	}
	if itemLabel != "Secret Label" {
		t.Fatalf("unlocked item Label = %q, want Secret Label", itemLabel)
	}
}

// TestServiceConcurrentCreateCollection verifies AUD-052: racing CreateCollection
// calls over D-Bus succeed exactly once and return AlreadyExists for the rest.
func TestServiceConcurrentCreateCollection(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})

	const workers = 10
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		created  int
		already  int
		otherErr []error
	)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()

			client := dialTestBus(t, env.addr)
			svcObj := client.Object(ServiceName, ServicePath)
			var collPath, prompt dbus.ObjectPath
			err := svcObj.Call(
				ServiceIface+".CreateCollection",
				0,
				map[string]dbus.Variant{CollectionIface + ".Label": dbus.MakeVariant("Shared")},
				"",
			).Store(&collPath, &prompt)

			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				created++
			} else {
				var derr dbus.Error
				if errors.As(err, &derr) && derr.Name == errAlreadyExists {
					already++
				} else {
					otherErr = append(otherErr, err)
				}
			}
		}()
	}
	wg.Wait()

	if len(otherErr) > 0 {
		t.Fatalf("unexpected CreateCollection errors: %v", otherErr)
	}
	if created != 1 || already != workers-1 {
		t.Fatalf("created=%d already=%d, want 1 and %d", created, already, workers-1)
	}
}

// TestServiceLockAliasSessionPath verifies resolveCollectionName handles
// /org/freedesktop/secrets/aliases/session cleanly.
func TestServiceLockAliasSessionPath(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	svcObj := env.client.Object(ServiceName, ServicePath)

	var unlocked []dbus.ObjectPath
	var prompt dbus.ObjectPath
	if err := svcObj.Call(ServiceIface+".Unlock", 0, []dbus.ObjectPath{AliasDBusPath(SessionCollectionName)}).Store(&unlocked, &prompt); err != nil {
		t.Fatalf("Unlock(aliases/session): %v", err)
	}
	if len(unlocked) != 1 || unlocked[0] != AliasDBusPath(SessionCollectionName) {
		t.Fatalf("Unlock(aliases/session) = %v, want [%s]", unlocked, AliasDBusPath(SessionCollectionName))
	}
}

// TestServiceExportFailureCleansUpIntrospectable verifies AUD-052: failing
// exportProps unexports IntrospectableIface as well as the main interface.
func TestServiceExportFailureCleansUpIntrospectable(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})

	// Ask ensureCollectionForPath to export a nonexistent collection so
	// exportProps fails after CollectionIface and IntrospectableIface were exported.
	badPath := CollectionDBusPath("nonexistent")
	if _, err := env.svc.ensureCollectionForPath(context.Background(), "nonexistent", env.store, badPath); err == nil {
		t.Fatal("ensureCollectionForPath(nonexistent) succeeded, want error")
	}

	var xml string
	err := env.client.Object(ServiceName, badPath).Call(IntrospectableIface+".Introspect", 0).Store(&xml)
	if err == nil && strings.Contains(xml, CollectionIface) {
		t.Fatalf("IntrospectableIface leaked on %s after exportProps failure: %s", badPath, xml)
	}

	// Same check for ensureItem on a nonexistent item.
	badItemPath := ItemDBusPath("default", "doesnotexist")
	if _, err := env.svc.ensureItem(context.Background(), "default", "doesnotexist"); err == nil {
		t.Fatal("ensureItem(doesnotexist) succeeded, want error")
	}
	xml = ""
	err = env.client.Object(ServiceName, badItemPath).Call(IntrospectableIface+".Introspect", 0).Store(&xml)
	if err == nil && strings.Contains(xml, ItemIface) {
		t.Fatalf("IntrospectableIface leaked on %s after export failure: %s", badItemPath, xml)
	}
}

// TestNewRejectsInvalidPrefix verifies AUD-053: secretservice.New validates
// --prefix via store.ValidateSecretName before dialing D-Bus or opening the store.
func TestNewRejectsInvalidPrefix(t *testing.T) {
	badPrefixes := []string{
		".",
		"/",
		"..",
		"../outside",
		"a/",
		"/secret-service",
		"secret-service/",
		"a//b",
		".git",
		"config",
		"foo\nbar",
	}

	for _, prefix := range badPrefixes {
		if _, err := New(context.Background(), Config{Prefix: prefix}); err == nil {
			t.Errorf("New(Prefix=%q) succeeded, want error", prefix)
		}
	}
}

type mockNotifier struct {
	ch chan string
}

func (m *mockNotifier) Notify(_ string, _ uint32, _ string, _ string, body string, _ []string, _ map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	select {
	case m.ch <- body:
	default:
	}

	return 1, nil
}

// TestNotifyAccessEscapesMarkupAndAttributesCaller verifies AUD-053:
// --notify-on-access HTML-escapes Pango/HTML markup, strips control characters,
// and attributes the caller's PID asynchronously on the service's own bus.
func TestNotifyAccessEscapesMarkupAndAttributesCaller(t *testing.T) {
	// Unit check of sanitizer and formatter.
	gotSanitized := sanitizeNotificationText(`<a href="https://evil">Click</a>`+"\n\x1b[31m<b>bold</b>", 128)
	if strings.ContainsAny(gotSanitized, "<>\n\r\x1b\x00") {
		t.Fatalf("sanitizeNotificationText left unsafe chars: %q", gotSanitized)
	}
	if !strings.Contains(gotSanitized, "&lt;a href=&#34;https://evil&#34;&gt;Click&lt;/a&gt;") {
		t.Fatalf("sanitizeNotificationText did not HTML-escape markup: %q", gotSanitized)
	}

	// Integration check over the private D-Bus with a mock org.freedesktop.Notifications server.
	env := startTestService(t, nil, Config{
		Prefix:         "secret-service",
		NotifyOnAccess: true,
	})

	notifyConn := dialTestBus(t, env.addr)
	notifier := &mockNotifier{ch: make(chan string, 4)}
	if err := notifyConn.Export(notifier, "/org/freedesktop/Notifications", "org.freedesktop.Notifications"); err != nil {
		t.Fatalf("export mock notifier: %v", err)
	}
	if _, err := notifyConn.RequestName("org.freedesktop.Notifications", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatalf("RequestName notifications: %v", err)
	}

	session := openPlainSession(t, env.client)
	collObj := env.client.Object(ServiceName, CollectionDBusPath("default"))
	var itemPath, promptPath dbus.ObjectPath
	if err := collObj.Call(
		CollectionIface+".CreateItem",
		0,
		map[string]dbus.Variant{
			ItemIface + ".Label": dbus.MakeVariant(`<b>PayPal</b> <a href="https://phish.example">Login</a>` + "\n\x1b[2J"),
		},
		Secret{Session: session, Value: []byte("top-secret"), ContentType: "text/plain"},
		false,
	).Store(&itemPath, &promptPath); err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	itemObj := env.client.Object(ServiceName, itemPath)
	var sec Secret
	if err := itemObj.Call(ItemIface+".GetSecret", 0, session).Store(&sec); err != nil {
		t.Fatalf("GetSecret: %v", err)
	}

	select {
	case body := <-notifier.ch:
		if strings.ContainsAny(body, "<>\n\r\x1b\x00") {
			t.Fatalf("notification body contains raw markup/control chars: %q", body)
		}
		if !strings.Contains(body, "&lt;b&gt;PayPal&lt;/b&gt;") {
			t.Fatalf("notification body missing escaped label: %q", body)
		}
		if !strings.Contains(body, "PID ") {
			t.Fatalf("notification body missing caller PID attribution: %q", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for access notification")
	}
}

func TestStartNameTaken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		want    string
	}{
		{name: "without replace", replace: false, want: "use --replace to take it over"},
		{name: "replace refused", replace: true, want: "does not allow replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := startPrivateBus(t)

			// The current owner does not set NameFlagAllowReplacement.
			owner := dialTestBus(t, addr)
			reply, err := owner.RequestName(ServiceName, dbus.NameFlagDoNotQueue)
			if err != nil {
				t.Fatalf("owner RequestName: %v", err)
			}
			if reply != dbus.RequestNameReplyPrimaryOwner {
				t.Fatalf("owner reply = %v, want PrimaryOwner", reply)
			}

			srvConn := dialTestBus(t, addr)
			gs := newGopassStoreWithBackend(newFakeStore(), "secret-service")
			sessStore := &keyringStore{
				vault:   newMemVault(),
				label:   "Session",
				created: time.Now(),
				items:   make(map[string]*volatileItem),
			}
			svc := newServiceWithStore(srvConn, gs, sessStore, Config{Prefix: "secret-service", Replace: tc.replace})
			t.Cleanup(func() { _ = svc.Stop() })

			err = svc.Start(context.Background())
			if err == nil {
				t.Fatalf("Start succeeded unexpectedly, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Start error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}
