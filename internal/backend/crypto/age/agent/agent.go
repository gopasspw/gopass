// Package agent implements the gopass age-agent.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/identityorder"
	"github.com/gopasspw/gopass/internal/buildinfo"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	socketName = "gopass-age-agent.sock"

	// maxLineSize is the maximum line length accepted on a connection. The
	// decrypt command carries the base64-encoded ciphertext on a single
	// line, so bufio's default 64 KiB scanner limit must be raised to cover
	// large secrets (see issue #3508). It matches the privateKeySizeLimit
	// used when parsing identities.
	maxLineSize = 1 << 24 // 16 MiB

	// maxConcurrentConnections caps simultaneous client connections handled by
	// the agent so a flood of connections cannot exhaust memory or goroutines.
	maxConcurrentConnections = 32

	// maxAgentTimeoutSeconds bounds auto-lock timeouts to 30 days, preventing
	// int64 time.Duration multiplication overflow from silently disabling auto-lock.
	maxAgentTimeoutSeconds = 30 * 86400

	serverReadTimeout  = 30 * time.Second
	serverWriteTimeout = 30 * time.Second
)

var ErrAgentLocked = fmt.Errorf("agent is locked")

// agentHandler serves one command on one connection. It returns false when
// the connection must be closed after the command (only quit does).
type agentHandler func(ctx context.Context, conn net.Conn, args []string) bool

// Agent is a gopass age agent.
type Agent struct {
	socketPath string

	mux         sync.Mutex
	listener    net.Listener
	stopOnce    sync.Once
	stopErr     error
	conns       map[net.Conn]struct{}
	identities  []age.Identity
	source      string
	unlockToken string
	locked      bool
	stopped     bool
	timer       *time.Timer
	timeout     time.Duration
	lockAt      time.Time
	generation  uint64
	sessionGen  uint64
}

// New creates a new agent.
func New() (*Agent, error) {
	socketDir := appdir.UserRuntime()
	if err := ensureSocketDir(socketDir); err != nil {
		return nil, err
	}

	socketPath := filepath.Join(socketDir, socketName)

	return &Agent{
		socketPath: socketPath,
		locked:     false,
		timeout:    0,
	}, nil
}

// Serve creates and runs the age agent in the foreground until shutdown.
func Serve(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	out.Printf(out.ToStderr(ctx), "Starting age agent ...")

	ag, err := New()
	if err != nil {
		return fmt.Errorf("failed to create age agent: %w", err)
	}

	return ag.Run(ctx)
}

// Run starts the agent.
func (a *Agent) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mux.Lock()
	stopped := a.stopped
	a.mux.Unlock()
	if stopped {
		return nil
	}

	l, sockInfo, err := listenSocket(a.socketPath)
	if err != nil {
		return err
	}
	// Only the Run that published this socket owns its path.
	defer removeSocketIfSame(a.socketPath, sockInfo)

	a.mux.Lock()
	if a.stopped {
		a.mux.Unlock()
		_ = l.Close()

		return nil
	}
	a.conns = make(map[net.Conn]struct{})
	a.listener = l
	a.mux.Unlock()

	debug.Log("agent listening on %s", a.socketPath)

	// handle signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	stopSig := make(chan struct{})
	defer func() {
		signal.Stop(sigChan)
		close(stopSig)
	}()
	go func() {
		select {
		case sig := <-sigChan:
			debug.Log("received signal %s, shutting down", sig)
			a.Shutdown(ctx)
		case <-ctx.Done():
			a.stop(ctx.Err())
		case <-stopSig:
		}
	}()

	// accept connections
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				// Wait for the first stop call to finish before releasing the socket.
				a.Shutdown(ctx)

				return a.stopErr
			}
			debug.Log("failed to accept connection: %s", err)

			continue
		}
		a.acceptConnection(ctx, conn)
	}
}

func (a *Agent) acceptConnection(ctx context.Context, conn net.Conn) {
	// Register under the same lock as stop so a late Accept cannot escape
	// shutdown, even if the listener was closed just after Accept returned.
	a.mux.Lock()
	atLimit := len(a.conns) >= maxConcurrentConnections
	if a.stopped || atLimit {
		a.mux.Unlock()
		if atLimit {
			debug.Log("agent connection limit reached, rejecting connection")
		}
		_ = conn.Close()

		return
	}
	a.conns[conn] = struct{}{}
	a.mux.Unlock()

	go func() {
		defer func() {
			a.mux.Lock()
			delete(a.conns, conn)
			a.mux.Unlock()
		}()
		a.handleConnection(ctx, conn)
	}()
}

// Shutdown stops the agent. Run releases the socket path before returning.
func (a *Agent) Shutdown(_ context.Context) {
	a.stop(nil)
}

func (a *Agent) stop(cause error) {
	a.stopOnce.Do(func() {
		a.stopErr = cause
		a.mux.Lock()
		a.stopped = true
		a.clearLocked()
		l := a.listener
		a.listener = nil
		conns := a.conns
		a.conns = nil
		a.mux.Unlock()
		if l != nil {
			_ = l.Close()
		}
		// Closing the transports wakes blocked readers and writers. Do not wait
		// for hardware operations that cannot be interrupted by closing a socket.
		for conn := range conns {
			_ = conn.Close()
		}
		debug.Log("agent shut down")
	})
}

func removeSocketIfSame(socketPath string, expected os.FileInfo) {
	if socketPath == "" || expected == nil || expected.Mode().Type() != os.ModeSocket {
		return
	}
	cur, err := os.Lstat(socketPath)
	if err != nil || cur.Mode().Type() != os.ModeSocket || !os.SameFile(cur, expected) {
		return
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		debug.Log("failed to remove socket file: %s", err)
	}
}

func writeLine(w io.Writer, msg string) {
	if conn, ok := w.(net.Conn); ok {
		_ = conn.SetWriteDeadline(time.Now().Add(serverWriteTimeout))
	}
	fmt.Fprintln(w, msg)
}

func parseAgentTimeout(raw string) (time.Duration, error) {
	timeout, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("failed to parse timeout: %w", err)
	}
	if timeout < 0 || timeout > maxAgentTimeoutSeconds {
		return 0, fmt.Errorf("timeout out of range: must be between 0 and %d seconds", maxAgentTimeoutSeconds)
	}

	return time.Duration(timeout) * time.Second, nil
}

// commandHandlers returns the agent's dispatch table: every wire command
// mapped to its bound method, hello included. Both dispatch and the
// advertised capability list derive from this table, so the two cannot
// drift apart. It is deliberately built per call rather than declared as
// a package-level variable: a package-level table containing hello, with
// capabilities() deriving from it, forms a Go initialization cycle.
func (a *Agent) commandHandlers() map[string]agentHandler {
	return map[string]agentHandler{
		"decrypt":         a.handleDecrypt,
		"hello":           a.handleHello,
		"identities":      a.handleIdentities,
		"load-identities": a.handleLoadIdentities,
		"lock":            a.handleLock,
		"lock-in":         a.handleLockIn,
		"ping":            a.handlePing,
		"quit":            a.handleQuit,
		"session":         a.handleSessionCommand,
		"set-timeout":     a.handleSetTimeout,
		"ssh-identity":    a.handleSSHIdentity,
		"status":          a.handleStatus,
		"unlock":          a.handleUnlock,
	}
}

// capabilities renders the space-separated capability tokens returned by
// the hello command: every dispatchable command except hello itself (the
// negotiation command advertises the others, not itself), plus maxline
// and the version token. The version token is diagnostic only and must
// never be used to gate behaviour.
func (a *Agent) capabilities() string {
	handlers := a.commandHandlers()
	toks := make([]string, 0, len(handlers))
	for cmd := range handlers {
		if cmd == "hello" {
			continue
		}
		toks = append(toks, cmd)
	}
	slices.Sort(toks)
	toks = append(toks, "maxline="+strconv.Itoa(maxLineSize))
	if v, ok := buildinfo.ModuleVersion(); ok {
		toks = append(toks, "version="+v)
	} else {
		toks = append(toks, "version=unknown")
	}

	return strings.Join(toks, " ")
}

func (a *Agent) handleConnection(ctx context.Context, conn net.Conn) {
	defer func() {
		_ = conn.Close()
	}()

	if err := verifyPeerCred(conn); err != nil {
		debug.Log("rejecting agent connection: %s", err)

		return
	}

	scanner := bufio.NewScanner(conn)
	// no buffer is preallocated: the scanner starts at bufio's small
	// initial size and only doubles as the longest received line requires,
	// up to maxLineSize.
	scanner.Buffer(nil, maxLineSize)
	handlers := a.commandHandlers()
	for {
		if err := conn.SetReadDeadline(time.Now().Add(serverReadTimeout)); err != nil {
			return
		}
		if !scanner.Scan() {
			break
		}
		// Clear the deadline while executing commands (e.g. hardware token touch).
		// A scanner can still hold buffered commands after shutdown closed conn.
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			return
		}

		line := scanner.Text()

		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}

		cmd := parts[0]
		args := parts[1:]

		if handler, ok := handlers[cmd]; ok {
			if !handler(ctx, conn, args) {
				return
			}

			continue
		}

		// The first token of an unknown command may itself be a
		// mis-framed payload, e.g. a bare AGE-SECRET-KEY-1... line from
		// a newline-separated identities send (see identitiesToString in
		// the age package). Never log it verbatim: the 12-char prefix
		// (mirroring wrappedIdentity.SafeStr) reveals at most the
		// constant key-type prefix, never key material.
		debug.Log("received: unknown command %.12s... (%d bytes)", cmd, len(line))

		writeLine(conn, "ERR unknown command")
	}
	if err := scanner.Err(); err != nil {
		debug.Log("agent connection scan error: %s", err)
	}
}

func (a *Agent) handlePing(_ context.Context, conn net.Conn, _ []string) bool {
	debug.Log("received: ping")

	writeLine(conn, "OK")

	return true
}

func (a *Agent) handleStatus(_ context.Context, conn net.Conn, _ []string) bool {
	debug.Log("received: status")

	a.mux.Lock()
	locked := a.locked
	a.mux.Unlock()
	if locked {
		writeLine(conn, "OK locked")
	} else {
		writeLine(conn, "OK")
	}

	return true
}

func (a *Agent) handleIdentities(_ context.Context, conn net.Conn, args []string) bool {
	a.loadLegacyIdentities(conn, args)

	return true
}

func (a *Agent) handleSSHIdentity(_ context.Context, conn net.Conn, args []string) bool {
	writeLine(conn, a.addSSHIdentityResponse(args))

	return true
}

func (a *Agent) handleDecrypt(_ context.Context, conn net.Conn, args []string) bool {
	// the argument is base64 ciphertext: log only its encoded size,
	// the relevant diagnostic for the scanner line-size limit
	// (see issue #3508)
	if len(args) == 1 {
		debug.Log("received: decrypt (%d bytes)", len(args[0]))
	} else {
		debug.Log("received: decrypt")
	}

	if len(args) != 1 {
		writeLine(conn, "ERR missing ciphertext")

		return true
	}
	ciphertext, err := base64.StdEncoding.DecodeString(args[0])
	if err != nil {
		writeLine(conn, "ERR failed to decode ciphertext: "+err.Error())

		return true
	}
	plaintext, err := a.decrypt(ciphertext)
	if err != nil {
		if errors.Is(err, ErrAgentLocked) {
			writeLine(conn, "ERR agent is locked")

			return true
		}

		writeLine(conn, "ERR failed to decrypt: "+err.Error())

		return true
	}
	writeLine(conn, "OK "+base64.StdEncoding.EncodeToString(plaintext))

	return true
}

func (a *Agent) handleLock(_ context.Context, conn net.Conn, _ []string) bool {
	debug.Log("received: lock")

	a.lock()
	writeLine(conn, "OK")

	return true
}

// handleLockIn reports the seconds remaining until the inactivity timer
// locks the agent. It is a read-only query: it never arms, resets or
// disarms the timer, so polling it cannot keep a session alive. The
// response is "OK <seconds>", where a negative value means no auto-lock
// is scheduled (the timer is disabled or the agent is already locked).
func (a *Agent) handleLockIn(_ context.Context, conn net.Conn, _ []string) bool {
	debug.Log("received: lock-in")

	writeLine(conn, "OK "+strconv.Itoa(a.lockInSeconds()))

	return true
}

// lockInSeconds returns the whole seconds until the auto-lock timer fires,
// or -1 when no auto-lock is scheduled. It is a pure read of the timer
// deadline and never mutates agent state.
func (a *Agent) lockInSeconds() int {
	a.mux.Lock()
	defer a.mux.Unlock()
	if a.locked || a.lockAt.IsZero() {
		return -1
	}

	return int(time.Until(a.lockAt).Seconds())
}

func (a *Agent) handleUnlock(_ context.Context, conn net.Conn, _ []string) bool {
	debug.Log("received: unlock")

	if err := a.unlock(); err != nil {
		writeLine(conn, "ERR "+err.Error())

		return true
	}

	debug.Log("unlocked agent")
	writeLine(conn, "OK")

	return true
}

func (a *Agent) handleSetTimeout(_ context.Context, conn net.Conn, args []string) bool {
	writeLine(conn, a.setTimeoutResponse(args))

	return true
}

// handleSessionCommand adapts the source-bound session protocol (see
// session.go) to the common dispatch table.
func (a *Agent) handleSessionCommand(_ context.Context, conn net.Conn, args []string) bool {
	a.handleSession(conn, args)

	return true
}

func (a *Agent) handleLoadIdentities(_ context.Context, conn net.Conn, args []string) bool {
	// The arguments hold private key material: log none of them.
	debug.Log("received: load-identities")

	if err := a.loadIdentities(args); err != nil {
		writeLine(conn, "ERR "+err.Error())

		return true
	}
	writeLine(conn, "OK")

	return true
}

func (a *Agent) handleQuit(ctx context.Context, conn net.Conn, _ []string) bool {
	debug.Log("received: quit")

	writeLine(conn, "OK")
	go a.Shutdown(ctx)

	return false
}

// handleHello is a stateless, voluntary capability exchange (issue #3624):
//
//	client> hello [gopass/<version>]   (argument ignored beyond diagnostics)
//	agent<  OK <command tokens...> maxline=<n> version=<v>
//
// No per-connection or global state is kept; receiving or not receiving
// hello must never change any other command's behaviour. Clients detect a
// pre-hello (legacy) agent by hello yielding any ERR response, without
// matching the error text.
func (a *Agent) handleHello(_ context.Context, conn net.Conn, args []string) bool {
	// the client version argument is not sensitive (a self-reported
	// gopass/x.y.z string) and is diagnostics-only
	if len(args) > 0 {
		debug.Log("received: hello %s", args[0])
	} else {
		debug.Log("received: hello")
	}

	writeLine(conn, "OK "+a.capabilities())

	return true
}

func (a *Agent) addSSHIdentityResponse(args []string) string {
	if err := a.addSSHIdentity(args); err != nil {
		return "ERR " + err.Error()
	}

	return "OK"
}

func (a *Agent) addSSHIdentity(args []string) error {
	// The argument is an unencrypted OpenSSH private key. Log only its encoded
	// size and never the payload itself.
	if len(args) != 1 {
		debug.Log("received: ssh-identity")

		return fmt.Errorf("missing SSH identity")
	}
	debug.Log("received: ssh-identity (%d bytes)", len(args[0]))

	privateKey, err := base64.StdEncoding.DecodeString(args[0])
	if err != nil {
		return fmt.Errorf("failed to decode SSH identity: %w", err)
	}
	id, err := agessh.ParseIdentity(privateKey)
	clear(privateKey)
	if err != nil {
		return fmt.Errorf("failed to parse SSH identity: %w", err)
	}

	a.mux.Lock()
	if a.stopped {
		a.mux.Unlock()

		return fmt.Errorf("agent is stopped")
	}
	if a.source != "" || a.unlockToken != "" {
		a.mux.Unlock()

		return fmt.Errorf("cannot add external SSH identities to a keyring session")
	}
	if a.locked {
		a.mux.Unlock()

		return ErrAgentLocked
	}
	a.identities = append(a.identities, id)
	if a.timeout > 0 {
		a.startTimerLocked()
	}
	a.mux.Unlock()
	debug.Log("loaded SSH identity")

	return nil
}

func (a *Agent) setTimeoutResponse(args []string) string {
	// The timeout value is not sensitive.
	if len(args) > 0 {
		debug.Log("received: set-timeout %s", args[0])
	} else {
		debug.Log("received: set-timeout")
	}

	if len(args) != 1 {
		return "ERR missing timeout"
	}
	timeout, err := parseAgentTimeout(args[0])
	if err != nil {
		return "ERR " + err.Error()
	}
	if err := a.setTimeout(timeout); err != nil {
		return "ERR " + err.Error()
	}

	return "OK"
}

func (a *Agent) setTimeout(timeout time.Duration) error {
	a.mux.Lock()
	defer a.mux.Unlock()

	if a.stopped {
		return fmt.Errorf("agent is stopped")
	}
	if a.source != "" {
		return fmt.Errorf("cannot change timeout during a keyring session")
	}
	a.timeout = timeout
	// A locked agent holds nothing to expire, and restarting the timer would
	// invalidate the token of an unlock that is waiting for its passphrase.
	if a.locked {
		return nil
	}
	a.startTimerLocked()

	return nil
}

func (a *Agent) lock() {
	a.mux.Lock()
	defer a.mux.Unlock()

	a.clearLocked()
	debug.Log("cleared identities from memory and locked agent")
}

func (a *Agent) decrypt(ciphertext []byte) ([]byte, error) {
	a.mux.Lock()
	if a.source != "" {
		a.mux.Unlock()

		return nil, fmt.Errorf("session decryption requires source")
	}
	ids, sessGen, err := a.snapshotIdentitiesLocked()
	a.mux.Unlock()
	if err != nil {
		return nil, err
	}

	return a.decryptWithSnapshot(ciphertext, ids, sessGen)
}

// snapshotIdentitiesLocked validates agent state, refreshes the idle timer,
// and returns a shallow snapshot of cached identities so age.Decrypt (which
// may invoke slow external plugins) can run without holding a.mux.
// Requires a.mux to be held.
func (a *Agent) snapshotIdentitiesLocked() ([]age.Identity, uint64, error) {
	if a.stopped {
		return nil, 0, fmt.Errorf("agent is stopped")
	}
	if a.locked {
		return nil, 0, ErrAgentLocked
	}
	if a.timeout > 0 {
		a.startTimerLocked()
	}

	return slices.Clone(a.identities), a.sessionGen, nil
}

func (a *Agent) decryptWithSnapshot(ciphertext []byte, ids []age.Identity, sessGen uint64) ([]byte, error) {
	outBuf := &bytes.Buffer{}
	f := bytes.NewReader(ciphertext)
	r, err := age.Decrypt(f, identityorder.Preserve(ids)...)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt: %w", err)
	}

	if _, err := io.Copy(outBuf, r); err != nil {
		return nil, fmt.Errorf("failed to read plaintext: %w", err)
	}

	plaintext := outBuf.Bytes()

	a.mux.Lock()
	if a.stopped || a.locked || a.sessionGen != sessGen {
		a.mux.Unlock()
		clear(plaintext)

		return nil, ErrAgentLocked
	}
	if a.timeout > 0 {
		a.startTimerLocked()
	}
	a.mux.Unlock()

	return plaintext, nil
}

func (a *Agent) loadLegacyIdentities(conn io.Writer, args []string) {
	// The arguments contain private key material. Each identity is
	// logged and hidden unless GOPASS_DEBUG_LOG_SECRETS is set
	debug.Log("received: identities [%d ids]", len(args))
	for _, id := range args {
		debug.Log("received: identity: %s", out.Secret(id))
	}

	if len(args) < 1 {
		writeLine(conn, "ERR missing identities")

		return
	}
	ids, err := parseIdentities(strings.NewReader(strings.Join(args, "\n")))
	if err != nil {
		writeLine(conn, "ERR failed to parse identities: "+err.Error())

		return
	}
	a.mux.Lock()
	if a.stopped {
		a.mux.Unlock()
		writeLine(conn, "ERR agent is stopped")

		return
	}
	a.identities = ids
	a.source = ""
	a.sessionGen++
	a.startTimerLocked()
	a.mux.Unlock()
	debug.Log("loaded %d identities", len(ids))
	writeLine(conn, "OK")
}

func (a *Agent) unlock() error {
	a.mux.Lock()
	defer a.mux.Unlock()
	if a.stopped {
		return fmt.Errorf("agent is stopped")
	}
	a.locked = false
	a.startTimerLocked()

	return nil
}

// ListenSocket binds a unix domain socket at socketPath using the same
// platform-specific security hardening (0700/0600 modes on Unix, owner-only
// NTFS DACLs on Windows) that Client.checkSocketSecurity expects.
func ListenSocket(socketPath string) (net.Listener, error) {
	l, _, err := listenSocket(socketPath)

	return l, err
}
