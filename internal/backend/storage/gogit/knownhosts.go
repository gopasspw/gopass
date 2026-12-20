package gogit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/fsutil"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var (
	// ErrSSHHostKeyRejected is returned when an unknown SSH host key is rejected
	// by the user or when no TransportProvider is available to approve it.
	ErrSSHHostKeyRejected = errors.New("ssh host key rejected")
	// ErrSSHHostKeyMismatch is returned when an SSH server presents a host key
	// that does not match the pinned key in ssh_known_hosts.
	ErrSSHHostKeyMismatch = errors.New("ssh host key mismatch")
	// ErrSSHHostKeyInvalid is returned when a hostname or ssh_known_hosts file
	// fails security validation (e.g. symlink or control characters).
	ErrSSHHostKeyInvalid = errors.New("ssh host key validation failed")
)

// knownHostsMu serializes reads and atomic updates of <configDir>/ssh_known_hosts.
var knownHostsMu sync.Mutex

// knownHostsPath returns the persisted gopass SSH known_hosts file path inside
// the user config directory.
func knownHostsPath() string {
	return filepath.Join(appdir.UserConfig(), "ssh_known_hosts")
}

// sshHostKeyCallback builds a fail-closed ssh.HostKeyCallback that:
//  1. Checks persisted <configDir>/ssh_known_hosts first.
//  2. On a host-key mismatch, notifies provider (if non-nil) with
//     knownMismatch=true and ALWAYS fails closed without modifying the file.
//  3. On an unknown host:
//     - When provider is nil, falls back to existing system/user known_hosts
//     (SSH_KNOWN_HOSTS, ~/.ssh/known_hosts, /etc/ssh/ssh_known_hosts) and
//     fails closed if still unknown or mismatched.
//     - When provider is non-nil, invokes provider.VerifySSHHostKey(..., false),
//     failing closed on error or HostKeyReject, accepting transiently on
//     HostKeyAcceptOnce, and atomically persisting to ssh_known_hosts on
//     HostKeyAcceptAndPin.
func sshHostKeyCallback(ctx context.Context, provider TransportProvider) gossh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key gossh.PublicKey) error {
		normalizedHost := knownhosts.Normalize(hostname)
		if normalizedHost == "" || containsControlOrNewline(normalizedHost) || strings.ContainsAny(normalizedHost, " \t") {
			return fmt.Errorf("%w: invalid hostname", ErrSSHHostKeyInvalid)
		}

		path := knownHostsPath()
		matched, mismatch, err := checkAppKnownHosts(path, hostname, remote, key)
		if err != nil {
			return err
		}
		if matched {
			return nil
		}

		fingerprint := gossh.FingerprintSHA256(key)
		keyType := key.Type()

		if mismatch {
			if provider != nil {
				_, _ = provider.VerifySSHHostKey(ctx, normalizedHost, keyType, fingerprint, true)
			}

			return fmt.Errorf("%w: host %s presented %s key %s", ErrSSHHostKeyMismatch, normalizedHost, keyType, fingerprint)
		}

		// Unknown in <configDir>/ssh_known_hosts.
		if provider == nil {
			sysCB, sysErr := gitssh.NewKnownHostsCallback()
			if sysErr != nil {
				return fmt.Errorf("%w: host %s (%s %s): %w", ErrSSHHostKeyRejected, normalizedHost, keyType, fingerprint, sysErr)
			}

			return sysCB(hostname, remote, key)
		}

		decision, err := provider.VerifySSHHostKey(ctx, normalizedHost, keyType, fingerprint, false)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrSSHHostKeyRejected, err)
		}

		switch decision {
		case HostKeyAcceptOnce:
			return nil
		case HostKeyAcceptAndPin:
			if err := pinAppKnownHost(path, normalizedHost, key); err != nil {
				return fmt.Errorf("failed to persist ssh host key: %w", err)
			}

			return nil
		case HostKeyReject:
			return fmt.Errorf("%w: host %s (%s %s)", ErrSSHHostKeyRejected, normalizedHost, keyType, fingerprint)
		default:
			return fmt.Errorf("%w: host %s (%s %s)", ErrSSHHostKeyRejected, normalizedHost, keyType, fingerprint)
		}
	}
}

// checkAppKnownHosts checks key against the persisted gopass ssh_known_hosts
// file. It returns (true, false, nil) on a match, (false, true, nil) on a key
// mismatch, (false, false, nil) when the file does not exist or the host is not
// listed, and a non-nil error on symlink/IO/parse/revoked-key failures.
func checkAppKnownHosts(path, hostname string, remote net.Addr, key gossh.PublicKey) (bool, bool, error) {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()

	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, false, nil
		}

		return false, false, fmt.Errorf("%w: stat %s: %w", ErrSSHHostKeyInvalid, path, err)
	}
	if !fi.Mode().IsRegular() {
		return false, false, fmt.Errorf("%w: %s is not a regular file", ErrSSHHostKeyInvalid, path)
	}

	cb, err := knownhosts.New(path)
	if err != nil {
		return false, false, fmt.Errorf("%w: parse %s: %w", ErrSSHHostKeyInvalid, path, err)
	}

	err = cb(hostname, remote, key)
	if err == nil {
		return true, false, nil
	}

	var keyErr *knownhosts.KeyError
	if errors.As(err, &keyErr) {
		if len(keyErr.Want) > 0 {
			return false, true, nil
		}

		return false, false, nil
	}

	return false, false, fmt.Errorf("%w: %w", ErrSSHHostKeyMismatch, err)
}

// pinAppKnownHost atomically appends normalizedHost and key to path with 0o600
// permissions, refusing symlinks or non-regular files.
func pinAppKnownHost(path, normalizedHost string, key gossh.PublicKey) error {
	if normalizedHost == "" || containsControlOrNewline(normalizedHost) || strings.ContainsAny(normalizedHost, " \t") {
		return fmt.Errorf("%w: invalid hostname", ErrSSHHostKeyInvalid)
	}

	line := knownhosts.Line([]string{normalizedHost}, key)

	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("failed to create config dir: %w", err)
	}

	var existing []byte
	fi, err := os.Lstat(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("failed to stat %s: %w", path, err)
		}
	} else {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is not a regular file", ErrSSHHostKeyInvalid, path)
		}
		existing, err = os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", path, err)
		}
	}

	// Avoid writing duplicate lines if two goroutines concurrently approved
	// the same host key.
	for existingLine := range bytes.SplitSeq(existing, []byte("\n")) {
		if string(bytes.TrimRight(existingLine, "\r")) == line {
			return nil
		}
	}

	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString(line)
	buf.WriteByte('\n')

	return fsutil.WritePrivateFile(path, buf.Bytes())
}
