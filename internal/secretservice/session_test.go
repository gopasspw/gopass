//go:build linux

package secretservice

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/gopasspw/gopass/internal/secretservice/crypto"
)

// TestSessionManagerPerOwnerAndGlobalCaps verifies AUD-050: per-owner and
// global session caps reject excess OpenSession requests.
func TestSessionManagerPerOwnerAndGlobalCaps(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	env.svc.sessions.mu.Lock()
	env.svc.sessions.maxPerOwner = 2
	env.svc.sessions.maxGlobal = 3
	env.svc.sessions.mu.Unlock()

	svcObj1 := env.client.Object(ServiceName, ServicePath)
	s1 := openPlainSession(t, env.client)
	_ = openPlainSession(t, env.client)

	// 3rd session from the same owner must fail (per-owner cap = 2).
	var out dbus.Variant
	var path dbus.ObjectPath
	err := svcObj1.Call(ServiceIface+".OpenSession", 0, AlgorithmPlain, dbus.MakeVariant("")).Store(&out, &path)
	assertDBusErrorName(t, err, errNotSupported)

	// Second client can open 1 session (reaching global cap = 3), then 2nd fails.
	client2 := dialTestBus(t, env.addr)
	_ = openPlainSession(t, client2)

	svcObj2 := client2.Object(ServiceName, ServicePath)
	err = svcObj2.Call(ServiceIface+".OpenSession", 0, AlgorithmPlain, dbus.MakeVariant("")).Store(&out, &path)
	assertDBusErrorName(t, err, errNotSupported)

	// Closing one session frees a slot so client2 can open another.
	if err := env.client.Object(ServiceName, s1).Call(SessionIface+".Close", 0).Err; err != nil {
		t.Fatalf("Session.Close: %v", err)
	}
	_ = openPlainSession(t, client2)
}

// TestSessionManagerIdleExpiration verifies AUD-050: idle sessions expire
// after idleTTL and are rejected with NoSession.
func TestSessionManagerIdleExpiration(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	)
	fakeNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()

		return now
	}

	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	env.svc.sessions.mu.Lock()
	env.svc.sessions.now = fakeNow
	env.svc.sessions.idleTTL = 10 * time.Minute
	env.svc.sessions.mu.Unlock()

	sessPath := openPlainSession(t, env.client)

	// Session is valid before idleTTL elapses.
	svcObj := env.client.Object(ServiceName, ServicePath)
	var secrets map[dbus.ObjectPath]Secret
	if err := svcObj.Call(ServiceIface+".GetSecrets", 0, []dbus.ObjectPath{}, sessPath).Store(&secrets); err != nil {
		t.Fatalf("GetSecrets before TTL: %v", err)
	}

	// Advance clock past idleTTL.
	clockMu.Lock()
	now = now.Add(11 * time.Minute)
	clockMu.Unlock()

	err := svcObj.Call(ServiceIface+".GetSecrets", 0, []dbus.ObjectPath{}, sessPath).Store(&secrets)
	assertDBusErrorName(t, err, errNoSession)
}

// TestSessionManagerDisconnectDuringOpenCleanup verifies AUD-050: if a client
// disconnects while OpenSession is negotiating, the session is torn down and
// never leaked in m.sessions or on D-Bus.
func TestSessionManagerDisconnectDuringOpenCleanup(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})

	env.svc.sessions.hasOwner = func(string) (bool, error) {
		return false, nil
	}

	if _, _, err := env.svc.sessions.open(AlgorithmPlain, nil, ":1.dead"); err == nil {
		t.Fatal("open succeeded for disconnected owner, want error")
	}

	env.svc.sessions.mu.Lock()
	remaining := len(env.svc.sessions.sessions)
	env.svc.sessions.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked %d sessions after owner disconnect during open", remaining)
	}
}

// TestSessionManagerExportFailureCleansUp verifies AUD-050: failing to export
// IntrospectableIface unexports SessionIface, removes the session from the
// map, and closes the underlying crypto.Session.
func TestSessionManagerExportFailureCleansUp(t *testing.T) {
	m := newSessionManager(nil, nil)
	defer m.closeAll()

	var (
		mu         sync.Mutex
		exported   = map[string]bool{}
		unexported = map[string]bool{}
	)
	m.exportFn = func(v any, _ dbus.ObjectPath, iface string) error {
		mu.Lock()
		defer mu.Unlock()
		if v == nil {
			unexported[iface] = true

			return nil
		}
		if iface == IntrospectableIface {
			return errors.New("injected introspect export failure")
		}
		exported[iface] = true

		return nil
	}

	if _, _, err := m.open(AlgorithmPlain, nil, ":1.test"); err == nil {
		t.Fatal("open succeeded despite IntrospectableIface export failure")
	}

	mu.Lock()
	defer mu.Unlock()
	if !exported[SessionIface] {
		t.Fatal("SessionIface was never exported in test setup")
	}
	if !unexported[SessionIface] {
		t.Fatal("SessionIface was not unexported after IntrospectableIface export failure")
	}

	m.mu.Lock()
	remaining := len(m.sessions)
	m.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked %d sessions after export failure", remaining)
	}
}

// TestServiceBatchPathCapAndDeduplication verifies AUD-050: GetSecrets, Unlock,
// and Lock reject >maxBatchPaths slices and deduplicate repeated paths.
func TestServiceBatchPathCapAndDeduplication(t *testing.T) {
	ctx := context.Background()
	backend := newFakeStore()
	env := startTestService(t, backend, Config{Prefix: "secret-service"})
	sess := openPlainSession(t, env.client)
	svcObj := env.client.Object(ServiceName, ServicePath)

	itemID, err := env.store.CreateItem(ctx, "default", &ItemData{
		Secret: []byte("dedup-secret"),
		Label:  "Dedup",
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}
	itemPath := ItemDBusPath("default", itemID)

	// Oversized batch slices (>maxBatchPaths) must be rejected.
	tooMany := make([]dbus.ObjectPath, maxBatchPaths+1)
	for i := range tooMany {
		tooMany[i] = itemPath
	}

	var secrets map[dbus.ObjectPath]Secret
	err = svcObj.Call(ServiceIface+".GetSecrets", 0, tooMany, sess).Store(&secrets)
	assertDBusErrorName(t, err, errNotSupported)

	var paths []dbus.ObjectPath
	var prompt dbus.ObjectPath
	err = svcObj.Call(ServiceIface+".Unlock", 0, tooMany).Store(&paths, &prompt)
	assertDBusErrorName(t, err, errNotSupported)

	err = svcObj.Call(ServiceIface+".Lock", 0, tooMany).Store(&paths, &prompt)
	assertDBusErrorName(t, err, errNotSupported)

	// Repeated valid paths in GetSecrets must be deduplicated so the store is
	// only decrypted once.
	repeated := make([]dbus.ObjectPath, 20)
	for i := range repeated {
		repeated[i] = itemPath
	}
	backend.resetGetCalls()
	secrets = nil
	if err := svcObj.Call(ServiceIface+".GetSecrets", 0, repeated, sess).Store(&secrets); err != nil {
		t.Fatalf("GetSecrets(repeated): %v", err)
	}
	if len(secrets) != 1 || string(secrets[itemPath].Value) != "dedup-secret" {
		t.Fatalf("GetSecrets(repeated) = %+v", secrets)
	}
	if n := backend.getCountFor("secret-service/default/" + itemID); n != 1 {
		t.Fatalf("backend.Get called %d times for repeated item path, want 1", n)
	}
}

// TestServiceServeExitsOnNameLost verifies AUD-050: Serve exits cleanly when
// another provider takes over org.freedesktop.secrets (NameLost).
func TestServiceServeExitsOnNameLost(t *testing.T) {
	addr := startPrivateBus(t)
	srvConn, err := dial(addr)
	if err != nil {
		t.Fatalf("dial server: %v", err)
	}

	gs := newGopassStoreWithBackend(newFakeStore(), "secret-service")
	ss := &keyringStore{
		vault:    newMemVault(),
		label:    "Session",
		created:  time.Now(),
		maxItems: defaultMaxVolatileItems,
		maxBytes: defaultMaxVolatileBytes,
		items:    make(map[string]*volatileItem),
	}
	svc := newServiceWithStore(srvConn, gs, ss, Config{Prefix: "secret-service"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- svc.Serve(ctx)
	}()

	// Wait until Serve has completed Start and entered its event loop.
	select {
	case <-svc.serveReady:
	case err := <-done:
		t.Fatalf("Serve exited before becoming ready: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for Serve to become ready")
	}

	// Trigger an authentic org.freedesktop.DBus.NameLost signal for ServiceName.
	if _, err := srvConn.ReleaseName(ServiceName); err != nil {
		t.Fatalf("ReleaseName: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned error after NameLost: %v", err)
		}
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("Serve did not exit after NameLost")
	}
}

// TestServiceServeExitsOnBusEOF verifies AUD-050: Serve exits cleanly when the
// underlying D-Bus connection disconnects (EOF).
func TestServiceServeExitsOnBusEOF(t *testing.T) {
	addr := startPrivateBus(t)
	srvConn, err := dial(addr)
	if err != nil {
		t.Fatalf("dial server: %v", err)
	}

	gs := newGopassStoreWithBackend(newFakeStore(), "secret-service")
	ss := &keyringStore{
		vault:    newMemVault(),
		label:    "Session",
		created:  time.Now(),
		maxItems: defaultMaxVolatileItems,
		maxBytes: defaultMaxVolatileBytes,
		items:    make(map[string]*volatileItem),
	}
	svc := newServiceWithStore(srvConn, gs, ss, Config{Prefix: "secret-service"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- svc.Serve(ctx)
	}()

	// Wait until Serve has completed Start and entered its event loop, then
	// force-close srvConn to simulate bus EOF.
	select {
	case <-svc.serveReady:
	case err := <-done:
		t.Fatalf("Serve exited before becoming ready: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for Serve to become ready")
	}

	_ = srvConn.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned error after bus EOF: %v", err)
		}
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("Serve did not exit after bus EOF")
	}
}

// TestDBusDHPaddingErrorOpaque verifies AUD-049 over D-Bus: submitting
// ciphertexts with different invalid PKCS#7 pad bytes to SetSecret produces
// identical opaque error strings without disclosing decrypted pad bytes.
func TestDBusDHPaddingErrorOpaque(t *testing.T) {
	env := startTestService(t, nil, Config{Prefix: "secret-service"})
	svcObj := env.client.Object(ServiceName, ServicePath)

	// RFC 2409 §6.2 MODP group 2 prime.
	prime, _ := new(big.Int).SetString(
		"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1"+
			"29024E088A67CC74020BBEA63B139B22514A08798E3404DD"+
			"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245"+
			"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED"+
			"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381"+
			"FFFFFFFFFFFFFFFF", 16,
	)
	priv, err := rand.Int(rand.Reader, new(big.Int).Sub(prime, big.NewInt(3)))
	if err != nil {
		t.Fatalf("rand.Int: %v", err)
	}
	priv.Add(priv, big.NewInt(2))
	pubBytes := new(big.Int).Exp(big.NewInt(2), priv, prime).Bytes()
	clientPub := make([]byte, 128)
	copy(clientPub[128-len(pubBytes):], pubBytes)

	var (
		serverPubVar dbus.Variant
		sessPath     dbus.ObjectPath
	)
	if err := svcObj.Call(ServiceIface+".OpenSession", 0, crypto.AlgorithmDHAES, dbus.MakeVariant(clientPub)).Store(&serverPubVar, &sessPath); err != nil {
		t.Fatalf("OpenSession(DH): %v", err)
	}
	serverPubBytes, ok := serverPubVar.Value().([]byte)
	if !ok || len(serverPubBytes) != 128 {
		t.Fatalf("unexpected DH server pubkey: %T len=%d", serverPubVar.Value(), len(serverPubBytes))
	}

	sharedBytes := new(big.Int).Exp(new(big.Int).SetBytes(serverPubBytes), priv, prime).Bytes()
	sharedPadded := make([]byte, 128)
	copy(sharedPadded[128-len(sharedBytes):], sharedBytes)
	key, err := hkdf.Key(sha256.New, sharedPadded, nil, "", 16)
	if err != nil {
		t.Fatalf("hkdf.Key: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	iv := bytes.Repeat([]byte{0x22}, aes.BlockSize)

	collObj := env.client.Object(ServiceName, CollectionDBusPath("default"))

	errs := make([]string, 0, 4)
	for _, rawBlock := range [][]byte{
		append(bytes.Repeat([]byte{'A'}, 15), 0x00),
		append(bytes.Repeat([]byte{'A'}, 15), 0x11),
		append(bytes.Repeat([]byte{'A'}, 15), 0xff),
		append(bytes.Repeat([]byte{'A'}, 12), 0x04, 0x05, 0x04, 0x04),
	} {
		ct := make([]byte, aes.BlockSize)
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, rawBlock)

		var ip, pp dbus.ObjectPath
		callErr := collObj.Call(
			CollectionIface+".CreateItem",
			0,
			map[string]dbus.Variant{ItemIface + ".Label": dbus.MakeVariant("Probe")},
			Secret{Session: sessPath, Parameters: iv, Value: ct, ContentType: "text/plain"},
			false,
		).Store(&ip, &pp)
		assertDBusErrorName(t, callErr, errNotSupported)
		errs = append(errs, callErr.Error())
		if !strings.Contains(callErr.Error(), "decryption failed") {
			t.Fatalf("expected opaque decryption failed error, got: %q", callErr.Error())
		}
	}

	for i := 1; i < len(errs); i++ {
		if errs[i] != errs[0] {
			t.Fatalf("padding errors differ: %q vs %q", errs[0], errs[i])
		}
	}
}
