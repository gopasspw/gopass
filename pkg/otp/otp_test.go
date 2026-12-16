package otp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	pw         string = "password"
	totpSecret string = "GJWTGMTNN5YWW2TNPJXWG2DHMIFA"
	totpURL    string = "otpauth://totp/example-otp.com?secret=2m32moqkjmzochgb&issuer=authenticator&digits=6"
)

func TestCalculate(t *testing.T) {
	t.Parallel()

	testCases := [][]byte{
		[]byte(totpSecret),
		fmt.Appendf(nil, "%s\ntotp: %s", pw, totpSecret),
		fmt.Appendf(nil, "%s\n---\ntotp: %s", pw, totpSecret),
		fmt.Appendf(nil, "%s\n%s", pw, totpURL),
		fmt.Appendf(nil, "%s\n---\n%s", pw, totpURL),
	}

	for _, tc := range testCases {
		t.Run(string(tc), func(t *testing.T) {
			t.Parallel()

			s, err := secparse.Parse(tc)
			require.NoError(t, err)
			otp, err := Calculate("test", s)
			require.NoError(t, err, string(tc))
			assert.NotNil(t, otp, string(tc))
		})
	}
}

func TestCalculateSpacedSecret(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		secret string
	}{
		{
			name:   "password fallback",
			secret: "GJWT GMTN N5YW W2TN PJXW G2DH MIFA",
		},
		{
			name:   "totp key",
			secret: "pw\ntotp: gjwt gmtn n5yw w2tn pjxw g2dh mifa",
		},
		{
			name:   "hotp key",
			secret: "pw\nhotp: GJWT GMTN N5YW W2TN PJXW G2DH MIFA",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, err := secparse.Parse([]byte(tc.secret))
			require.NoError(t, err)

			key, err := Calculate("test", s)
			require.NoError(t, err)
			assert.Equal(t, totpSecret, strings.ToUpper(key.Secret()))

			_, err = hotp.GenerateCode(key.Secret(), 1)
			require.NoError(t, err)
		})
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()

	td := t.TempDir()

	tf := filepath.Join(td, "qr.png")

	key, err := otp.NewKeyFromURL(totpURL)
	require.NoError(t, err)
	require.NoError(t, WriteQRFile(key, tf))

	if runtime.GOOS == "windows" {
		return
	}

	// An existing file must not keep a mode that lets others read the seed.
	require.NoError(t, os.Chmod(tf, 0o666))
	require.NoError(t, WriteQRFile(key, tf))

	fi, err := os.Stat(tf)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode())
}

func TestGetOTPURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		sec  gopass.Secret
		url  string
	}{
		{
			name: "url-only-in-body",
			sec:  secparse.MustParse(t, fmt.Sprintf("%s\n%s", pw, totpURL)),
			url:  totpURL,
		},
		{
			name: "url-and-other-text-in-body",
			sec:  secparse.MustParse(t, fmt.Sprintf("%s\n%s\nfoo bar\nbaz\n", pw, totpURL)),
			url:  totpURL,
		},
		{
			name: "url-in-kvp",
			sec:  secparse.MustParse(t, fmt.Sprintf("%s\notpauth: %s\nfoo bar\nbaz\n", pw, totpURL)),
			url:  totpURL,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.url, getOTPURL(tc.sec))
		})
	}
}

func TestCalculateErrorOmitsSeed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		secret string
		seed   string
	}{
		{
			name:   "password fallback",
			secret: "pass\x7fword%zz",
			seed:   "word%zz",
		},
		{
			name:   "totp key",
			secret: "pw\ntotp: GJWTGMTN\x7fN5YWW2TN",
			seed:   "GJWTGMTN",
		},
		{
			name:   "otpauth key",
			secret: "pw\notpauth: //totp/x?secret=GJWTGMTN\x7fN5YWW2TN",
			seed:   "GJWTGMTN",
		},
		{
			name:   "otpauth URL in totp key",
			secret: "pw\ntotp: otpauth://totp/x?secret=GJWTGMTN\x7fN5YWW2TN",
			seed:   "GJWTGMTN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, err := secparse.Parse([]byte(tc.secret))
			require.NoError(t, err)

			_, err = Calculate("test", s)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), tc.seed)
		})
	}
}

func TestOtpauthLabel(t *testing.T) {
	t.Parallel()

	for url, want := range map[string]string{
		totpURL:                    "totp/example-otp.com",
		"otpauth://totp/x":         "totp/x",
		"otpauth://":               "",
		"otpauth://totp/x?secret=": "totp/x",
	} {
		if got := otpauthLabel(url); got != want {
			t.Errorf("otpauthLabel(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestCheckScanned(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		qr      string
		wantErr bool
	}{
		{name: "url", qr: totpURL},
		{name: "line feed", qr: totpURL + "\nfoo: bar", wantErr: true},
		{name: "carriage return", qr: totpURL + "\rfoo: bar", wantErr: true},
		{name: "next line", qr: totpURL + "\u0085foo: bar", wantErr: true},
		{name: "no secret", qr: "otpauth://totp/example", wantErr: true},
		{name: "bad escape", qr: "otpauth://totp/%zz?secret=abc", wantErr: true},
		{name: "md5 algorithm", qr: "otpauth://totp/example?secret=JBSWY3DPEHPK3PXP&algorithm=MD5", wantErr: true},
		{name: "zero period", qr: "otpauth://totp/example?secret=JBSWY3DPEHPK3PXP&period=0", wantErr: true},
		{name: "invalid digits", qr: "otpauth://totp/example?secret=JBSWY3DPEHPK3PXP&digits=12", wantErr: true},
		{name: "invalid base32", qr: "otpauth://totp/example?secret=!!!NOTBASE32!!!", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkScanned(tc.qr)
			if (err != nil) != tc.wantErr {
				t.Errorf("checkScanned(%q) = %v, want error %t", tc.qr, err, tc.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, ErrURL)
			}
		})
	}
}
