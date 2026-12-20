package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"time"

	"filippo.io/age"
)

const (
	// SessionStatusLocked indicates the agent is locked, holds no identities,
	// or holds a session bound to a different keyring source.
	SessionStatusLocked = "locked"
	// SessionStatusActive indicates the agent holds an unlocked source-bound
	// session matching the queried keyring fingerprint.
	SessionStatusActive = "session"
	// SessionStatusUnlocked indicates the agent holds unlocked identities
	// loaded without a source binding (for example via load-identities).
	SessionStatusUnlocked = "unlocked"
)

// handleSession handles the optional source-bound protocol. Legacy commands
// remain supported, but cannot establish a source-bound session.
func (a *Agent) handleSession(conn io.Writer, args []string) {
	if len(args) < 1 {
		writeLine(conn, "ERR missing session command")

		return
	}
	var err error
	switch args[0] {
	case "begin":
		if len(args) != 1 {
			err = fmt.Errorf("invalid session begin arguments")

			break
		}
		token := a.beginSession()
		if token == "" {
			err = fmt.Errorf("agent is stopped")

			break
		}
		writeLine(conn, "OK "+token)

		return
	case "load-generation":
		err = a.loadSessionGeneration(args[1:])
	case "load":
		err = a.loadSession(args[1:])
	case "decrypt":
		var plaintext []byte
		plaintext, err = a.decryptSession(args[1:])
		if err == nil {
			writeLine(conn, "OK "+base64.StdEncoding.EncodeToString(plaintext))

			return
		}
	case "status":
		var status string
		status, err = a.sessionStatus(args[1:])
		if err == nil {
			writeLine(conn, "OK "+status)

			return
		}
	default:
		err = fmt.Errorf("unknown session command")
	}
	if err != nil {
		writeLine(conn, "ERR "+err.Error())

		return
	}
	writeLine(conn, "OK")
}

// sessionStatus is a pure read-only query that reports whether the agent holds
// an unlocked session matching args[0] without mutating agent state or
// refreshing the inactivity timer.
func (a *Agent) sessionStatus(args []string) (string, error) {
	if len(args) != 1 || args[0] == "" {
		return "", fmt.Errorf("invalid session status arguments")
	}

	a.mux.Lock()
	defer a.mux.Unlock()

	if a.stopped {
		return "", fmt.Errorf("agent is stopped")
	}
	if a.locked || len(a.identities) == 0 {
		return SessionStatusLocked, nil
	}
	if a.source != "" {
		if a.source == args[0] {
			return SessionStatusActive, nil
		}

		return SessionStatusLocked, nil
	}

	return SessionStatusUnlocked, nil
}

func (a *Agent) loadSession(args []string) error {
	a.mux.Lock()
	defer a.mux.Unlock()

	return a.loadSessionLocked(args)
}

func (a *Agent) beginSession() string {
	a.mux.Lock()
	defer a.mux.Unlock()
	if a.stopped {
		return ""
	}
	a.clearLocked()
	a.unlockToken = rand.Text()

	return a.unlockToken
}

func (a *Agent) loadSessionGeneration(args []string) error {
	a.mux.Lock()
	defer a.mux.Unlock()
	if a.stopped {
		return fmt.Errorf("agent is stopped")
	}
	if len(args) != 4 {
		return fmt.Errorf("invalid session load arguments")
	}
	if args[2] == "" || args[2] != a.unlockToken {
		// Do not disturb a newer successful load or authentication attempt.
		return fmt.Errorf("session unlock invalidated by lock or reload")
	}

	return a.loadSessionLocked([]string{args[0], args[1], args[3]})
}

// loadIdentities serves "load-identities <timeout> <token> [<base64 identities>]".
// It replaces the identity set and unlocks the agent without a source binding,
// unless a lock or another load invalidated the token of the preceding
// "session begin". The identity set may be empty: SSH identities follow through
// ssh-identity.
func (a *Agent) loadIdentities(args []string) error {
	if len(args) < 2 || len(args) > 3 {
		return fmt.Errorf("invalid load-identities arguments")
	}
	timeout, err := parseAgentTimeout(args[0])
	if err != nil {
		return fmt.Errorf("invalid timeout: %w", err)
	}
	var ids []age.Identity
	if len(args) == 3 {
		data, err := base64.StdEncoding.DecodeString(args[2])
		if err != nil {
			return fmt.Errorf("failed to decode identities")
		}
		defer clear(data)
		if ids, err = parseIdentities(bytes.NewReader(data)); err != nil {
			return fmt.Errorf("failed to parse identities: %w", err)
		}
	}

	a.mux.Lock()
	defer a.mux.Unlock()
	if a.stopped {
		return fmt.Errorf("agent is stopped")
	}
	if args[1] == "" || args[1] != a.unlockToken {
		return fmt.Errorf("unlock invalidated by lock or reload")
	}
	a.identities = ids
	a.source = ""
	a.locked = false
	a.sessionGen++
	a.timeout = timeout
	a.startTimerLocked()

	return nil
}

// loadSessionLocked requires a.mux to be held.
func (a *Agent) loadSessionLocked(args []string) error {
	if a.stopped {
		return fmt.Errorf("agent is stopped")
	}
	// Explicit reload replaces credentials, never leaving a previous session
	// usable if decoding or parsing the new identity material fails.
	a.clearLocked()
	if len(args) != 3 || args[0] == "" {
		return fmt.Errorf("invalid session load arguments")
	}
	timeout, err := parseAgentTimeout(args[1])
	if err != nil {
		return fmt.Errorf("invalid session timeout: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(args[2])
	if err != nil {
		return fmt.Errorf("failed to decode session identities")
	}
	defer clear(data)
	ids, err := parseIdentities(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("failed to parse session identities: %w", err)
	}
	if len(ids) == 0 {
		return fmt.Errorf("no identities specified")
	}
	a.identities = ids
	a.source = args[0]
	a.locked = false
	a.sessionGen++
	a.timeout = timeout
	a.startTimerLocked()

	return nil
}

func (a *Agent) decryptSession(args []string) ([]byte, error) {
	if len(args) != 2 || args[0] == "" {
		return nil, fmt.Errorf("invalid session decrypt arguments")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(args[1])
	if err != nil {
		return nil, fmt.Errorf("failed to decode ciphertext")
	}
	a.mux.Lock()
	if a.source != args[0] {
		a.clearLocked()
	}
	ids, sessGen, err := a.snapshotIdentitiesLocked()
	a.mux.Unlock()
	if err != nil {
		return nil, err
	}

	return a.decryptWithSnapshot(ciphertext, ids, sessGen)
}

// clearLocked invalidates pending authentication and releases cached identity
// references for explicit locks, timeouts and session invalidation. It does not
// guarantee immediate zeroization of all private-key copies in Go memory.
// Requires a.mux to be held.
func (a *Agent) clearLocked() {
	a.generation++
	a.sessionGen++
	a.unlockToken = ""
	a.identities = nil
	a.source = ""
	a.locked = true
	a.lockAt = time.Time{}
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
}

// startTimerLocked requires a.mux to be held. A superseded timeout must not
// clear credentials loaded by a newer session.
func (a *Agent) startTimerLocked() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.generation++
	a.unlockToken = ""
	generation := a.generation
	if a.timeout <= 0 {
		a.lockAt = time.Time{}

		return
	}
	a.lockAt = time.Now().Add(a.timeout)
	a.timer = time.AfterFunc(a.timeout, func() {
		a.mux.Lock()
		defer a.mux.Unlock()
		if a.generation == generation {
			a.clearLocked()
		}
	})
}
