//go:build linux

package secretservice

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"github.com/gopasspw/gopass/internal/secretservice/crypto"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	// maxBatchPaths bounds the number of object paths accepted in a single
	// GetSecrets, Lock, or Unlock call.
	maxBatchPaths = 1024

	notifyQueueSize     = 32
	notifyTimeout       = 3 * time.Second
	notifyMaxLabelRunes = 128
	notifyMaxProcRunes  = 64
)

type notifyReq struct {
	sender dbus.Sender
	label  string
}

// Config configures the Secret Service daemon.
type Config struct {
	// Prefix is the gopass path prefix under which secrets are stored.
	Prefix string
	// Replace evicts an existing org.freedesktop.secrets owner.
	Replace bool
	// NotifyOnAccess sends a desktop notification whenever a secret is read.
	NotifyOnAccess bool
	// StartLocked locks all persistent collections on daemon startup.
	StartLocked bool
	// BusAddress overrides the D-Bus address. Empty means the session bus.
	// It exists mainly for tests.
	BusAddress string
}

type refLock struct {
	mu   sync.Mutex
	refs int
}

// Service implements org.freedesktop.Secret.Service.
type Service struct {
	conn  *dbus.Conn
	store Store
	cfg   Config
	m     mapper

	// sessionStore backs the volatile session collection. Its payloads live
	// in the kernel keyring, never in the gopass store.
	sessionStore Store

	sessions *sessionManager

	// pathLocks serializes export/unexport transitions per D-Bus object path so
	// concurrent SearchItems/ensureItem/Delete calls cannot double-export or
	// resurrect a deleted object. Lock ordering: collection path -> item path -> mu.
	pathLocksMu sync.Mutex
	pathLocks   map[string]*refLock

	// exportMu serializes all conn.Export/prop.Export calls on conn because
	// godbus's defaultHandler.PathExists reads its objects map without locking.
	exportMu sync.Mutex

	mu sync.Mutex
	// collections maps D-Bus object paths to exported Collection objects. A
	// collection has one canonical object plus one object per alias, so it can
	// appear more than once.
	collections map[string]*Collection
	items       map[string]*Item
	stopped     bool

	wg sync.WaitGroup

	stopDone       chan struct{}
	stopCancel     context.CancelFunc
	stopOnce       sync.Once
	serveReady     chan struct{}
	serveReadyOnce sync.Once
	notifyCh       chan notifyReq

	serviceProps *prop.Properties
}

// validatePrefix checks that prefix is a valid, safe gopass store path prefix.
func validatePrefix(prefix string) error {
	if err := store.ValidateSecretName(prefix); err != nil {
		return fmt.Errorf("invalid prefix %q: %w", prefix, err)
	}

	return nil
}

// New connects to D-Bus and prepares the service. It does not acquire the bus
// name yet; call Start or Serve for that.
func New(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Prefix == "" {
		cfg.Prefix = "secret-service"
	}
	if err := validatePrefix(cfg.Prefix); err != nil {
		return nil, err
	}

	conn, err := dial(cfg.BusAddress)
	if err != nil {
		return nil, err
	}

	gs, err := NewGopassStore(ctx, cfg.Prefix)
	if err != nil {
		_ = conn.Close()

		return nil, err
	}

	return newServiceWithStore(conn, gs, newKeyringStore(), cfg), nil
}

// newServiceWithStore constructs a Service around injected stores and D-Bus
// connection. Used by New and unit tests.
func newServiceWithStore(conn *dbus.Conn, st Store, sessionStore Store, cfg Config) *Service {
	if cfg.Prefix == "" {
		cfg.Prefix = "secret-service"
	}

	stopCtx, stopCancel := context.WithCancel(context.Background())

	s := &Service{
		conn:         conn,
		store:        st,
		sessionStore: sessionStore,
		cfg:          cfg,
		m:            mapper{prefix: cfg.Prefix},
		pathLocks:    make(map[string]*refLock),
		collections:  make(map[string]*Collection),
		items:        make(map[string]*Item),
		stopDone:     make(chan struct{}),
		stopCancel:   stopCancel,
		serveReady:   make(chan struct{}),
	}
	if conn != nil {
		s.sessions = newSessionManager(conn, &s.exportMu)
		if cfg.NotifyOnAccess {
			s.notifyCh = make(chan notifyReq, notifyQueueSize)
			s.wg.Add(1)
			go s.notifyWorker(stopCtx)
		}
	}

	return s
}

func (s *Service) dbusExport(v any, path dbus.ObjectPath, iface string) error {
	if s.conn == nil {
		return nil
	}
	s.exportMu.Lock()
	defer s.exportMu.Unlock()

	return s.conn.Export(v, path, iface)
}

func (s *Service) dbusExportProps(path dbus.ObjectPath, m prop.Map) (*prop.Properties, error) {
	s.exportMu.Lock()
	defer s.exportMu.Unlock()

	return prop.Export(s.conn, path, m)
}

// lockPath serializes D-Bus export/unexport operations on a single object path.
func (s *Service) lockPath(p dbus.ObjectPath) func() {
	key := string(p)

	s.pathLocksMu.Lock()
	if s.pathLocks == nil {
		s.pathLocks = make(map[string]*refLock)
	}
	rl, ok := s.pathLocks[key]
	if !ok {
		rl = &refLock{}
		s.pathLocks[key] = rl
	}
	rl.refs++
	s.pathLocksMu.Unlock()

	rl.mu.Lock()

	return func() {
		rl.mu.Unlock()

		s.pathLocksMu.Lock()
		rl.refs--
		if rl.refs == 0 {
			delete(s.pathLocks, key)
		}
		s.pathLocksMu.Unlock()
	}
}

func (s *Service) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.stopped
}

// goAsync runs fn on a goroutine tracked by s.wg. Calls after Stop() are
// ignored so Stop() can drain all in-flight background refreshes before closing
// the stores and bus connection.
func (s *Service) goAsync(fn func(ctx context.Context)) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()

		return
	}
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		fn(context.Background())
	}()
}

// storeFor returns the backend that serves a collection. The well-known
// session collection is served by the volatile store; every other collection
// lives in the gopass store.
func (s *Service) storeFor(collection string) Store {
	if collection == SessionCollectionName {
		return s.sessionStore
	}

	return s.store
}

// collectionAt returns an already-exported collection object by object path.
func (s *Service) collectionAt(p dbus.ObjectPath) (*Collection, bool) {
	s.mu.Lock()
	c, ok := s.collections[string(p)]
	s.mu.Unlock()

	return c, ok
}

// collectionObjects returns every exported object for a collection name: the
// canonical object plus one object per alias.
func (s *Service) collectionObjects(name string) []*Collection {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]*Collection, 0, 1)
	for _, c := range s.collections {
		if c.name == name {
			out = append(out, c)
		}
	}

	return out
}

// collectionPaths returns every object path a collection is exported at.
func (s *Service) collectionPaths(name string) []dbus.ObjectPath {
	objs := s.collectionObjects(name)
	out := make([]dbus.ObjectPath, 0, len(objs))
	for _, c := range objs {
		out = append(out, c.path)
	}

	return out
}

// unexportCollection removes a collection object from the registry and
// unexports its D-Bus interfaces. It is used when an alias is retargeted so the
// object can be recreated bound to the new collection.
func (s *Service) unexportCollection(c *Collection) {
	unlock := s.lockPath(c.path)
	defer unlock()

	s.mu.Lock()
	delete(s.collections, string(c.path))
	s.mu.Unlock()

	if s.conn != nil {
		_ = s.dbusExport(nil, c.path, CollectionIface)
		_ = s.dbusExport(nil, c.path, PropertiesIface)
		_ = s.dbusExport(nil, c.path, IntrospectableIface)
	}
}

// emitCollectionSignal emits sig from every object path a collection is
// exported at, so clients that resolved the collection via an alias see the
// signal too.
func (s *Service) emitCollectionSignal(name, sig string, args ...any) {
	if s.conn == nil {
		return
	}

	for _, p := range s.collectionPaths(name) {
		if err := s.conn.Emit(p, sig, args...); err != nil {
			debug.Log("secret-service: emitting %s on %s: %s", sig, p, err)
		}
	}
}

// emitServiceSignal emits a signal from the service object.
func (s *Service) emitServiceSignal(sig string, args ...any) {
	if s.conn == nil {
		return
	}

	if err := s.conn.Emit(ServicePath, sig, args...); err != nil {
		debug.Log("secret-service: emitting %s: %s", sig, err)
	}
}

// serviceChanged announces that a collection changed.
func (s *Service) serviceChanged(collection string) {
	s.emitServiceSignal(ServiceIface+".CollectionChanged", CollectionDBusPath(collection))
}

// dial connects to a dedicated session bus connection or to an explicit address.
func dial(address string) (*dbus.Conn, error) {
	if address == "" {
		conn, err := dbus.ConnectSessionBus()
		if err != nil {
			return nil, fmt.Errorf("connect to session bus: %w", err)
		}

		return conn, nil
	}

	conn, err := dbus.Dial(address)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()

		return nil, fmt.Errorf("authenticate on %s: %w", address, err)
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()

		return nil, fmt.Errorf("hello on %s: %w", address, err)
	}

	return conn, nil
}

// Start exports the service object, the collections and their aliases, and
// only then acquires the bus name. Acquiring the name last guarantees that a
// client which sees org.freedesktop.secrets appear on the bus can immediately
// call into any collection or alias object: the moment the name is owned,
// every object path the service advertises is already exported. Acquiring
// the name earlier would expose a window in which calls to
// /org/freedesktop/secrets/aliases/<alias> or the session collection fail
// with UnknownInterface because those objects are not exported yet.
func (s *Service) Start(ctx context.Context) error {
	if err := s.dbusExport(s, ServicePath, ServiceIface); err != nil {
		return fmt.Errorf("export service: %w", err)
	}

	if err := s.dbusExport(introspectable(serviceIntrospection), ServicePath, IntrospectableIface); err != nil {
		return fmt.Errorf("export introspection: %w", err)
	}

	props, err := s.dbusExportProps(ServicePath, prop.Map{
		ServiceIface: {
			"Collections": {Value: []dbus.ObjectPath{}, Writable: false, Emit: prop.EmitTrue},
		},
	})
	if err != nil {
		return fmt.Errorf("export service properties: %w", err)
	}
	s.serviceProps = props

	// Export the volatile session collection first so a corrupted persistent
	// _aliases entry can never bind /org/freedesktop/secrets/collection/session
	// to the durable gopass store.
	if _, err := s.ensureCollectionFor(ctx, SessionCollectionName, s.sessionStore); err != nil {
		return fmt.Errorf("export session collection: %w", err)
	}

	if s.cfg.StartLocked {
		if names, err := s.store.Collections(ctx); err == nil {
			for _, name := range names {
				if err := s.store.LockCollection(ctx, name); err != nil {
					debug.Log("secret-service: locking collection %q on startup: %s", name, err)
				}
			}
		}
	}

	if err := s.ensureDefaultCollection(ctx); err != nil {
		return err
	}

	if err := s.syncAliases(ctx); err != nil {
		return err
	}

	if err := s.refreshCollectionsProperty(ctx); err != nil {
		return err
	}

	// Everything the service advertises is exported now, so clients that
	// notice the name appear on the bus cannot lose the startup race.
	flags := dbus.NameFlagDoNotQueue
	if s.cfg.Replace {
		flags |= dbus.NameFlagReplaceExisting
	}

	reply, err := s.conn.RequestName(ServiceName, flags)
	if err != nil {
		return fmt.Errorf("request name %s: %w", ServiceName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		if s.cfg.Replace {
			// D-Bus only hands over a name if its owner allowed replacement.
			return fmt.Errorf("name %s is already taken and its owner does not allow replacement (stop the other Secret Service provider first)", ServiceName)
		}

		return fmt.Errorf("name %s is already taken (use --replace to take it over)", ServiceName)
	}

	debug.Log("secret-service: acquired %s", ServiceName)

	return nil
}

// syncAliases exports a Collection object at /org/freedesktop/secrets/aliases/
// for every configured alias and unexports objects whose alias disappeared.
// libsecret resolves collection aliases to that path directly, so this mapping
// is required for compatibility.
func (s *Service) syncAliases(ctx context.Context) error {
	rawAliases, err := s.store.Aliases(ctx)
	if err != nil {
		rawAliases = map[string]string{"default": "default"}
	}

	aliases := make(map[string]string, len(rawAliases)+1)
	for alias, name := range rawAliases {
		if alias == SessionCollectionName || !isPathSafe(alias) {
			continue
		}
		if !isValidPersistentCollectionName(name) {
			debug.Log("secret-service: ignoring invalid alias %q -> %q", alias, name)

			continue
		}
		aliases[alias] = name
	}
	if _, ok := aliases["default"]; !ok {
		aliases["default"] = "default"
	}

	aliases[SessionCollectionName] = SessionCollectionName

	keys := make([]string, 0, len(aliases))
	for alias := range aliases {
		keys = append(keys, alias)
	}
	sort.Strings(keys)

	wanted := make(map[string]bool, len(aliases))
	for _, alias := range keys {
		name := aliases[alias]
		if name == "" {
			continue
		}

		p := AliasDBusPath(alias)
		wanted[string(p)] = true

		if existing, ok := s.collectionAt(p); ok {
			if existing.name == name && existing.store == s.storeFor(name) {
				continue
			}
			// The alias was retargeted: unexport the stale object so it can be
			// recreated bound to the new collection below.
			s.unexportCollection(existing)
		}

		store := s.storeFor(name)
		if _, err := store.GetCollection(ctx, name); err != nil {
			// The alias points at a collection that no longer exists.
			debug.Log("secret-service: alias %q points at missing collection %q", alias, name)

			continue
		}

		if _, err := s.ensureCollectionForPath(ctx, name, store, p); err != nil {
			debug.Log("secret-service: cannot export alias %q: %s", alias, err)
		}
	}

	// Unexport alias objects that are no longer wanted.
	s.mu.Lock()
	var stale []*Collection

	for p, c := range s.collections {
		if !strings.HasPrefix(p, aliasPathPrefix) {
			continue
		}
		if wanted[p] {
			continue
		}
		stale = append(stale, c)
	}
	s.mu.Unlock()

	for _, c := range stale {
		s.unexportCollection(c)
	}

	return nil
}

// Serve starts the service and blocks until ctx is cancelled, the bus
// connection closes, or another process takes over org.freedesktop.secrets.
func (s *Service) Serve(ctx context.Context) error {
	nameLostCh := make(chan struct{}, 1)
	var (
		sigCh    chan *dbus.Signal
		sigDone  chan struct{}
		sigWg    sync.WaitGroup
		connDone <-chan struct{}
	)
	if s.conn != nil {
		connDone = s.conn.Context().Done()
		sigCh = make(chan *dbus.Signal, 16)
		sigDone = make(chan struct{})
		s.conn.Signal(sigCh)
		sigWg.Add(1)
		go func() {
			defer sigWg.Done()

			for {
				select {
				case <-sigDone:
					return
				case sig, ok := <-sigCh:
					if !ok || sig == nil {
						return
					}
					if sig.Sender != "org.freedesktop.DBus" || sig.Name != "org.freedesktop.DBus.NameLost" || len(sig.Body) < 1 {
						continue
					}
					if name, ok := sig.Body[0].(string); ok && name == ServiceName {
						select {
						case nameLostCh <- struct{}{}:
						default:
						}

						return
					}
				}
			}
		}()
		defer func() {
			s.conn.RemoveSignal(sigCh)
			close(sigDone)
			sigWg.Wait()
		}()
	}

	if err := s.Start(ctx); err != nil {
		return err
	}

	s.serveReadyOnce.Do(func() {
		if s.serveReady != nil {
			close(s.serveReady)
		}
	})

	select {
	case <-ctx.Done():
	case <-connDone:
		debug.Log("secret-service: bus connection closed")
	case <-nameLostCh:
		debug.Log("secret-service: lost bus name %s", ServiceName)
	}

	return s.Stop()
}

// Stop releases the bus name, waits for async background refreshes, and closes
// the stores.
func (s *Service) Stop() error {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()

	s.stopOnce.Do(func() {
		if s.stopCancel != nil {
			s.stopCancel()
		}
		if s.stopDone != nil {
			close(s.stopDone)
		}
	})

	s.wg.Wait()

	if s.sessions != nil {
		s.sessions.closeAll()
	}

	closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelClose()
	if s.sessionStore != nil {
		if err := s.sessionStore.Close(closeCtx); err != nil {
			debug.Log("secret-service: closing session store: %s", err)
		}
	}
	if s.store != nil {
		if err := s.store.Close(closeCtx); err != nil {
			debug.Log("secret-service: closing store: %s", err)
		}
	}

	if s.conn == nil {
		return nil
	}

	if s.conn.Connected() {
		if _, err := s.conn.ReleaseName(ServiceName); err != nil {
			debug.Log("secret-service: releasing name: %s", err)
		}
	}

	if err := s.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}

	return nil
}

// OpenSession implements org.freedesktop.Secret.Service.OpenSession.
//
// The "plain" algorithm uses an empty string variant for both input and output,
// as required by the specification; the DH algorithm uses a byte array. The
// input variant is validated against the negotiated algorithm so a mismatched
// client is rejected instead of silently ignored. The session is bound to the
// caller's unique bus name so it is torn down when the caller disconnects.
func (s *Service) OpenSession(algorithm string, input dbus.Variant, sender dbus.Sender) (dbus.Variant, dbus.ObjectPath, *dbus.Error) {
	var inputBytes []byte

	switch algorithm {
	case crypto.AlgorithmPlain:
		// Accept the spec-mandated empty string as well as an empty byte
		// array for compatibility with clients that send the latter.
		switch v := input.Value().(type) {
		case string:
			if v != "" {
				return dbus.MakeVariant(""), NullPath, errUnsupported(fmt.Errorf("plain session input must be empty"))
			}
		case []byte:
			if len(v) != 0 {
				return dbus.MakeVariant(""), NullPath, errUnsupported(fmt.Errorf("plain session input must be empty"))
			}
		default:
			return dbus.MakeVariant(""), NullPath, errUnsupported(fmt.Errorf("plain session input must be a string"))
		}
	case crypto.AlgorithmDHAES:
		v, ok := input.Value().([]byte)
		if !ok {
			return dbus.MakeVariant([]byte{}), NullPath, errUnsupported(fmt.Errorf("DH session input must be a byte array"))
		}
		inputBytes = v
	default:
		return dbus.MakeVariant([]byte{}), NullPath, errUnsupported(fmt.Errorf("unsupported algorithm: %q", algorithm))
	}

	sess, output, err := s.sessions.open(algorithm, inputBytes, string(sender))
	if err != nil {
		return dbus.MakeVariant([]byte{}), NullPath, errUnsupported(err)
	}

	if algorithm == crypto.AlgorithmPlain {
		return dbus.MakeVariant(""), sess.path, nil
	}

	return dbus.MakeVariant(output), sess.path, nil
}

// CreateCollection implements org.freedesktop.Secret.Service.CreateCollection.
func (s *Service) CreateCollection(properties map[string]dbus.Variant, alias string) (dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	ctx := context.Background()

	if alias != "" {
		if alias == SessionCollectionName {
			return NullPath, NullPath, errExists(fmt.Errorf("collection name %q is reserved for the session collection", alias))
		}
		if !isPathSafe(alias) {
			return NullPath, NullPath, errUnsupported(fmt.Errorf("invalid alias name: %q", alias))
		}
	}

	label := variantString(properties, CollectionIface+".Label")

	name := alias
	if name == "" {
		name = label
	}
	if name == "" {
		name = "collection"
	}
	name = SanitizeName(name)

	if name == SessionCollectionName {
		return NullPath, NullPath, errExists(fmt.Errorf("collection name %q is reserved for the session collection", name))
	}

	// Names starting with "_" are reserved for internal storage (the alias map
	// and collection metadata) and are filtered out of Collections, so a
	// collection created under such a name would immediately disappear.
	if strings.HasPrefix(name, "_") {
		return NullPath, NullPath, errUnsupported(fmt.Errorf("collection name %q uses the reserved '_' prefix", name))
	}

	if err := s.store.CreateCollection(ctx, name, label); err != nil {
		return NullPath, NullPath, collectionError(err)
	}

	coll, err := s.ensureCollection(ctx, name)
	if err != nil {
		return NullPath, NullPath, errUnsupported(err)
	}

	if alias != "" {
		if err := s.store.SetAlias(ctx, alias, name); err != nil {
			debug.Log("secret-service: set alias %s: %s", alias, err)
		}
		if err := s.syncAliases(ctx); err != nil {
			debug.Log("secret-service: syncing aliases: %s", err)
		}
	}

	s.emitServiceSignal(ServiceIface+".CollectionCreated", coll.path)
	_ = s.refreshCollectionsProperty(ctx)

	return coll.path, NullPath, nil
}

// SearchItems implements org.freedesktop.Secret.Service.SearchItems.
func (s *Service) SearchItems(attributes map[string]string) ([]dbus.ObjectPath, []dbus.ObjectPath, *dbus.Error) {
	ctx := context.Background()

	results, err := s.store.SearchAllItems(ctx, attributes)
	if err != nil {
		return nil, nil, errNotFound(err)
	}

	// The session collection is searched as well, but is never "locked".
	sessionResults, err := s.sessionStore.SearchAllItems(ctx, attributes)
	if err == nil {
		for name, items := range sessionResults {
			results[name] = append(results[name], items...)
		}
	}

	var unlocked, locked []dbus.ObjectPath
	for collName, items := range results {
		store := s.storeFor(collName)
		collData, cerr := store.GetCollection(ctx, collName)
		if cerr != nil || collData == nil || collData.Locked {
			// Never decrypt or expose items belonging to a locked collection.
			continue
		}

		for _, it := range items {
			item, err := s.ensureItem(ctx, collName, it.ID)
			if err != nil {
				debug.Log("secret-service: cannot export item %s/%s: %s", collName, it.ID, err)

				continue
			}
			unlocked = append(unlocked, item.path)
		}
	}

	return unlocked, locked, nil
}

// deduplicatePaths caps and deduplicates a batch slice of D-Bus object paths
// while preserving first-seen order.
func deduplicatePaths(paths []dbus.ObjectPath) ([]dbus.ObjectPath, *dbus.Error) {
	if len(paths) > maxBatchPaths {
		return nil, errUnsupported(fmt.Errorf("too many object paths requested (%d > %d)", len(paths), maxBatchPaths))
	}

	seen := make(map[dbus.ObjectPath]struct{}, len(paths))
	out := make([]dbus.ObjectPath, 0, len(paths))
	for _, p := range paths {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}

	return out, nil
}

// Unlock implements org.freedesktop.Secret.Service.Unlock.
func (s *Service) Unlock(objects []dbus.ObjectPath) ([]dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	unique, derr := deduplicatePaths(objects)
	if derr != nil {
		return nil, NullPath, derr
	}

	ctx := context.Background()

	var unlocked []dbus.ObjectPath
	for _, p := range unique {
		name, err := s.resolveCollectionName(ctx, p)
		if err != nil {
			continue
		}
		if err := s.storeFor(name).UnlockCollection(ctx, name); err != nil {
			continue
		}
		s.refreshLockState(ctx, name)
		s.serviceChanged(name)
		unlocked = append(unlocked, p)
	}

	return unlocked, NullPath, nil
}

// Lock implements org.freedesktop.Secret.Service.Lock.
func (s *Service) Lock(objects []dbus.ObjectPath) ([]dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	unique, derr := deduplicatePaths(objects)
	if derr != nil {
		return nil, NullPath, derr
	}

	ctx := context.Background()

	var locked []dbus.ObjectPath
	for _, p := range unique {
		name, err := s.resolveCollectionName(ctx, p)
		if err != nil {
			continue
		}
		if err := s.storeFor(name).LockCollection(ctx, name); err != nil {
			continue
		}
		s.refreshLockState(ctx, name)
		s.serviceChanged(name)
		locked = append(locked, p)
	}

	return locked, NullPath, nil
}

// refreshLockState republishes the Locked property of a collection and of every
// exported item it contains. Locking clears cached plaintext properties on
// exported items; unlocking repopulates them from the store.
func (s *Service) refreshLockState(ctx context.Context, name string) {
	data, err := s.storeFor(name).GetCollection(ctx, name)
	if err != nil {
		return
	}

	for _, o := range s.collectionObjects(name) {
		if o.props == nil {
			continue
		}
		setPropIfChanged(o.props, CollectionIface, "Locked", data.Locked)
		if !data.Locked {
			setPropIfChanged(o.props, CollectionIface, "Label", data.Label)
			setPropIfChanged(o.props, CollectionIface, "Modified", unixOrZero(data.Modified))
		}
	}

	s.mu.Lock()
	items := make([]*Item, 0, len(s.items))
	for _, item := range s.items {
		if item.collection == name {
			items = append(items, item)
		}
	}
	s.mu.Unlock()

	for _, item := range items {
		if data.Locked {
			item.clearUnlockedProps()
		} else {
			item.refreshProps(ctx)
		}
	}

	if !data.Locked {
		if coll, ok := s.collection(name); ok {
			coll.refreshItems(ctx)
		}
	}
}

// GetSecrets implements org.freedesktop.Secret.Service.GetSecrets.
func (s *Service) GetSecrets(items []dbus.ObjectPath, sessionPath dbus.ObjectPath, sender dbus.Sender) (map[dbus.ObjectPath]Secret, *dbus.Error) {
	unique, derr := deduplicatePaths(items)
	if derr != nil {
		return nil, derr
	}

	sess, err := s.sessions.get(sessionPath, string(sender))
	if err != nil {
		return nil, dbusError(errNoSession, err)
	}

	ctx := context.Background()
	out := make(map[dbus.ObjectPath]Secret, len(unique))

	for _, p := range unique {
		collection, id, err := parseItemPath(p)
		if err != nil {
			continue
		}

		// Reject crafted paths (e.g. an encoded "../../private") that would
		// otherwise escape the configured prefix, and skip items in locked
		// collections.
		itemName, ok := s.serviceableItem(ctx, collection, id)
		if !ok {
			continue
		}

		item, err := s.storeFor(collection).GetItem(ctx, collection, itemName)
		if err != nil {
			continue
		}

		params, ciphertext, err := sess.encrypt(item.Secret)
		clear(item.Secret)
		if err != nil {
			continue
		}

		s.notifyAccess(sender, item.Label)

		out[p] = Secret{
			Session:     sessionPath,
			Parameters:  params,
			Value:       ciphertext,
			ContentType: item.ContentType,
		}
	}

	return out, nil
}

// serviceableItem reports whether the given collection/item pair may be
// exposed and returns its validated store item name. It is the authoritative
// check for item paths received from clients, which must not be trusted to
// stay within the configured prefix: the decoded item name must be a single,
// non-reserved path segment confined under <prefix>/<collection>/, and the
// collection must exist and be unlocked. Whether the item itself exists is
// left to the subsequent GetItem call.
func (s *Service) serviceableItem(ctx context.Context, collection, dbusID string) (string, bool) {
	name, ok := s.m.validateItemPath(collection, dbusID)
	if !ok {
		return "", false
	}

	coll, err := s.storeFor(collection).GetCollection(ctx, collection)
	if err != nil || coll.Locked {
		return "", false
	}

	return name, true
}

// ReadAlias implements org.freedesktop.Secret.Service.ReadAlias.
func (s *Service) ReadAlias(name string) (dbus.ObjectPath, *dbus.Error) {
	// The session collection is always available under the well-known alias
	// and never appears in the persistent alias map.
	if name == SessionCollectionName {
		return CollectionDBusPath(SessionCollectionName), nil
	}

	collName, err := s.store.GetAlias(context.Background(), name)
	if err != nil || !isValidPersistentCollectionName(collName) {
		if name == "default" {
			return CollectionDBusPath("default"), nil
		}

		return NullPath, nil
	}

	return CollectionDBusPath(collName), nil
}

// SetAlias implements org.freedesktop.Secret.Service.SetAlias.
func (s *Service) SetAlias(name string, collection dbus.ObjectPath) *dbus.Error {
	ctx := context.Background()

	if name == SessionCollectionName {
		return errUnsupported(fmt.Errorf("the session alias is read-only"))
	}
	if !isPathSafe(name) {
		return errUnsupported(fmt.Errorf("invalid alias name: %q", name))
	}

	if collection == NullPath {
		if err := s.store.SetAlias(ctx, name, ""); err != nil {
			return errUnsupported(err)
		}
		if err := s.syncAliases(ctx); err != nil {
			debug.Log("secret-service: syncing aliases: %s", err)
		}

		return nil
	}

	collName, err := parseCollectionPath(collection)
	if err != nil {
		return errNotFound(err)
	}

	if collName == SessionCollectionName {
		return errUnsupported(fmt.Errorf("cannot alias %q to the volatile session collection", name))
	}
	if !isValidPersistentCollectionName(collName) {
		return errUnsupported(fmt.Errorf("invalid alias target collection: %s", collName))
	}

	// The target collection must exist, otherwise ReadAlias would return a
	// non-existent object and syncAliases would silently skip exporting it.
	if _, err := s.store.GetCollection(ctx, collName); err != nil {
		return errNotFound(fmt.Errorf("alias target collection does not exist: %s", collName))
	}

	if err := s.store.SetAlias(ctx, name, collName); err != nil {
		return errUnsupported(err)
	}
	if err := s.syncAliases(ctx); err != nil {
		debug.Log("secret-service: syncing aliases: %s", err)
	}

	return nil
}

// resolveCollectionName maps a collection, item or alias object path to a
// collection name. It validates path containment and verifies that the
// referenced object actually exists (without decrypting secrets), so
// Lock/Unlock cannot probe outside the configured prefix or report nonexistent
// paths as successfully processed.
func (s *Service) resolveCollectionName(ctx context.Context, p dbus.ObjectPath) (string, error) {
	if name, err := parseCollectionPath(p); err == nil {
		if _, err := s.storeFor(name).GetCollection(ctx, name); err != nil {
			return "", fmt.Errorf("collection does not exist: %s", name)
		}

		return name, nil
	}
	if collection, id, err := parseItemPath(p); err == nil {
		itemName, ok := s.m.validateItemPath(collection, id)
		if !ok {
			return "", fmt.Errorf("invalid item path: %s", p)
		}

		ids, err := s.storeFor(collection).Items(ctx, collection)
		if err != nil || !slices.Contains(ids, itemName) {
			return "", fmt.Errorf("item does not exist: %s", p)
		}

		return collection, nil
	}

	// Alias paths: /org/freedesktop/secrets/aliases/NAME.
	if alias, ok := IsAliasPath(p); ok {
		if alias == SessionCollectionName {
			return SessionCollectionName, nil
		}

		name, err := s.store.GetAlias(ctx, alias)
		if err != nil {
			return "", err
		}
		if !isValidPersistentCollectionName(name) {
			return "", fmt.Errorf("invalid alias target: %s", name)
		}
		if _, err := s.store.GetCollection(ctx, name); err != nil {
			return "", fmt.Errorf("alias target does not exist: %s", name)
		}

		return name, nil
	}

	return "", fmt.Errorf("not a collection, item or alias path: %s", p)
}

// ensureDefaultCollection makes sure a collection exists and is aliased as
// "default".
func (s *Service) ensureDefaultCollection(ctx context.Context) error {
	rawName, err := s.store.GetAlias(ctx, "default")
	name := rawName
	repaired := false
	if err != nil || !isValidPersistentCollectionName(name) {
		name = "default"
		if err == nil && rawName != "default" {
			repaired = true
		}
	}

	created := false
	if cerr := s.store.CreateCollection(ctx, name, "Default"); cerr == nil {
		created = true
		if s.cfg.StartLocked {
			if lerr := s.store.LockCollection(ctx, name); lerr != nil {
				debug.Log("secret-service: locking default collection on startup: %s", lerr)
			}
		}
	} else if !errors.Is(cerr, errCollectionExists) {
		return fmt.Errorf("create default collection: %w", cerr)
	}

	if _, err := s.ensureCollection(ctx, name); err != nil {
		return err
	}

	if created || repaired || !s.cfg.StartLocked {
		if err := s.store.SetAlias(ctx, "default", name); err != nil {
			debug.Log("secret-service: set default alias: %s", err)
		}
	}

	return nil
}

// refreshCollectionsProperty updates the Service.Collections property.
func (s *Service) refreshCollectionsProperty(ctx context.Context) error {
	if s.serviceProps == nil {
		return nil
	}

	names, err := s.store.Collections(ctx)
	if err != nil {
		return err
	}

	paths := make([]dbus.ObjectPath, 0, len(names))
	for _, name := range names {
		// The volatile session collection is deliberately not part of the
		// Collections property, even if a durable directory of the same name
		// exists out of band.
		if !isValidPersistentCollectionName(name) {
			continue
		}
		if _, err := s.ensureCollection(ctx, name); err != nil {
			continue
		}
		paths = append(paths, CollectionDBusPath(name))
	}

	s.serviceProps.SetMust(ServiceIface, "Collections", paths)

	return nil
}

// removeAliasesFor deletes every alias that points at the given collection.
func (s *Service) removeAliasesFor(ctx context.Context, name string) error {
	aliases, err := s.store.Aliases(ctx)
	if err != nil {
		return err
	}

	for alias, target := range aliases {
		if target != name {
			continue
		}
		if err := s.store.SetAlias(ctx, alias, ""); err != nil {
			return err
		}
	}

	return s.syncAliases(ctx)
}

// notifyAccess enqueues a desktop notification about a secret read, if the
// daemon was started with --notify-on-access. Notifications are dispatched
// asynchronously on the service's own D-Bus connection so they never block
// secret delivery or touch the global dbus.SessionBus() singleton.
func (s *Service) notifyAccess(sender dbus.Sender, label string) {
	if !s.cfg.NotifyOnAccess || s.notifyCh == nil {
		return
	}

	select {
	case <-s.stopDone:
	case s.notifyCh <- notifyReq{sender: sender, label: label}:
	default:
		debug.Log("secret-service: access notification queue full, dropping notification")
	}
}

func (s *Service) notifyWorker(stopCtx context.Context) {
	defer s.wg.Done()

	for {
		select {
		case <-stopCtx.Done():
			return
		case req := <-s.notifyCh:
			s.sendAccessNotification(stopCtx, req)
		}
	}
}

func (s *Service) sendAccessNotification(parentCtx context.Context, req notifyReq) {
	if s.conn == nil {
		return
	}

	ctx, cancel := context.WithTimeout(parentCtx, notifyTimeout)
	defer cancel()

	var (
		pid      uint32
		procName string
	)
	if req.sender != "" {
		pid, procName = resolveCallerProcess(ctx, s.conn, string(req.sender))
	}

	body := formatAccessNotification(req.label, procName, pid)
	obj := s.conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications")
	call := obj.CallWithContext(
		ctx,
		"org.freedesktop.Notifications.Notify",
		0,
		"gopass",
		uint32(0),
		"",
		"gopass secret-service",
		body,
		[]string{},
		map[string]dbus.Variant{"transient": dbus.MakeVariant(true)},
		int32(3000),
	)
	if call.Err != nil {
		debug.Log("secret-service: notification failed: %s", call.Err)
	}
}

// resolveCallerProcess looks up the Unix PID and process name of a D-Bus
// sender using org.freedesktop.DBus.GetConnectionUnixProcessID and /proc.
func resolveCallerProcess(ctx context.Context, conn *dbus.Conn, sender string) (uint32, string) {
	var pid uint32
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, sender).Store(&pid); err != nil || pid == 0 {
		return 0, ""
	}

	commBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return pid, ""
	}

	return pid, strings.TrimSpace(string(commBytes))
}

// sanitizeNotificationText strips Unicode control characters, bounds length,
// and HTML-escapes text so untrusted labels or process names cannot inject
// Pango/HTML markup into org.freedesktop.Notifications daemons.
func sanitizeNotificationText(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(s))

	count := 0
	truncated := false
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if maxRunes > 0 && count >= maxRunes {
			truncated = true

			break
		}
		b.WriteRune(r)
		count++
	}
	if truncated {
		b.WriteString("...")
	}

	return html.EscapeString(b.String())
}

// formatAccessNotification formats a sanitized notification body attributing
// the accessed label and, when available, the requesting client process.
func formatAccessNotification(label, procName string, pid uint32) string {
	safeLabel := sanitizeNotificationText(label, notifyMaxLabelRunes)
	if safeLabel == "" {
		safeLabel = "a secret"
	}

	safeProc := sanitizeNotificationText(procName, notifyMaxProcRunes)
	switch {
	case safeProc != "" && pid > 0:
		return fmt.Sprintf("Read %s (by %s, PID %d)", safeLabel, safeProc, pid)
	case pid > 0:
		return fmt.Sprintf("Read %s (PID %d)", safeLabel, pid)
	default:
		return "Read " + safeLabel
	}
}

// variantString extracts a string from a properties map, tolerating absence.
func variantString(properties map[string]dbus.Variant, key string) string {
	v, ok := properties[key]
	if !ok {
		return ""
	}
	s, _ := v.Value().(string)

	return s
}

// variantAttributes extracts an attribute map from a properties map.
func variantAttributes(properties map[string]dbus.Variant, key string) map[string]string {
	out := make(map[string]string)

	v, ok := properties[key]
	if !ok {
		return out
	}

	switch attrs := v.Value().(type) {
	case map[string]string:
		for k, val := range attrs {
			out[k] = val
		}
	case map[string]dbus.Variant:
		for k, val := range attrs {
			if s, ok := val.Value().(string); ok {
				out[k] = s
			}
		}
	}

	return out
}

// setPropIfChanged updates a scalar D-Bus property only when its value
// differs from the currently published value.
func setPropIfChanged[T comparable](p *prop.Properties, iface, name string, val T) {
	if p == nil {
		return
	}
	if cur, ok := p.GetMust(iface, name).(T); ok && cur == val {
		return
	}
	p.SetMust(iface, name, val)
}

// introspectable serves a static introspection XML document.
type introspectable string

// Introspect implements org.freedesktop.DBus.Introspectable.
func (i introspectable) Introspect() (string, *dbus.Error) {
	return string(i), nil
}

const serviceIntrospection = `<node>
  <interface name="org.freedesktop.Secret.Service">
    <method name="OpenSession">
      <arg name="algorithm" type="s" direction="in"/>
      <arg name="input" type="v" direction="in"/>
      <arg name="output" type="v" direction="out"/>
      <arg name="result" type="o" direction="out"/>
    </method>
    <method name="CreateCollection">
      <arg name="properties" type="a{sv}" direction="in"/>
      <arg name="alias" type="s" direction="in"/>
      <arg name="collection" type="o" direction="out"/>
      <arg name="prompt" type="o" direction="out"/>
    </method>
    <method name="SearchItems">
      <arg name="attributes" type="a{ss}" direction="in"/>
      <arg name="unlocked" type="ao" direction="out"/>
      <arg name="locked" type="ao" direction="out"/>
    </method>
    <method name="Unlock">
      <arg name="objects" type="ao" direction="in"/>
      <arg name="unlocked" type="ao" direction="out"/>
      <arg name="prompt" type="o" direction="out"/>
    </method>
    <method name="Lock">
      <arg name="objects" type="ao" direction="in"/>
      <arg name="locked" type="ao" direction="out"/>
      <arg name="prompt" type="o" direction="out"/>
    </method>
    <method name="GetSecrets">
      <arg name="items" type="ao" direction="in"/>
      <arg name="session" type="o" direction="in"/>
      <arg name="secrets" type="a{o(oayays)}" direction="out"/>
    </method>
    <method name="ReadAlias">
      <arg name="name" type="s" direction="in"/>
      <arg name="collection" type="o" direction="out"/>
    </method>
    <method name="SetAlias">
      <arg name="name" type="s" direction="in"/>
      <arg name="collection" type="o" direction="in"/>
    </method>
    <signal name="CollectionCreated">
      <arg name="collection" type="o"/>
    </signal>
    <signal name="CollectionDeleted">
      <arg name="collection" type="o"/>
    </signal>
    <signal name="CollectionChanged">
      <arg name="collection" type="o"/>
    </signal>
    <property name="Collections" type="ao" access="read"/>
  </interface>
</node>`
