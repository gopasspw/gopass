//go:build windows

package gitfs

func gitSSHCommand() string {
	return ""
}

func isLegacySSHCommand(string) bool {
	return false
}

func restoreControlDir(string) {}
