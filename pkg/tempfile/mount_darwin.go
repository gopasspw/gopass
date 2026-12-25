//go:build darwin

package tempfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gopasspw/gopass/pkg/debug"
)

var (
	shmDir            = ""
	validDarwinDiskRe = regexp.MustCompile(`^/dev/disk[0-9]+$`)
)

func macosBin(absPath, fallback string) string {
	if _, err := os.Stat(absPath); err == nil {
		return absPath
	}

	return fallback
}

func tempdirBase() string {
	return ""
}

// ramdiskSpec is the size of the ramdisk we create, in 512 byte sectors.
// 32768 sectors * 512 byte = 16 MiB.
const ramdiskSpec = "ram://32768"

// hasNoDiskutilImage records that `diskutil image attach` is unavailable on
// this host, so we only pay for the failed exec once per process.
var hasNoDiskutilImage atomic.Bool

// attach creates a ramdisk and returns its device node.
//
// Recent macOS releases (confirmed on 27.0) deprecated the hdiutil disk image
// interface, which hdid(8) is a thin wrapper around. It still works, but prints
//
//	hdiutil: WARNING: 'hdiutil attach -nomount ...' is deprecated.
//	Please use 'diskutil image attach --noMount ...' instead.
//
// to stderr on every invocation, which leaks into the output of every gopass
// command that needs a secure tempdir, e.g. `gopass edit`. Prefer the
// replacement and fall back to hdid on releases that do not have it.
func attach(ctx context.Context) (string, error) {
	if hasNoDiskutilImage.Load() {
		return attachHdid(ctx)
	}

	dev, err := attachDiskutil(ctx)
	if err == nil {
		return dev, nil
	}

	debug.Log("diskutil image attach failed, falling back to hdid: %s", err)

	dev, err = attachHdid(ctx)
	if err != nil {
		return "", err
	}

	// hdid succeeded where diskutil did not, so this release predates the
	// `image` verb. Skip the probe for the rest of the process. A genuine
	// attach failure fails hdid too, and is not remembered.
	hasNoDiskutilImage.Store(true)

	return dev, nil
}

// attachDiskutil uses the `diskutil image attach` interface that supersedes
// hdiutil. It returns an error on releases that predate the `image` verb, which
// is why attach keeps the hdid path around.
//
// Stderr is captured rather than passed through: we may still fall back to
// hdid, and the user should not see the diagnostics of an attempt that did not
// end up mattering.
func attachDiskutil(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, macosBin("/usr/sbin/diskutil", "diskutil"), "image", "attach", "--noMount", "--nobrowse", ramdiskSpec)
	cmd.SysProcAttr = attachSysProcAttr()

	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)

	cmdout, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			debug.Log("diskutil stderr: %s", ee.Stderr)
		}

		return "", fmt.Errorf("failed to create disk with diskutil: %w", err)
	}

	return parseDev(string(cmdout))
}

// attachHdid uses hdid(8), the only interface available on older releases.
func attachHdid(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, macosBin("/usr/bin/hdid", "hdid"), "-drivekey", "system-image=yes", "-nomount", ramdiskSpec)
	cmd.SysProcAttr = attachSysProcAttr()
	cmd.Stderr = os.Stderr

	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)

	cmdout, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to create disk with hdid: %w", err)
	}

	return parseDev(string(cmdout))
}

// attachSysProcAttr keeps the signals of the terminal, like the one of Ctrl+C,
// away from an attach command. See mount for why it must not be interrupted.
func attachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// parseDev extracts and validates the device node from the output of an attach
// command. hdid pads its output with spaces and tabs, diskutil does not, so we
// can not simply cut at the first space.
func parseDev(out string) (string, error) {
	debug.Log("Output: %s", out)

	fields := strings.Fields(out)
	if len(fields) < 1 {
		return "", fmt.Errorf("no device node in attach output: %q", out)
	}

	if !validDarwinDiskRe.MatchString(fields[0]) {
		return "", fmt.Errorf("unexpected device node in attach output: %q", fields[0])
	}

	return fields[0], nil
}

func (t *File) ejectDetached(ctx context.Context) {
	if t.dev == "" {
		return
	}

	dev := t.dev
	t.dev = ""

	ejectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ejectCtx, macosBin("/usr/sbin/diskutil", "diskutil"), "quiet", "eject", dev)
	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Run(); err != nil {
		debug.Log("failed to eject ramdisk %s during mount cleanup: %s", dev, err)
	}
}

func (t *File) mount(ctx context.Context) error {
	// create 16MB ramdisk
	//
	// If this was interrupted we might not learn the device of a ramdisk that
	// already exists, and it would stay attached until the next reboot. So let
	// it finish. The next command fails if ctx was cancelled, and ejects it.
	attachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	dev, err := attach(attachCtx)
	if err != nil {
		return err
	}

	t.dev = dev

	// The filesystem mode only restricts the mount point. The device nodes
	// hold the same bytes, and macOS may create them group readable. Not
	// fatal: the nodes are no more open than without this step.
	for _, node := range []string{dev, strings.Replace(dev, "/dev/disk", "/dev/rdisk", 1)} {
		if err := os.Chmod(node, 0o600); err != nil {
			debug.Log("failed to restrict access to %s: %s", node, err)
		}
	}

	// create filesystem on ramdisk
	cmd := exec.CommandContext(ctx, macosBin("/sbin/newfs_hfs", "newfs_hfs"), "-M", "700", t.dev)
	cmd.Stderr = os.Stderr

	if debug.IsEnabled() {
		cmd.Stdout = os.Stdout
	}

	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Run(); err != nil {
		t.ejectDetached(ctx)

		return fmt.Errorf("failed to make filesystem on %s: %w", dev, err)
	}

	// mount ramdisk with execution/device/suid restrictions
	cmd = exec.CommandContext(ctx, macosBin("/usr/sbin/diskutil", "diskutil"), "mount", "nobrowse", "-mountOptions", "rw,noatime,noexec,nosuid,nodev", "-mountpoint", t.dir, t.dev)
	cmd.Stderr = os.Stderr
	if debug.IsEnabled() {
		cmd.Stdout = os.Stdout
	}

	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Run(); err != nil {
		t.ejectDetached(ctx)

		return fmt.Errorf("failed to mount filesystem %s to %s: %w", dev, t.dir, err)
	}

	// Wait for the mount to settle. This is a hack.
	time.Sleep(100 * time.Millisecond)

	// Instruct macOS Spotlight (mds) not to index the mounted secret ramdisk.
	noIndex := filepath.Join(t.dir, ".metadata_never_index")
	if fh, err := os.OpenFile(noIndex, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
		_ = fh.Close()
	} else {
		debug.Log("failed to create %s: %s", noIndex, err)
	}

	t.ramBacked = true

	return nil
}

func (t *File) unmount(ctx context.Context) error {
	unmountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	bo := backoff.NewExponentialBackOff()
	bo.MaxElapsedTime = 10 * time.Second

	return backoff.Retry(func() error {
		return t.tryUnmount(unmountCtx)
	}, backoff.WithContext(bo, unmountCtx))
}

func (t *File) tryUnmount(ctx context.Context) error {
	if t.dir == "" || t.dev == "" {
		return nil
	}

	diskutil := macosBin("/usr/sbin/diskutil", "diskutil")

	// unmount ramdisk
	cmd := exec.CommandContext(ctx, diskutil, "unmountDisk", t.dev)
	cmd.Stderr = os.Stderr
	if debug.IsEnabled() {
		cmd.Stdout = os.Stdout
	}

	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to run command '%+v': %w", cmd.Args, err)
	}

	// eject disk
	cmd = exec.CommandContext(ctx, diskutil, "quiet", "eject", t.dev)
	cmd.Stderr = os.Stderr
	if debug.IsEnabled() {
		cmd.Stdout = os.Stdout
	}

	debug.Log("CMD: %s %+v", cmd.Path, cmd.Args)
	if err := cmd.Run(); err != nil {
		return err
	}

	t.dev = ""

	return nil
}
