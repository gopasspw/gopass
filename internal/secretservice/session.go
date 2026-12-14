//go:build linux

package secretservice

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/gopasspw/gopass/internal/secretservice/crypto"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	defaultMaxSessionsPerOwner = 16
	defaultMaxSessionsGlobal   = 256
	defaultSessionIdleTTL      = 30 * time.Minute
	defaultMaxConcurrentDH     = 8
	sessionSignalBufSize       = 256
)

// session is one client's transport-encryption session.
type session struct {
	path     dbus.ObjectPath
	crypto   crypto.Session
	conn     *dbus.Conn
	exportMu *sync.Mutex
	// owner is the unique bus name of the client that opened the session. It
	// is used to reject use of the session by other clients and to tear the
	// session down when the owner disconnects.
	owner    string
	now      func() time.Time
	lastUsed atomic.Int64
	closed   bool
	onGone   func()
	unexport func(path dbus.ObjectPath, iface string)

	mu sync.RWMutex
}

func (s *session) touch(t time.Time) {
	s.lastUsed.Store(t.UnixNano())
}

func (s *session) isIdleBefore(cutoff time.Time) bool {
	return s.lastUsed.Load() < cutoff.UnixNano()
}

// sessionManager tracks the active sessions.
type sessionManager struct {
	conn     *dbus.Conn
	exportMu *sync.Mutex

	maxPerOwner int
	maxGlobal   int
	idleTTL     time.Duration
	dhSem       chan struct{}
	now         func() time.Time
	hasOwner    func(owner string) (bool, error)
	exportFn    func(v any, path dbus.ObjectPath, iface string) error

	sigCh     chan *dbus.Signal
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	sessions map[string]*session
}

func newSessionManager(conn *dbus.Conn, exportMu *sync.Mutex) *sessionManager {
	if exportMu == nil {
		exportMu = &sync.Mutex{}
	}
	m := &sessionManager{
		conn:        conn,
		exportMu:    exportMu,
		maxPerOwner: defaultMaxSessionsPerOwner,
		maxGlobal:   defaultMaxSessionsGlobal,
		idleTTL:     defaultSessionIdleTTL,
		dhSem:       make(chan struct{}, defaultMaxConcurrentDH),
		now:         time.Now,
		done:        make(chan struct{}),
		sessions:    make(map[string]*session),
	}
	if conn != nil {
		m.hasOwner = func(owner string) (bool, error) {
			var exists bool
			err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, owner).Store(&exists)

			return exists, err
		}
		m.watchNameOwnerChanges()
	}
	m.startReaper()

	return m
}

func (m *sessionManager) dbusExport(v any, path dbus.ObjectPath, iface string) error {
	if m.exportFn != nil {
		return m.exportFn(v, path, iface)
	}
	if m.conn == nil {
		return nil
	}

	m.exportMu.Lock()
	defer m.exportMu.Unlock()

	return m.conn.Export(v, path, iface)
}

func (m *sessionManager) startReaper() {
	if m.idleTTL <= 0 {
		return
	}

	interval := min(m.idleTTL/2, time.Minute)
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-m.done:
				return
			case <-ticker.C:
				m.pruneExpired()
			}
		}
	}()
}

// watchNameOwnerChanges removes a client's sessions when its unique bus name
// disappears. Without this a crashed or malicious client could leave unbounded
// exported session objects and AES keys alive for the daemon's lifetime.
func (m *sessionManager) watchNameOwnerChanges() {
	if err := m.conn.AddMatchSignal(
		dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
	); err != nil {
		debug.Log("secret-service: cannot watch NameOwnerChanged: %s", err)

		return
	}

	ch := make(chan *dbus.Signal, sessionSignalBufSize)
	m.sigCh = ch
	m.conn.Signal(ch)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()

		for {
			select {
			case <-m.done:
				return
			case sig, ok := <-ch:
				if !ok || sig == nil {
					return
				}
				if sig.Sender != "org.freedesktop.DBus" {
					continue
				}
				if sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) != 3 {
					continue
				}

				name, _ := sig.Body[0].(string)
				newOwner, _ := sig.Body[2].(string)
				// Only a name that lost its owner (newOwner == "") matters.
				if name == "" || newOwner != "" {
					continue
				}

				m.removeOwner(name)
			}
		}
	}()
}

func (m *sessionManager) pruneExpired() {
	m.mu.Lock()
	if m.idleTTL <= 0 {
		m.mu.Unlock()

		return
	}

	cutoff := m.now().Add(-m.idleTTL)

	var expired []*session
	for id, s := range m.sessions {
		if s.isIdleBefore(cutoff) {
			expired = append(expired, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()

	for _, s := range expired {
		s.teardown(false)
	}
}

func (m *sessionManager) checkLimitsLocked(owner string) error {
	if m.maxGlobal > 0 && len(m.sessions) >= m.maxGlobal {
		return fmt.Errorf("global session limit reached (%d)", m.maxGlobal)
	}
	if m.maxPerOwner > 0 && owner != "" {
		count := 0
		for _, s := range m.sessions {
			if s.owner == owner {
				count++
			}
		}
		if count >= m.maxPerOwner {
			return fmt.Errorf("per-client session limit reached (%d)", m.maxPerOwner)
		}
	}

	return nil
}

// open negotiates a new session and exports it on the bus. owner is the unique
// bus name of the client that requested the session.
func (m *sessionManager) open(algorithm string, input []byte, owner string) (*session, []byte, error) {
	m.pruneExpired()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()

		return nil, nil, fmt.Errorf("session manager closed")
	}
	if err := m.checkLimitsLocked(owner); err != nil {
		m.mu.Unlock()

		return nil, nil, err
	}
	m.mu.Unlock()

	if algorithm == crypto.AlgorithmDHAES && m.dhSem != nil {
		select {
		case m.dhSem <- struct{}{}:
			defer func() { <-m.dhSem }()
		case <-m.done:
			return nil, nil, fmt.Errorf("session manager closed")
		}
	}

	cryptoSession, output, err := crypto.New(algorithm, input)
	if err != nil {
		return nil, nil, err
	}

	id, err := newID('s')
	if err != nil {
		_ = cryptoSession.Close()

		return nil, nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = cryptoSession.Close()

		return nil, nil, fmt.Errorf("session manager closed")
	}
	if err := m.checkLimitsLocked(owner); err != nil {
		m.mu.Unlock()
		_ = cryptoSession.Close()

		return nil, nil, err
	}
	nowFn := m.now
	s := &session{
		path:     SessionDBusPath(id),
		crypto:   cryptoSession,
		conn:     m.conn,
		exportMu: m.exportMu,
		owner:    owner,
		now:      nowFn,
		unexport: func(path dbus.ObjectPath, iface string) {
			_ = m.dbusExport(nil, path, iface)
		},
	}
	s.touch(nowFn())
	s.onGone = func() {
		m.mu.Lock()
		delete(m.sessions, id)
		m.mu.Unlock()
	}
	m.sessions[id] = s
	m.mu.Unlock()

	// Verify the requesting client is still connected after inserting s into
	// m.sessions. If it disconnected while DH negotiation ran, NameOwnerChanged
	// may already have fired before insertion; checking NameHasOwner here
	// ensures dead sessions are never leaked.
	if owner != "" && m.hasOwner != nil {
		exists, herr := m.hasOwner(owner)
		if herr != nil || !exists {
			s.teardown(true)

			return nil, nil, fmt.Errorf("session owner %q disconnected", owner)
		}
	}

	if m.conn != nil || m.exportFn != nil {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()

			return nil, nil, fmt.Errorf("session closed during open")
		}
		if err := m.dbusExport(s, s.path, SessionIface); err != nil {
			s.mu.Unlock()
			s.teardown(true)

			return nil, nil, fmt.Errorf("export session: %w", err)
		}
		if err := m.dbusExport(introspectable(sessionIntrospection), s.path, IntrospectableIface); err != nil {
			s.mu.Unlock()
			s.teardown(true)

			return nil, nil, fmt.Errorf("export session introspection: %w", err)
		}
		s.mu.Unlock()
	}

	return s, output, nil
}

// get returns a session by its object path. When owner is non-empty the
// session must belong to that client, so one client cannot use another's
// session. Every failure is wrapped with errSessionNotFound so callers can map
// it to the spec's NoSession error.
func (m *sessionManager) get(p dbus.ObjectPath, owner string) (*session, error) {
	id, err := parseSessionPath(p)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSessionNotFound, err)
	}

	m.mu.Lock()
	now := m.now()
	s, ok := m.sessions[id]
	if ok && m.idleTTL > 0 && s.isIdleBefore(now.Add(-m.idleTTL)) {
		delete(m.sessions, id)
		m.mu.Unlock()
		s.teardown(false)

		return nil, fmt.Errorf("%w: session %s expired", errSessionNotFound, p)
	}
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", errSessionNotFound, p)
	}
	if s.owner != owner {
		return nil, fmt.Errorf("%w: session %s belongs to another client", errSessionNotFound, p)
	}

	s.touch(now)

	return s, nil
}

// removeOwner tears down every session opened by the given unique bus name.
func (m *sessionManager) removeOwner(owner string) {
	m.mu.Lock()
	var gone []*session

	for id, s := range m.sessions {
		if s.owner == owner {
			gone = append(gone, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()

	for _, s := range gone {
		s.teardown(false)
	}
}

// closeAll closes every open session, stops background watchers, and waits for
// them to exit.
func (m *sessionManager) closeAll() {
	m.closeOnce.Do(func() {
		if m.conn != nil && m.sigCh != nil {
			m.conn.RemoveSignal(m.sigCh)
		}
		close(m.done)
	})

	m.mu.Lock()
	m.closed = true
	sessions := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.sessions = make(map[string]*session)
	m.mu.Unlock()

	for _, s := range sessions {
		s.teardown(false)
	}

	m.wg.Wait()
}

// Close implements org.freedesktop.Secret.Session.Close.
func (s *session) Close(sender dbus.Sender) *dbus.Error {
	if s.owner != string(sender) {
		return dbusError(errNoSession, fmt.Errorf("session belongs to another client"))
	}

	s.teardown(true)

	return nil
}

func (s *session) teardown(notify bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()

		return
	}
	s.closed = true
	if s.unexport != nil {
		s.unexport(s.path, SessionIface)
		s.unexport(s.path, IntrospectableIface)
	} else if s.conn != nil {
		if s.exportMu != nil {
			s.exportMu.Lock()
			_ = s.conn.Export(nil, s.path, SessionIface)
			_ = s.conn.Export(nil, s.path, IntrospectableIface)
			s.exportMu.Unlock()
		} else {
			_ = s.conn.Export(nil, s.path, SessionIface)
			_ = s.conn.Export(nil, s.path, IntrospectableIface)
		}
	}
	_ = s.crypto.Close()
	s.mu.Unlock()

	if notify && s.onGone != nil {
		s.onGone()
	}
}

// encrypt encrypts a payload using the session's algorithm.
func (s *session) encrypt(plaintext []byte) ([]byte, []byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return nil, nil, fmt.Errorf("session is closed")
	}
	if s.now != nil {
		s.touch(s.now())
	}

	return s.crypto.Encrypt(plaintext)
}

// decrypt decrypts a payload using the session's algorithm.
func (s *session) decrypt(params, ciphertext []byte) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return nil, fmt.Errorf("session is closed")
	}
	if s.now != nil {
		s.touch(s.now())
	}

	return s.crypto.Decrypt(params, ciphertext)
}
