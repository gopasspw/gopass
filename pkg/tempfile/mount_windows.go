//go:build windows

package tempfile

import (
	"context"
	"fmt"
	"os"

	"github.com/gopasspw/gopass/pkg/debug"
	"golang.org/x/sys/windows"
)

var shmDir = ""

// tempdirBase returns empty string so os.MkdirTemp uses the OS temporary directory.
func tempdirBase() string {
	return ""
}

func (t *File) mount(context.Context) error {
	_ = t.dev
	if t.dir == "" {
		return nil
	}

	if err := setOwnerOnlyDirACL(t.dir); err != nil {
		return fmt.Errorf("failed to set owner-only ACL on %s: %w", t.dir, err)
	}

	debug.Log("applied owner-only NTFS DACL to disk-backed temporary directory %s", t.dir)

	return nil
}

func (t *File) unmount(context.Context) error {
	return nil
}

// setOwnerOnlyDirACL configures a protected NTFS DACL on path granting full
// control exclusively to the current user's SID, inherited by files created
// inside the temporary directory.
func setOwnerOnlyDirACL(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("failed to stat %q: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("temporary path %q is not a regular directory", path)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("failed to get current Windows user SID: %w", err)
	}

	entries := []windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.SET_ACCESS,
		Inheritance:       windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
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
