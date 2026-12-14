//go:build windows

package gpgconf

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"sort"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"golang.org/x/sys/windows/registry"
)

func detectBinary(ctx context.Context, bin string) (string, error) {
	// Prefer official registry-installed GPG binaries and return early if a
	// valid binary is found so untrusted PATH entries are never executed.
	regBins, err := searchRegistry(bin, nil)
	if err != nil {
		return "", err
	}
	if binary := selectBestBinary(ctx, regBins); binary != "" {
		debug.V(1).Log("using registry binary %q", binary)

		return binary, nil
	}

	pathBins, err := searchPath(bin, nil)
	if err != nil {
		return "", err
	}
	if binary := selectBestBinary(ctx, pathBins); binary != "" {
		debug.V(1).Log("using PATH binary %q", binary)

		return binary, nil
	}

	return "", errors.New("no gpg binary found")
}

func selectBestBinary(ctx context.Context, bins []string) string {
	bv := make(byVersion, 0, len(bins))
	for _, b := range bins {
		debug.V(3).Log("Looking for %q ...", b)
		if p, err := exec.LookPath(b); err == nil {
			gb := gpgBin{
				path: p,
				ver:  Version(ctx, p),
			}
			debug.V(1).Log("Found %q at %q (%s)", b, p, gb.ver.String())
			bv = append(bv, gb)
		}
	}
	if len(bv) < 1 {
		return ""
	}

	sort.Sort(sort.Reverse(bv))

	return bv[0].path
}

func detectBinaryCandidates(bin string) ([]string, error) {
	// gpg.exe for GPG4Win 3.0.0; would be gpg2.exe for 2.x
	bins := make([]string, 0, 4)

	bins, err := searchRegistry(bin, bins)
	if err != nil {
		return bins, err
	}

	bins, err = searchPath(bin, bins)
	if err != nil {
		return bins, err
	}

	return bins, nil
}

func searchRegistry(bin string, bins []string) ([]string, error) {
	// try to detect location of installed GPG4Win
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\GnuPG`, registry.QUERY_VALUE|registry.WOW64_32KEY)
	if err != nil {
		return bins, nil
	}
	defer func() {
		_ = k.Close()
	}()

	if v, _, err := k.GetStringValue("Install Directory"); err == nil && v != "" {
		for _, b := range []string{bin, "gpg2.exe", "gpg.exe"} {
			if b == "" {
				continue
			}
			gpgPath := filepath.Join(v, "bin", b)
			if fsutil.IsFile(gpgPath) {
				bins = append(bins, gpgPath)
			}
		}
	}

	return bins, nil
}

func searchPath(bin string, bins []string) ([]string, error) {
	// try to detect location for GPG installed somewhere on the PATH
	for _, b := range []string{bin, "gpg2.exe", "gpg.exe"} {
		if b == "" {
			continue
		}
		gpgPath, err := exec.LookPath(b)
		if err != nil {
			continue
		}

		if fsutil.IsFile(gpgPath) {
			bins = append(bins, gpgPath)
		}
	}

	return bins, nil
}
