package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

var reservedComponents = map[string]struct{}{
	".git":                 {},
	".jj":                  {},
	".fslckout":            {},
	"_fossil_":             {},
	".public-keys":         {},
	".gpg-keys":            {},
	".gpg-id":              {},
	".age-recipients":      {},
	".age-ids":             {},
	".plain-id":            {},
	".gopass-mapping":      {},
	".gitattributes":       {},
	".gitignore":           {},
	".pass-template":       {},
	".gopass-audit-ignore": {},
}

// reservedRootComponents are only reserved as the first path component. The
// store's own config files live at its root, and only there can they be the git
// metadata of a bare repository.
var reservedRootComponents = map[string]struct{}{
	"config":          {},
	"config.worktree": {},
}

var windowsReservedDevices = map[string]struct{}{
	"con":  {},
	"prn":  {},
	"aux":  {},
	"nul":  {},
	"com1": {}, "com2": {}, "com3": {}, "com4": {}, "com5": {},
	"com6": {}, "com7": {}, "com8": {}, "com9": {},
	"lpt1": {}, "lpt2": {}, "lpt3": {}, "lpt4": {}, "lpt5": {},
	"lpt6": {}, "lpt7": {}, "lpt8": {}, "lpt9": {},
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// isReservedShortVCSName checks NTFS 8.3 short aliases for .git and .jj
// (GIT~1..GIT~9, hashed GI<hex>~1..9, JJ~1..JJ~9).
func isReservedShortVCSName(lower string) bool {
	n := len(lower)
	if n < 4 || lower[n-2] != '~' || lower[n-1] < '1' || lower[n-1] > '9' {
		return false
	}
	if lower[:n-2] == "git" || lower[:n-2] == "jj" {
		return true
	}
	// Hashed NTFS 8.3 short name for .git: gi<1-4 hex>~<1-9>
	if n >= 5 && n <= 8 && strings.HasPrefix(lower, "gi") {
		for i := 2; i < n-2; i++ {
			if !isASCIIHex(lower[i]) {
				return false
			}
		}

		return true
	}

	return false
}

func isWindowsReservedDevice(base string) bool {
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	_, ok := windowsReservedDevices[base]

	return ok
}

// ValidateSecretName checks that a secret name is valid for use in the store.
// It rejects empty names, backslashes, control characters, double slashes, path
// traversal components (..), current directory components (.), leading or
// trailing slashes, leading dashes on path segments, reserved VCS/store
// metadata names, and Windows drive-relative or reserved device names.
func ValidateSecretName(name string) error {
	if name == "" {
		return fmt.Errorf("invalid secret name %q: must not be empty", name)
	}

	if strings.ContainsRune(name, '\\') {
		return fmt.Errorf("invalid secret name %q: must not contain backslashes", name)
	}

	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid secret name %q: must not contain control characters", name)
		}
	}

	if strings.Contains(name, "//") {
		return fmt.Errorf("invalid secret name %q: must not contain consecutive slashes", name)
	}

	// Reject names that start with a slash (absolute—likely a mistake).
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("invalid secret name %q: must not start with a slash", name)
	}

	// Reject platform-native absolute paths and Windows drive-relative paths (e.g. "C:foo").
	if filepath.IsAbs(name) || (len(name) >= 2 && isASCIIAlpha(name[0]) && name[1] == ':') {
		return fmt.Errorf("invalid secret name %q: must not be an absolute or drive-relative path", name)
	}

	// Reject names that end with a slash, which would produce an empty basename
	// (e.g. "dir/.gpg").
	if strings.HasSuffix(name, "/") {
		return fmt.Errorf("invalid secret name %q: must not end with a slash", name)
	}

	for pos, part := range strings.Split(name, "/") {
		if part == ".." {
			return fmt.Errorf("invalid secret name %q: must not contain path traversal (..)", name)
		}
		if part == "." {
			return fmt.Errorf("invalid secret name %q: must not contain current directory component (.)", name)
		}
		if strings.HasPrefix(part, "-") {
			return fmt.Errorf("invalid secret name %q: path component %q must not start with '-'", name, part)
		}
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return fmt.Errorf("invalid secret name %q: path component %q must not end with a dot or space", name, part)
		}

		// Normalize for case-insensitive reserved checks (strip NTFS ADS suffix and trailing dots/spaces).
		norm := part
		if i := strings.IndexByte(norm, ':'); i >= 0 {
			norm = norm[:i]
		}
		norm = strings.ToLower(strings.TrimRight(norm, ". "))

		_, reserved := reservedComponents[norm]
		if !reserved && pos == 0 {
			_, reserved = reservedRootComponents[norm]
		}
		if reserved || isReservedShortVCSName(norm) {
			return fmt.Errorf("invalid secret name %q: path component %q is reserved", name, part)
		}
		if isWindowsReservedDevice(norm) {
			return fmt.Errorf("invalid secret name %q: path component %q is a reserved device name", name, part)
		}
	}

	return nil
}
