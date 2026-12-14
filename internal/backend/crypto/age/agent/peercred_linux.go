//go:build linux

package agent

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// verifyPeerCred ensures the remote peer on a Unix domain socket connection
// belongs to the same UID as the current process using SO_PEERCRED.
func verifyPeerCred(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil
	}

	rawConn, err := uc.SyscallConn()
	if err != nil {
		return fmt.Errorf("failed to access unix socket fd: %w", err)
	}

	var ucred *unix.Ucred
	var sockErr error
	if err := rawConn.Control(func(fd uintptr) {
		ucred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return fmt.Errorf("failed to inspect peer credentials: %w", err)
	}
	if sockErr != nil {
		return fmt.Errorf("failed to read SO_PEERCRED: %w", sockErr)
	}
	if ucred.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("peer UID mismatch: got %d, want %d", ucred.Uid, os.Getuid())
	}

	return nil
}
