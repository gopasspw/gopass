package otp

import (
	"testing"
	"time"

	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
)

// FuzzCalculate verifies that OTP URI and secret parsing never panics, enforces
// digit and period bounds on accepted keys, and never leaks raw seeds in errors.
func FuzzCalculate(f *testing.F) {
	f.Add("otpauth://totp/Example:alice@google.com?secret=JBSWY3DPEHPK3PXP&issuer=Example")
	f.Add("otpauth://hotp/Example:alice?secret=JBSWY3DPEHPK3PXP&counter=1")
	f.Add("//totp/Example:alice?secret=JBSWY3DPEHPK3PXP&digits=8&period=60")
	f.Add("JBSWY3DPEHPK3PXP")
	f.Add("otpauth://totp/a?secret=JBSWY3DPEHPK3PXP&digits=18446744073709551615")
	f.Add("otpauth://totp/a?secret=JBSWY3DPEHPK3PXP&digits=0&period=0")
	f.Add("otpauth://totp/a?secret=JBSWY3DPEHPK3PXP&period=999999999")
	f.Add("http://evil.example/totp?secret=JBSWY3DPEHPK3PXP")
	f.Add("otpauth://totp/\x00bad?secret=CANARYSECRETSEED")
	f.Add("")

	f.Fuzz(func(t *testing.T, raw string) {
		checkKey := func(sec gopass.Secret) {
			key, err := Calculate("test", sec)
			if err != nil {
				assert.Nil(t, key)

				return
			}
			if key == nil {
				return
			}

			digits := int(key.Digits())
			assert.GreaterOrEqual(t, digits, minOTPDigits)
			assert.LessOrEqual(t, digits, maxOTPDigits)

			switch key.Type() {
			case "totp":
				assert.GreaterOrEqual(t, key.Period(), uint64(minOTPPeriod))
				assert.LessOrEqual(t, key.Period(), uint64(maxOTPPeriod))
				_, _ = totp.GenerateCodeCustom(key.Secret(), time.Unix(1700000000, 0), totp.ValidateOpts{
					Period:    uint(key.Period()),
					Digits:    key.Digits(),
					Algorithm: key.Algorithm(),
				})
			case "hotp":
				_, _ = hotp.GenerateCodeCustom(key.Secret(), 1, hotp.ValidateOpts{
					Digits:    key.Digits(),
					Algorithm: key.Algorithm(),
				})
			}
		}

		// 1. Password fallback path.
		s1 := secrets.New()
		s1.SetPassword(raw)
		checkKey(s1)

		// 2. otpauth KV path.
		s2 := secrets.New()
		_ = s2.Set("otpauth", raw)
		checkKey(s2)

		// 3. totp / hotp KV paths.
		s3 := secrets.New()
		_ = s3.Set("totp", raw)
		checkKey(s3)

		s4 := secrets.New()
		_ = s4.Set("hotp", raw)
		checkKey(s4)

		// 4. Error redaction invariant: a malformed URL containing a unique seed
		// canary must never echo that canary in the returned error string.
		const canary = "CANARYSEEDJBSWY3DPEHPK3PXP"
		s5 := secrets.New()
		_ = s5.Set("otpauth", raw+"?secret="+canary)
		if _, err := Calculate("test", s5); err != nil {
			assert.NotContains(t, err.Error(), canary)
		}
	})
}
