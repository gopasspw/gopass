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
	if currentVersion.GTE(rel.Version) {
		out.Printf(ctx, "gopass is up to date (%s)", currentVersion.String())

		if gfu := os.Getenv("GOPASS_FORCE_UPDATE"); gfu == "" {
			return nil
		}
	}

	debug.Log("downloading SHA256SUMS ...")

	_, sha256sums, err := downloadAsset(ctx, rel.Assets, "SHA256SUMS", maxChecksumSize)
	if err != nil {
		return err
	}

	debug.Log("downloading SHA256SUMS.sig ...")

	_, sig, err := downloadAsset(ctx, rel.Assets, "SHA256SUMS.sig", maxChecksumSize)
	if err != nil {
		return err
	}

	debug.Log("verifying GPG signature ...")

	ok, err := gpgVerify(sha256sums, sig)
	if err != nil {
		return fmt.Errorf("signature verification failed: %w", err)
	}

	if !ok {
		return fmt.Errorf("GPG signature verification for SHA256SUMS failed")
	}

	debug.Log("GPG signature OK!")

	// The signature covers the checksums only. Looking up the archive under
	// the name of the announced version ties both to that release.
	archive := archiveName(rel.Version)
	debug.Log("downloading tarball %q ...", archive)

	_, buf, err := downloadAsset(ctx, rel.Assets, archive, maxExtractSize)
	if err != nil {
		return err
	}

	debug.Log("finding hashsum entry for %q", archive)

	wantHash, err := findHashForFile(sha256sums, archive)
	if err != nil {
		return fmt.Errorf("the signed checksums do not cover release %s: %w", rel.Version, err)
	}

	debug.Log("calculating hashsum of downloaded archive ...")

	gotHash := sha256.Sum256(buf)
	if !bytes.Equal(wantHash, gotHash[:]) {
		return fmt.Errorf("SHA256 hash mismatch, want %02x, got %02x", wantHash, gotHash)
	}

	debug.Log("hashsums match!")
	debug.Log("extracting binary from tarball ...")

	if err := extractFile(buf, archive, dest); err != nil {
		return err
	}

	debug.Log("extracted %q to %q", archive, dest)
	debug.Log("success!")

	return nil
}

// archiveName returns the name of the release archive of the given version
// for the current platform.
func archiveName(version semver.Version) string {
	ext := "tar.gz"
	if runtime.GOOS == "windows" {
		ext = "zip"
	}

	return fmt.Sprintf("gopass-%s-%s-%s.%s", version, runtime.GOOS, runtime.GOARCH, ext)
}
