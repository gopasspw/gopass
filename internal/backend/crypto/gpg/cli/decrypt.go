package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	gpgStatusPrefix  = "[GNUPG:] "
	maxStatusLineLen = 64 * 1024
	maxStatusLines   = 16384
)

// libgpg-error bit layout and constants.
// Bits 24..30 encode the error source (7 bits) and bits 0..15 encode the error
// code (16 bits). System error codes (bit 15 set) use libgpg-error's portable
// numbering across Linux, macOS, BSD, and Windows.
// See libgpg-error's err-sources.h.in and err-codes.h.in.
const (
	gpgErrSourceShift = 24
	gpgErrSourceMask  = 0x7f
	gpgErrCodeMask    = 0xffff

	gpgErrSourceUnknown  = 0
	gpgErrSourceGPGAgent = 4
	gpgErrSourcePinentry = 5
	gpgErrSourceSCD      = 6
	gpgErrSourceAssuan   = 15
	gpgErrSourceTPM2d    = 16

	gpgErrBadPIN     = 87
	gpgErrCanceled   = 99
	gpgErrPINBlocked = 130
	gpgErrENOENT     = 32849 // GPG_ERR_SYSTEM_ERROR | ENOENT
	gpgErrENOTTY     = 32870 // GPG_ERR_SYSTEM_ERROR | ENOTTY ("Inappropriate ioctl for device")
)

// Decrypt will try to decrypt the given file.
func (g *GPG) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	timeout := timeoutFromContext(ctx)
	ctx, cancel := withTimeout(ctx, timeout)
	defer cancel()

	stdout, statusLines, cmdPath, cmdArgs, err := g.runDecrypt(ctx, ciphertext)
	if err != nil {
		if ctx.Err() == nil && isExitCode(err, 2) && verifyDecryptionStatus(statusLines, true) == nil {
			debug.Log("GPG decrypt exited with status 2 despite DECRYPTION_OKAY (likely multiple ECDH keys with throw-keyids); treating as success")

			return stdout, nil
		}

		debug.Log("GPG decrypt failed: %s %+v: %+v", cmdPath, cmdArgs, err)
		if timeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// GPG was killed because it did not finish within the deadline.
			// Most often that is a passphrase prompt nobody answered in time,
			// so point at the knob that governs the wait.
			err = fmt.Errorf("gpg decrypt did not finish within %s. If you need more time to enter your GPG passphrase, raise the timeout with `gopass config gpg.timeout <seconds>`, e.g. `gopass config gpg.timeout 600` for ten minutes, or set it to 0 to disable the deadline: %w", timeout, err)
		} else if hint := decryptErrorHint(statusLines); hint != "" {
			err = fmt.Errorf("%s: %w", hint, err)
		}

		return nil, err
	}

	if statusErr := verifyDecryptionStatus(statusLines, false); statusErr != nil {
		debug.Log("GPG decrypt exited 0 with invalid status (%s %+v): %s", cmdPath, cmdArgs, statusErr)

		return nil, fmt.Errorf("gpg decrypt rejected due to invalid decryption status: %w", statusErr)
	}

	return stdout, nil
}

func isExitCode(err error, code int) bool {
	var exitErr *exec.ExitError

	return errors.As(err, &exitErr) && exitErr.ExitCode() == code
}

const (
	decryptStateInit = iota
	decryptStateDecrypting
	decryptStateDecrypted
	decryptStateDone
)

// decryptionSucceeded inspects GPG --status-fd lines (with the "[GNUPG:] "
// prefix already stripped) and returns true only when GPG reported a complete,
// clean single-message decryption eligible for the GnuPG 2.4.4+ anonymous
// ECDH exit-status-2 recovery path.
func decryptionSucceeded(statusLines []string) bool {
	return verifyDecryptionStatus(statusLines, true) == nil
}

type decryptStatusState struct {
	state                    int
	allowExit2               bool
	sawGoodMDC               bool
	sawAEAD                  bool
	sawAnonEncTo             bool
	sawGPGExitGeneralFailure bool
}

func (s *decryptStatusState) step(line string, fields []string) error {
	switch fields[0] {
	case "ENC_TO":
		if len(fields) >= 2 && fields[1] == "0000000000000000" {
			s.sawAnonEncTo = true
		}
	case "BEGIN_DECRYPTION":
		if s.state != decryptStateInit {
			return fmt.Errorf("unexpected BEGIN_DECRYPTION")
		}
		s.state = decryptStateDecrypting
	case "DECRYPTION_INFO":
		return s.handleDecryptionInfo(fields)
	case "PLAINTEXT":
		if s.state != decryptStateDecrypting {
			return fmt.Errorf("unexpected PLAINTEXT outside decryption block")
		}
	case "DECRYPTION_OKAY":
		if s.state != decryptStateDecrypting {
			return fmt.Errorf("unexpected DECRYPTION_OKAY")
		}
		s.state = decryptStateDecrypted
	case "GOODMDC":
		if s.state != decryptStateDecrypting && s.state != decryptStateDecrypted {
			return fmt.Errorf("unexpected GOODMDC")
		}
		s.sawGoodMDC = true
	case "END_DECRYPTION":
		if s.state != decryptStateDecrypted {
			return fmt.Errorf("unexpected END_DECRYPTION")
		}
		s.state = decryptStateDone
	case "ERROR", "UNEXPECTED", "DECRYPTION_FAILED", "BADMDC", "NODATA",
		"BADSIG", "ERRSIG", "NO_PUBKEY", "REVKEYSIG", "EXPKEYSIG", "EXPSIG":
		return fmt.Errorf("rejected gpg status %s", fields[0])
	case "FAILURE":
		return s.handleFailure(line, fields)
	}

	return nil
}

func (s *decryptStatusState) handleDecryptionInfo(fields []string) error {
	if s.state != decryptStateDecrypting {
		return fmt.Errorf("unexpected DECRYPTION_INFO")
	}
	// DECRYPTION_INFO <mdc_method> <sym_algo> [<aead_algo>]
	if len(fields) >= 4 {
		if aeadAlgo, err := strconv.Atoi(fields[3]); err == nil && aeadAlgo > 0 {
			s.sawAEAD = true
		}
	}

	return nil
}

func (s *decryptStatusState) handleFailure(line string, fields []string) error {
	if s.allowExit2 && len(fields) == 3 && fields[1] == "gpg-exit" && fields[2] == "33554433" {
		s.sawGPGExitGeneralFailure = true

		return nil
	}

	return fmt.Errorf("rejected gpg FAILURE status: %s", line)
}

func (s *decryptStatusState) finish() error {
	if s.state != decryptStateDone {
		return fmt.Errorf("incomplete decryption lifecycle")
	}
	if !s.sawGoodMDC && !s.sawAEAD {
		return fmt.Errorf("missing GOODMDC or AEAD integrity confirmation")
	}
	if s.allowExit2 && (!s.sawAnonEncTo || !s.sawGPGExitGeneralFailure) {
		return fmt.Errorf("exit status 2 requires anonymous recipient and gpg-exit 33554433")
	}

	return nil
}

// verifyDecryptionStatus enforces a strict single-message state machine over
// GPG --status-fd lines (with "[GNUPG:] " stripped):
//   - Exactly one ordered BEGIN_DECRYPTION -> DECRYPTION_OKAY -> GOODMDC (or
//     AEAD DECRYPTION_INFO) -> END_DECRYPTION lifecycle.
//   - No PLAINTEXT outside an active decryption block.
//   - Immediate rejection on ERROR, UNEXPECTED, DECRYPTION_FAILED, BADMDC,
//     NODATA, BADSIG, ERRSIG, NO_PUBKEY, REVKEYSIG, EXPKEYSIG, EXPSIG, or
//     unexpected FAILURE lines.
//   - When allowExit2 is true (GPG exit code 2), recovery is restricted to
//     anonymous-recipient messages (ENC_TO 0000000000000000) with
//     FAILURE gpg-exit 33554433.
func verifyDecryptionStatus(statusLines []string, allowExit2 bool) error {
	s := decryptStatusState{
		state:      decryptStateInit,
		allowExit2: allowExit2,
	}

	for _, line := range statusLines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if err := s.step(line, fields); err != nil {
			return err
		}
	}

	return s.finish()
}

// decryptErrorHint inspects GPG --status-fd lines (with the "[GNUPG:] " prefix
// stripped) and returns a diagnostic hint identifying the libgpg-error source
// when it adds actionable context that GPG's human-readable stderr omits
// (for example, distinguishing a Pinentry GPG_TTY failure from a smartcard/SCD
// error when both report "Inappropriate ioctl for device").
func decryptErrorHint(statusLines []string) string {
	var (
		pinentryLaunched bool
		pinentryFlavor   string
		pinentryTTY      string
		hint             string
	)

	for _, line := range statusLines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}

		switch fields[0] {
		case "PINENTRY_LAUNCHED":
			pinentryLaunched = true
			pinentryFlavor = ""
			pinentryTTY = ""
			if len(fields) >= 3 && fields[2] != "-" {
				pinentryFlavor = fields[2]
			}
			if len(fields) >= 5 {
				pinentryTTY = fields[4]
			}
		case "ERROR", "FAILURE":
			if len(fields) < 3 {
				continue
			}
			location := fields[1]
			if fields[0] == "FAILURE" && location == "gpg-exit" {
				continue
			}
			rawCode, err := strconv.ParseUint(fields[2], 10, 32)
			if err != nil || rawCode == math.MaxUint32 {
				continue
			}

			source := (rawCode >> gpgErrSourceShift) & gpgErrSourceMask
			code := rawCode & gpgErrCodeMask

			// Symmetric decryption reports "ERROR get_passphrase 32870" with
			// source=0 even when pinentry failed with ENOTTY/ENOENT.
			if source == gpgErrSourceUnknown && location == "get_passphrase" && pinentryLaunched && (code == gpgErrENOTTY || code == gpgErrENOENT) {
				source = gpgErrSourcePinentry
			}

			if h := formatGPGErrorHint(source, code, pinentryLaunched, pinentryFlavor, pinentryTTY); h != "" {
				hint = h
			}
		}
	}

	return hint
}

func formatGPGErrorHint(source, code uint64, pinentryLaunched bool, pinentryFlavor, pinentryTTY string) string {
	if code == gpgErrCanceled {
		return ""
	}

	switch source {
	case gpgErrSourcePinentry:
		details := formatPinentryDetails(pinentryLaunched, pinentryFlavor, pinentryTTY)
		if details != "" {
			return fmt.Sprintf("gpg error source: Pinentry (%s); check GPG_TTY (e.g. 'export GPG_TTY=$(tty)') and your pinentry configuration", details)
		}

		return "gpg error source: Pinentry; check GPG_TTY (e.g. 'export GPG_TTY=$(tty)') and your pinentry configuration"
	case gpgErrSourceSCD:
		if code == gpgErrBadPIN || code == gpgErrPINBlocked {
			return "gpg error source: SCD (smartcard daemon)"
		}

		return "gpg error source: SCD (smartcard daemon); check that your smartcard/security key is inserted and accessible to scdaemon"
	case gpgErrSourceGPGAgent:
		if code == gpgErrENOTTY {
			return "gpg error source: GPG Agent; check GPG_TTY/pinentry or smartcard connection"
		}

		return "gpg error source: GPG Agent"
	case gpgErrSourceAssuan:
		return "gpg error source: Assuan"
	case gpgErrSourceTPM2d:
		return "gpg error source: TPM2d"
	default:
		return ""
	}
}

func formatPinentryDetails(launched bool, flavor, tty string) string {
	if !launched {
		return ""
	}

	var parts []string
	if flavor != "" {
		parts = append(parts, "flavor="+flavor)
	}
	if tty != "" {
		if tty == "-" {
			parts = append(parts, "tty=<unset>")
		} else {
			parts = append(parts, "tty="+tty)
		}
	}

	return strings.Join(parts, ", ")
}

// gpgStatusFilter splits GPG --status-fd 2 lines out of stderr so they can be
// inspected without cluttering the user's stderr, while forwarding all other
// stderr lines to dst. Line buffering is capped at maxStatusLineLen bytes to
// prevent unbounded memory growth on newline-free stderr streams.
type gpgStatusFilter struct {
	dst            io.Writer
	buf            bytes.Buffer
	status         []string
	longNonStatus  bool
	longStatusDrop bool
	statusOverflow bool
}

func (f *gpgStatusFilter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		idx := bytes.IndexByte(p, '\n')
		if idx < 0 {
			if err := f.writeFragment(p); err != nil {
				return n, err
			}

			break
		}
		if err := f.writeFragment(p[:idx+1]); err != nil {
			return n, err
		}
		if err := f.flushLine(); err != nil {
			return n, err
		}
		p = p[idx+1:]
	}

	return n, nil
}

func (f *gpgStatusFilter) writeFragment(chunk []byte) error {
	if f.longNonStatus {
		if f.dst != nil {
			_, err := f.dst.Write(chunk)

			return err
		}

		return nil
	}
	if f.longStatusDrop {
		return nil
	}

	if f.buf.Len()+len(chunk) <= maxStatusLineLen {
		_, _ = f.buf.Write(chunk)

		return nil
	}

	// Fill up to the prefix check / cap boundary.
	rem := maxStatusLineLen - f.buf.Len()
	if rem > 0 {
		if rem > len(chunk) {
			rem = len(chunk)
		}
		_, _ = f.buf.Write(chunk[:rem])
		chunk = chunk[rem:]
	}

	if bytes.HasPrefix(f.buf.Bytes(), []byte(gpgStatusPrefix)) {
		f.longStatusDrop = true

		return nil
	}

	f.longNonStatus = true
	if f.dst != nil {
		if _, err := f.dst.Write(f.buf.Bytes()); err != nil {
			f.buf.Reset()

			return err
		}
		f.buf.Reset()
		if len(chunk) > 0 {
			_, err := f.dst.Write(chunk)

			return err
		}
	} else {
		f.buf.Reset()
	}

	return nil
}

func (f *gpgStatusFilter) Flush() error {
	if f.buf.Len() == 0 && !f.longNonStatus && !f.longStatusDrop {
		return nil
	}

	return f.flushLine()
}

func (f *gpgStatusFilter) flushLine() error {
	defer func() {
		f.buf.Reset()
		f.longNonStatus = false
		f.longStatusDrop = false
	}()

	if f.longNonStatus {
		return nil
	}
	if f.buf.Len() == 0 {
		return nil
	}

	raw := f.buf.Bytes()
	line := strings.TrimRight(string(raw), "\r\n")
	if rest, ok := strings.CutPrefix(line, gpgStatusPrefix); ok {
		if len(f.status) >= maxStatusLines {
			if !f.statusOverflow {
				f.statusOverflow = true
				f.status = append(f.status, "ERROR status_overflow 1")
			}

			return nil
		}
		f.status = append(f.status, rest)

		return nil
	}

	if f.dst != nil {
		_, err := f.dst.Write(raw)

		return err
	}

	return nil
}
