// Package updater provides a simple update mechanism for gopass.
// It will check for updates, download the latest release and
// verify the GPG signature of the release.
package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"runtime"
	rdebug "runtime/debug"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

// UpdateMoveAfterQuit is exported for testing.
var UpdateMoveAfterQuit = true

// Update will start the interactive update assistant. If pre is true it will
// consider pre-releases such as release candidates.
//
//nolint:goerr113
func Update(ctx context.Context, currentVersion semver.Version, pre bool) error {
	if err := IsUpdateable(ctx); err != nil {
		out.Errorf(ctx, "Your gopass binary is externally managed. Cannot update: %q", err)

		return err
	}

	dest, err := executable(ctx)
	if err != nil {
		return err
	}

	rel, err := FetchLatestRelease(ctx)
	if pre {
		rel, err = FetchLatestPrerelease(ctx)
	}

	if err != nil {
		return err
	}

	debug.Log("Current: %s - Latest: %s", currentVersion.String(), rel.Version.String())
	// binary is newer or equal to the latest release -> nothing to do
	forceUpdate := os.Getenv("GOPASS_FORCE_UPDATE") != ""
	if !rel.Version.GT(currentVersion) {
		out.Printf(ctx, "gopass is up to date (%s)", currentVersion.String())

		if !forceUpdate {
			return nil
		}
	}

	sumsName := expectedChecksumsName(rel.Version)
	sigName := expectedChecksumsSigName(rel.Version)
	archive := archiveName(rel.Version)

	debug.Log("downloading %q ...", sumsName)

	_, sha256sums, err := downloadAsset(ctx, rel.Assets, sumsName, maxMetadataSize)
	if err != nil {
		return err
	}

	debug.Log("downloading %q ...", sigName)

	_, sig, err := downloadAsset(ctx, rel.Assets, sigName, maxMetadataSize)
	if err != nil {
		return err
	}

	debug.Log("verifying GPG signature ...")

	ok, err := gpgVerify(sha256sums, sig)
	if err != nil {
		return fmt.Errorf("signature verification failed: %w", err)
	}

	if !ok {
		return fmt.Errorf("GPG signature verification for %s failed", sumsName)
	}

	debug.Log("GPG signature OK!")

	debug.Log("finding hashsum entry for %q", archive)

	wantHash, err := findHashForFile(sha256sums, archive)
	if err != nil {
		return fmt.Errorf("the signed checksums do not cover release %s: %w", rel.Version, err)
	}

	debug.Log("downloading archive %q ...", archive)

	dlFilename, buf, err := downloadAsset(ctx, rel.Assets, archive, maxArchiveSize)
	if err != nil {
		return err
	}

	debug.Log("calculating hashsum of downloaded archive ...")

	gotHash := sha256.Sum256(buf)
	if !bytes.Equal(wantHash, gotHash[:]) {
		return fmt.Errorf("SHA256 hash mismatch, want %02x, got %02x", wantHash, gotHash)
	}

	debug.Log("hashsums match!")
	debug.Log("extracting binary from tarball ...")

	if err := extractFile(buf, dlFilename, dest); err != nil {
		return err
	}

	debug.Log("extracted %q to %q", dlFilename, dest)
	debug.Log("success!")

	return nil
}

func expectedChecksumsName(v semver.Version) string {
	return fmt.Sprintf("gopass_%s_SHA256SUMS", v.String())
}

func expectedChecksumsSigName(v semver.Version) string {
	return fmt.Sprintf("gopass_%s_SHA256SUMS.sig", v.String())
}

func archiveName(v semver.Version) string {
	return expectedArchiveName(v, runtime.GOOS, runtime.GOARCH, runtimeGOARM())
}

func expectedArchiveName(v semver.Version, goos, goarch, goarm string) string {
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}

	arch := goarch
	if goarch == "arm" {
		if goarm == "6" || goarm == "7" {
			arch = "armv" + goarm
		} else {
			arch = "armv7"
		}
	}

	return fmt.Sprintf("gopass-%s-%s-%s.%s", v.String(), goos, arch, ext)
}

func runtimeGOARM() string {
	bi, ok := rdebug.ReadBuildInfo()
	if !ok {
		return ""
	}

	for _, s := range bi.Settings {
		if s.Key == "GOARM" {
			return s.Value
		}
	}

	return ""
}
