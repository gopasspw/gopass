//go:build windows

package agent

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func currentUserSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("failed to get current Windows user SID: %w", err)
	}

	return user.User.Sid, nil
}

// setOwnerOnlyACL configures a protected NTFS DACL on path granting access
// exclusively to the current user's SID.
func setOwnerOnlyACL(path string) error {
	userSID, err := currentUserSID()
	if err != nil {
		return err
	}

	entries := []windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.SET_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(userSID),
		},
	}}

	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("failed to build owner-only ACL: %w", err)
	}

	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	); err != nil {
		return fmt.Errorf("failed to apply owner-only ACL to %q: %w", path, err)
	}

	return nil
}

// verifyOwnerOnlyACL verifies that path is not a symlink, is owned by the
// current user, has a non-NULL DACL, and grants access only to the current
// user (plus built-in privileged system accounts when inherited on temp dirs).
func verifyOwnerOnlyACL(path string, expectDir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("failed to stat %q: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink at %q", path)
	}
	if expectDir && !info.IsDir() {
		return fmt.Errorf("socket directory %q is not a directory", path)
	}
	if !expectDir && info.IsDir() {
		return fmt.Errorf("socket path %q is a directory", path)
	}

	userSID, err := currentUserSID()
	if err != nil {
		return err
	}
	systemSID, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	adminSID, _ := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)

	sd, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return fmt.Errorf("failed to read security descriptor for %q: %w", path, err)
	}
	if sd == nil {
		return fmt.Errorf("missing security descriptor for %q", path)
	}

	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("failed to read owner for %q: %w", path, err)
	}
	if owner == nil || !owner.Equals(userSID) {
		return fmt.Errorf("path %q owned by wrong user", path)
	}

	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("failed to read DACL for %q: %w", path, err)
	}
	if dacl == nil {
		return fmt.Errorf("path %q has a NULL DACL allowing unrestricted access", path)
	}

	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("failed to inspect ACL entry %d for %q: %w", i, path, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if aceSID.Equals(userSID) {
			continue
		}
		if systemSID != nil && aceSID.Equals(systemSID) {
			continue
		}
		if adminSID != nil && aceSID.Equals(adminSID) {
			continue
		}

		return fmt.Errorf("path %q grants access to unexpected principal %s", path, aceSID.String())
	}

	return nil
}

func ensureSocketDir(socketDir string) error {
	if err := os.MkdirAll(socketDir, 0o700); err != nil {
		return fmt.Errorf("failed to create socket directory: %w", err)
	}

	info, err := os.Lstat(socketDir)
	if err != nil {
		return fmt.Errorf("failed to stat socket directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("socket directory %q is not a regular directory", socketDir)
	}

	if err := setOwnerOnlyACL(socketDir); err != nil {
		return err
	}

	return verifyOwnerOnlyACL(socketDir, true)
}

func listenSocket(socketPath string) (net.Listener, os.FileInfo, error) {
	socketDir := filepath.Dir(socketPath)
	if err := ensureSocketDir(socketDir); err != nil {
		return nil, nil, err
	}

	if _, err := os.Lstat(socketPath); err == nil {
		return nil, nil, fmt.Errorf("failed to listen on socket: %s already exists", socketPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("failed to inspect socket path: %w", err)
	}

	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to listen on socket: %w", err)
	}

	// Disable automatic unlinking before Lstat: if it fails, Close must not
	// remove a path whose ownership we could not verify.
	l.SetUnlinkOnClose(false)
	info, err := os.Lstat(socketPath)
	if err != nil {
		_ = l.Close()

		return nil, nil, fmt.Errorf("failed to stat socket: %w", err)
	}
	// Windows resolves file IDs lazily. Cache this ID now, not during
	// cleanup when the path may already point to a different listener.
	if !os.SameFile(info, info) {
		_ = l.Close()

		return nil, nil, fmt.Errorf("failed to identify agent socket")
	}
	if err := setOwnerOnlyACL(socketPath); err != nil {
		_ = l.Close()
		removeSocketIfSame(socketPath, info)

		return nil, nil, err
	}

	return l, info, nil
}
