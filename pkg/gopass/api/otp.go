package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/otp"
	pquernaotp "github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
)

const maxOTPPeriodSeconds = 86400

// OTPCode represents a computed TOTP or HOTP one-time password and its display
// metadata. It intentionally never exposes raw OTP seeds or otpauth URIs.
type OTPCode struct {
	Code      string     `json:"code"`
	Type      string     `json:"type"`
	Issuer    string     `json:"issuer,omitempty"`
	Label     string     `json:"label,omitempty"`
	Digits    int        `json:"digits"`
	Period    int        `json:"period,omitempty"`
	Remaining int        `json:"remaining,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Counter   uint64     `json:"counter,omitempty"`
}

// SafeStr returns a redacted summary omitting the OTP code value so it can be
// safely passed to debug logging.
func (o OTPCode) SafeStr() string {
	return fmt.Sprintf("OTPCode{type:%q, digits:%d, period:%d, counter:%d}", o.Type, o.Digits, o.Period, o.Counter)
}

// OTPCode decrypts the named secret, parses its OTP configuration via pkg/otp,
// and computes the current TOTP or HOTP code.
//
// For HOTP secrets on writable mounts, the counter is atomically incremented
// and persisted to the store; on read-only mounts, the code for the current
// counter is returned without mutating the store.
//
// Neither OTP seeds nor otpauth:// URIs are ever logged or returned in errors.
func (g *Gopass) OTPCode(ctx context.Context, name string) (*OTPCode, error) {
	if err := store.ValidateSecretName(name); err != nil {
		return nil, err //nolint:wrapcheck
	}

	g.mu.RLock()
	if g.rs == nil {
		g.mu.RUnlock()

		return nil, ErrNotInitialized
	}

	dctx := g.decorateContext(ctx)
	sec, err := g.rs.Get(dctx, name)
	if err != nil {
		g.mu.RUnlock()

		return nil, err //nolint:wrapcheck
	}

	key, err := otp.Calculate(name, sec)
	if err != nil {
		g.mu.RUnlock()

		return nil, fmt.Errorf("failed to parse OTP configuration for %q: %w", name, sanitizeOTPError(err))
	}

	if key.Type() == "totp" {
		g.mu.RUnlock()

		return computeTOTP(name, key, time.Now().UTC())
	}

	if key.Type() != "hotp" {
		g.mu.RUnlock()

		return nil, fmt.Errorf("unsupported OTP type for %q", name)
	}

	// HOTP may persist an incremented counter. Release the read lock and
	// re-read under an exclusive write lock so concurrent HOTP callers never
	// reuse the same counter value or race on store writes.
	g.mu.RUnlock()

	return g.computeAndAdvanceHOTP(ctx, name)
}

func (g *Gopass) computeAndAdvanceHOTP(ctx context.Context, name string) (*OTPCode, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	dctx := g.decorateContext(ctx)
	// Do not follow gopass:// references when reading for counter update so we
	// never flatten references on write-back.
	readCtx := ctxutil.WithFollowRef(dctx, false)
	sec, err := g.rs.Get(readCtx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	key, err := otp.Calculate(name, sec)
	if err != nil {
		return nil, fmt.Errorf("failed to parse OTP configuration for %q: %w", name, sanitizeOTPError(err))
	}
	if key.Type() != "hotp" {
		return computeTOTP(name, key, time.Now().UTC())
	}

	counter := parseHOTPCounter(sec, key)
	code, err := hotp.GenerateCodeCustom(key.Secret(), counter, hotp.ValidateOpts{
		Digits:    key.Digits(),
		Algorithm: key.Algorithm(),
		Encoder:   key.Encoder(),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to compute HOTP code for %q: %w", name, sanitizeOTPError(err))
	}

	mp := g.rs.MountPoint(name)
	if !config.UserOrStoreBool(config.WithMount(dctx, mp), "core.readonly") {
		nextCounter := counter + 1
		if err := sec.Set("counter", strconv.FormatUint(nextCounter, 10)); err != nil {
			debug.Log("failed to update HOTP counter in memory for %q: %s", name, err)
		} else {
			writeCtx := ctxutil.WithCommitMessage(dctx, "Increment HOTP counter")
			if err := g.rs.Set(writeCtx, name, sec); err != nil {
				return nil, fmt.Errorf("failed to persist HOTP counter for %q: %w", name, err)
			}
		}
	}

	return &OTPCode{
		Code:    code,
		Type:    "hotp",
		Issuer:  key.Issuer(),
		Label:   key.AccountName(),
		Digits:  key.Digits().Length(),
		Counter: counter,
	}, nil
}

func computeTOTP(name string, key *pquernaotp.Key, now time.Time) (*OTPCode, error) {
	periodU64 := key.Period()
	if periodU64 < 1 || periodU64 > maxOTPPeriodSeconds {
		return nil, fmt.Errorf("invalid OTP period for %q (must be between 1 and %d seconds)", name, maxOTPPeriodSeconds)
	}
	period := int(periodU64)

	code, err := totp.GenerateCodeCustom(key.Secret(), now, totp.ValidateOpts{
		Period:    uint(periodU64),
		Skew:      1,
		Digits:    key.Digits(),
		Algorithm: key.Algorithm(),
		Encoder:   key.Encoder(),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to compute TOTP code for %q: %w", name, sanitizeOTPError(err))
	}

	periodDur := time.Duration(period) * time.Second
	expiresAt := now.Add(periodDur).Truncate(periodDur).UTC()
	remaining := int(expiresAt.Sub(now).Seconds())
	if remaining < 1 {
		remaining = 1
	}
	if remaining > period {
		remaining = period
	}

	return &OTPCode{
		Code:      code,
		Type:      "totp",
		Issuer:    key.Issuer(),
		Label:     key.AccountName(),
		Digits:    key.Digits().Length(),
		Period:    period,
		Remaining: remaining,
		ExpiresAt: &expiresAt,
	}, nil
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

// sanitizeOTPError guarantees no *url.Error (which can embed raw otpauth://
// query strings containing the OTP seed) ever escapes OTPCode.
func sanitizeOTPError(err error) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return otp.ErrURL
	}

	return err
}
