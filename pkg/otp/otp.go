// Package otp provides functions to handle OTP secrets.
// It can parse OTP secrets from various formats and generate QR codes for them.
package otp

import (
	"bytes"
	"encoding/base32"
	"errors"
	"fmt"
	"image/png"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/pquerna/otp"
)

const (
	minOTPDigits = 4
	maxOTPDigits = 10
	minOTPPeriod = 1
	maxOTPPeriod = 86400
)

// Calculate will compute an OTP code from a given secret.
// It will look for a field named "otpauth" or "totp" or "hotp".
// If none is found it will fall back to the password.
//
//nolint:ireturn
func Calculate(name string, sec gopass.Secret) (*otp.Key, error) {
	otpURL := getOTPURL(sec)

	if otpURL != "" {
		debug.Log("found otpauth url: %s", out.Secret(otpURL))

		return newKeyFromURL(otpURL)
	}

	// check KV entry and fall back to password if we don't have one

	// TOTP
	if secKey, found := sec.Get("totp"); found {
		return parseOTP("totp", secKey)
	}

	// HOTP
	if secKey, found := sec.Get("hotp"); found {
		return parseOTP("hotp", secKey)
	}

	debug.Log("no totp secret found, falling back to password")

	return parseOTP("totp", sec.Password())
}

func getOTPURL(sec gopass.Secret) string {
	// check if we have a key-value entry
	if url, found := sec.Get("otpauth"); found {
		if strings.HasPrefix(url, "//") {
			url = "otpauth:" + url
		}

		return url
	}

	// if there is no KV entry check the body
	for line := range strings.SplitSeq(sec.Body(), "\n") {
		if strings.HasPrefix(line, "otpauth://") {
			return line
		}
	}

	return ""
}

func parseOTP(typ string, secKey string) (*otp.Key, error) {
	if strings.HasPrefix(secKey, "otpauth://") {
		debug.Log("parsing otpauth:// URL %q", out.Secret(secKey))

		k, err := newKeyFromURL(secKey)
		if err != nil {
			return nil, fmt.Errorf("failed to parse otpauth URL: %w", err)
		}

		return k, nil
	}

	debug.Log("assembling otpauth URL from secret only (%q), using defaults", out.Secret(secKey))

	// Sites often show the secret in groups, e.g. "jbsw y3dp ehpk 3pxp".
	// Spaces are not valid base32, so drop them.
	secKey = strings.Join(strings.Fields(secKey), "")

	// otpauth://totp/Example:alice@google.com?secret=JBSWY3DPEHPK3PXP&issuer=Example
	key, err := newKeyFromURL(fmt.Sprintf("otpauth://%s/new?secret=%s&issuer=gopass", typ, url.QueryEscape(secKey)))
	if err != nil {
		debug.Log("failed to parse OTP: %s", out.Secret(secKey))

		return nil, fmt.Errorf("invalid OTP secret: %w", err)
	}

	return key, nil
}

// newKeyFromURL parses and validates an otpauth URL. The URL holds the OTP seed
// and a url.Error quotes it, so a URL parse failure yields ErrURL instead.
func newKeyFromURL(otpURL string) (*otp.Key, error) {
	trimmed := strings.TrimSpace(otpURL)

	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, ErrURL
	}

	if err := validateOTPURL(u); err != nil {
		return nil, err
	}

	key, err := otp.NewKeyFromURL(trimmed)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return nil, ErrURL
		}

		return nil, fmt.Errorf("invalid otpauth URL: %w", err)
	}

	if err := validateOTPKey(key); err != nil {
		return nil, err
	}

	return key, nil
}

func validateOTPURL(u *url.URL) error {
	if u.Scheme != "otpauth" {
		return fmt.Errorf("%w: invalid scheme", ErrURL)
	}
	if u.Host != "totp" && u.Host != "hotp" {
		return fmt.Errorf("%w: unsupported OTP type", ErrURL)
	}

	q := u.Query()
	sec := strings.TrimSpace(q.Get("secret"))
	if sec == "" {
		return fmt.Errorf("%w: missing OTP secret", ErrURL)
	}
	upper := strings.ToUpper(sec)
	if n := len(upper) % 8; n != 0 {
		upper += strings.Repeat("=", 8-n)
	}
	decoded, err := base32.StdEncoding.DecodeString(upper)
	if err != nil || len(decoded) == 0 {
		return fmt.Errorf("%w: invalid OTP secret encoding", ErrURL)
	}

	if rawDigits := q.Get("digits"); rawDigits != "" {
		d, err := strconv.ParseUint(rawDigits, 10, 64)
		if err != nil || d < minOTPDigits || d > maxOTPDigits {
			return fmt.Errorf("%w: invalid OTP digits: must be between %d and %d", ErrURL, minOTPDigits, maxOTPDigits)
		}
	}

	if rawPeriod := q.Get("period"); rawPeriod != "" {
		p, err := strconv.ParseUint(rawPeriod, 10, 64)
		if err != nil || p < minOTPPeriod || p > maxOTPPeriod {
			return fmt.Errorf("%w: invalid OTP period: must be between %d and %d", ErrURL, minOTPPeriod, maxOTPPeriod)
		}
	}

	if rawAlg := q.Get("algorithm"); rawAlg != "" {
		switch strings.ToLower(rawAlg) {
		case "sha1", "sha256", "sha512":
		default:
			return fmt.Errorf("%w: unsupported OTP algorithm", ErrURL)
		}
	}

	return nil
}

func validateOTPKey(key *otp.Key) error {
	if key.Type() != "totp" && key.Type() != "hotp" {
		return fmt.Errorf("unsupported OTP type")
	}
	if d := key.Digits(); d < minOTPDigits || d > maxOTPDigits {
		return fmt.Errorf("invalid OTP digits: must be between %d and %d", minOTPDigits, maxOTPDigits)
	}
	if p := key.Period(); p < minOTPPeriod || p > maxOTPPeriod {
		return fmt.Errorf("invalid OTP period: must be between %d and %d", minOTPPeriod, maxOTPPeriod)
	}
	if key.Algorithm() == otp.AlgorithmMD5 {
		return fmt.Errorf("unsupported OTP algorithm")
	}

	return nil
}

// checkScanned rejects a scanned text that is not a single-line otpauth URL.
// The text becomes the value of one key of a secret, where a line break
// would start a new key.
func checkScanned(qr string) error {
	if strings.ContainsFunc(qr, unicode.IsControl) {
		return fmt.Errorf("%w: contains control characters", ErrURL)
	}

	_, err := newKeyFromURL(qr)

	return err
}

// otpauthLabel returns the label of an otpauth:// URL, without the parameters
// that hold the secret.
func otpauthLabel(url string) string {
	label, _, _ := strings.Cut(strings.TrimPrefix(url, "otpauth://"), "?")

	return label
}

// WriteQRFile writes the given OTP key as a QR image to disk.
func WriteQRFile(key *otp.Key, file string) error {
	// Convert TOTP key into a QR code encoded as a PNG image.
	var buf bytes.Buffer
	img, err := key.Image(200, 200)
	if err != nil {
		return fmt.Errorf("failed to encode qr code: %w", err)
	}

	if err := png.Encode(&buf, img); err != nil {
		return fmt.Errorf("failed to encode as png: %w", err)
	}

	if err := fsutil.WritePrivateFile(file, buf.Bytes()); err != nil {
		return fmt.Errorf("failed to write QR code: %w", err)
	}

	return nil
}

var (
	// ErrOathOTP is returned when the secret is not a valid OATH secret.
	ErrOathOTP = fmt.Errorf("QR codes can only be generated for OATH OTPs")
	// ErrURL is returned when an otpauth URL can not be parsed.
	ErrURL = fmt.Errorf("malformed otpauth URL")
	// ErrType is returned when the secret is not a valid OTP type.
	ErrType = fmt.Errorf("type assertion failed")
)
