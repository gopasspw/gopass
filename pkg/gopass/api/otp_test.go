package api

import (
	"testing"

	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/pquerna/otp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseHOTPCounterZero(t *testing.T) {
	const secret = "JBSWY3DPEHPK3PXP"

	// RFC 4226 counters start at 0, so an explicit 0 must not be read as
	// "unset" (the CLI path in internal/action already honours it).
	fromURL := secrets.NewAKV()
	key, err := otp.NewKeyFromURL("otpauth://hotp/foo?secret=" + secret + "&counter=0")
	require.NoError(t, err)
	assert.Equal(t, uint64(0), parseHOTPCounter(fromURL, key))

	fromField := secrets.NewAKV()
	require.NoError(t, fromField.Set("counter", "0"))
	key, err = otp.NewKeyFromURL("otpauth://hotp/foo?secret=" + secret + "&counter=42")
	require.NoError(t, err)
	assert.Equal(t, uint64(0), parseHOTPCounter(fromField, key))
}
