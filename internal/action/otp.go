package action

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/clipboard"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/otp"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/mattn/go-tty"
	pquernaotp "github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
	"github.com/urfave/cli/v3"
)

const maxOTPPeriod = 86400

var ttyOpen = tty.Open

// OTP implements OTP token handling for TOTP and HOTP.
func (s *otpHandler) OTP(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	name := cmd.Args().First()
	if name == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s otp <NAME>", s.Name)
	}

	qrf := cmd.String("qr")
	clip := config.UserBool(ctx, "otp.onlyclip")
	if outputFlagIsSet(cmd, "clip") {
		clip = outputFlagBool(cmd, "clip")
	}
	alsoClip := config.UserBool(ctx, "otp.autoclip")
	if outputFlagIsSet(cmd, "alsoclip") {
		alsoClip = outputFlagBool(cmd, "alsoclip")
	}
	chained := cmd.Bool("chained")
	pw := outputFlagBool(cmd, "password")
	snip := cmd.Bool("snip")

	if snip {
		qr, err := otp.ParseScreen(ctx)
		if err != nil || len(qr) == 0 {
			return err
		}

		choice, err := termio.AskForBool(ctx, "(Over)writing otpauth URL in key 'otpauth'?", true)
		if err != nil || !choice {
			return err
		}
		err = s.insertYAMLFn(ctxutil.WithForce(ctxutil.WithInteractive(ctx, false), true), name, "otpauth", []byte(qr), nil)
		if err != nil {
			return err
		}

		out.Print(ctx, "Value written, carrying on to display OTP value from it.")
	}

	return s.otp(ctx, name, qrf, clip, pw, true, chained, alsoClip)
}

func tickingBar(ctx context.Context, expiresAt time.Time, bar *termio.ProgressBar) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for tt := range ticker.C {
		select {
		case <-ctx.Done():
			return // returning not to leak the goroutine.
		default:
			// we don't want to block if not cancelled.
		}
		if tt.After(expiresAt) {
			return
		}
		bar.Inc()
	}
}

func waitForKeyPress(ctx context.Context, cancel context.CancelFunc) (func(), func()) {
	tty1, err := ttyOpen()
	if err != nil {
		out.Errorf(ctx, "Unexpected error opening tty: %v", err)
		cancel()

		return func() {}, func() {}
	}

	return func() {
			for {
				select {
				case <-ctx.Done():
					return // returning not to leak the goroutine.
				default:
				}

				r, err := tty1.ReadRune()
				if err != nil {
					out.Errorf(ctx, "Unexpected error opening tty: %v", err)
				}

				if r == 'q' || r == 'x' || err != nil {
					cancel()

					return
				}
			}
		}, func() {
			_ = tty1.Close()
		}
}

func (s *otpHandler) saveCounter(ctx context.Context, name string, counter uint64) error {
	sec, err := s.getForUpdate(ctx, name)
	if err != nil {
		return err
	}

	if err := sec.Set("counter", strconv.FormatUint(counter, 10)); err != nil {
		return err //nolint:wrapcheck
	}

	return s.Store.Set(ctx, name, sec) //nolint:wrapcheck
}

func parseHOTPCounter(sec gopass.Secret, key *pquernaotp.Key) uint64 {
	if sv, found := sec.Get("counter"); found && sv != "" {
		if iv, err := strconv.ParseUint(sv, 10, 64); err == nil && iv > 0 {
			return iv
		}
	}

	if u, err := url.Parse(key.URL()); err == nil {
		if raw := u.Query().Get("counter"); raw != "" {
			if iv, err := strconv.ParseUint(raw, 10, 64); err == nil && iv > 0 {
				return iv
			}
		}
	}

	return 1
}

// nolint: cyclop
func (s *otpHandler) otp(ctx context.Context, name, qrf string, clip, pw, recurse, chained, alsoClip bool) error {
	sec, err := s.Store.Get(ctx, name)
	if err != nil {
		return s.otpHandleError(ctx, name, qrf, clip, pw, recurse, chained, alsoClip, err)
	}

	outerCtx := ctx
	ctx = config.WithMount(ctx, s.Store.MountPoint(name))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	skip := ctxutil.IsHidden(ctx) || pw || qrf != "" || !ctxutil.IsTerminal(ctx) || !ctxutil.IsInteractive(ctx) || clip
	// HOTP codes are counter based and do not expire. Waiting for the next one
	// would only advance (and persist) the counter without the user asking.
	if two, err := otp.Calculate(name, sec); err == nil && two.Type() == "hotp" {
		skip = true
	}
	if !skip {
		// let us monitor key presses for cancellation:.
		runFn, cleanupFn := waitForKeyPress(ctx, cancel)
		go runFn()
		defer cleanupFn()
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		two, err := otp.Calculate(name, sec)
		if err != nil {
			return exit.Error(exit.Unknown, err, "No OTP entry found for %s: %s", name, err)
		}

		var token string
		var periodSec int64
		switch two.Type() {
		case "totp":
			p := two.Period()
			if p < 1 || p > maxOTPPeriod {
				return exit.Error(exit.Unknown, nil, "Invalid OTP period %d for %s (must be between 1 and %d seconds)", p, out.Untrusted(name), maxOTPPeriod)
			}
			periodSec = int64(p)
			token, err = totp.GenerateCodeCustom(two.Secret(), time.Now(), totp.ValidateOpts{
				Period:    uint(p),
				Skew:      1,
				Digits:    two.Digits(),
				Algorithm: two.Algorithm(),
				Encoder:   two.Encoder(),
			})
			if err != nil {
				return exit.Error(exit.Unknown, err, "Failed to compute OTP token for %s: %s", out.Untrusted(name), err)
			}
		case "hotp":
			counter := parseHOTPCounter(sec, two)
			token, err = hotp.GenerateCodeCustom(two.Secret(), counter, hotp.ValidateOpts{
				Digits:    two.Digits(),
				Algorithm: two.Algorithm(),
				Encoder:   two.Encoder(),
			})
			if err != nil {
				return exit.Error(exit.Unknown, err, "Failed to compute OTP token for %s: %s", out.Untrusted(name), err)
			}
			counter++
			// using outerCtx here because we want to save the counter even if the user cancels.
			if err := s.saveCounter(outerCtx, name, counter); err != nil {
				out.Errorf(outerCtx, "Failed to persist counter value: %s", err)
			}
			debug.Log("Saved counter as %d", counter)
		}

		var expiresAt time.Time
		var bar *termio.ProgressBar
		if periodSec > 0 {
			periodDur := time.Duration(periodSec) * time.Second
			now := time.Now()
			expiresAt = now.Add(periodDur).Truncate(periodDur)
			secondsLeft := int(time.Until(expiresAt).Seconds())
			if secondsLeft < 1 {
				secondsLeft = 1
			}
			bar = termio.NewProgressBar(int64(secondsLeft))
			bar.Hidden = skip
		}

		debug.Log("OTP period: %ds", periodSec)

		if chained {
			token = fmt.Sprintf("%s%s", sec.Password(), token)
		}
		if clip || alsoClip {
			if err := clipboard.CopyTo(ctx, fmt.Sprintf("token for %s", name), []byte(token), config.AsInt(s.cfg.GetUser("core.cliptimeout"))); err != nil {
				return exit.Error(exit.IO, err, "failed to copy to clipboard: %s", err)
			}
			if clip {
				return nil
			}
		}

		out.Printf(ctx, "%s", out.Secret(token))

		// In "QR-Code" mode just create the image file and then exit.
		if qrf != "" {
			return otp.WriteQRFile(two, qrf)
		}

		// If we are in "password mode", not interacting with a terminal or Stdout is attached to a pipe,
		// we are done.
		if skip || bar == nil {
			return nil
		}

		// if not then we want to print a progress bar with the expiry time.
		out.Warning(ctx, "([q] to stop. -o flag to avoid.) This OTP password still lasts for:")

		if bar.Hidden {
			cancel()
		} else {
			bar.Set(0)
			go tickingBar(ctx, expiresAt, bar)
		}

		// let us wait until next OTP code:.
		for {
			select {
			case <-ctx.Done():
				bar.Done()
				cancel()

				return nil
			default:
				time.Sleep(time.Millisecond * 500)
			}
			if time.Now().After(expiresAt) {
				bar.Done()

				break
			}
		}
	}
}

func (s *otpHandler) otpHandleError(ctx context.Context, name, qrf string, clip, pw, recurse, chained, alsoClip bool, err error) error {
	if !errors.Is(err, store.ErrNotFound) || !recurse || !ctxutil.IsTerminal(ctx) {
		return exit.Error(exit.Unknown, err, "failed to retrieve secret %q: %s", name, err)
	}

	out.Warningf(ctx, "Entry %q not found. Starting search...", out.Untrusted(name))
	cb := func(ctx context.Context, cmd *cli.Command, name string, recurse bool) error {
		return s.otp(ctx, name, qrf, clip, pw, false, chained, alsoClip)
	}
	if err := s.findFn(ctx, nil, name, cb, false); err != nil {
		return exit.Error(exit.NotFound, err, "%s", err)
	}

	return nil
}
