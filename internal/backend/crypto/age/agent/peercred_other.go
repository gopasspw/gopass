//go:build !linux && !darwin && !freebsd && !dragonfly

package agent

import "net"

// verifyPeerCred is a no-op on platforms without SO_PEERCRED / LOCAL_PEERCRED
// support in x/sys/unix; socket directory and file ownership/permissions are
// still enforced by checkSocketSecurity.
func verifyPeerCred(_ net.Conn) error {
	return nil
}
