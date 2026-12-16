package updater

import (
	"runtime"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// To update see README.md.
var testSignature = []byte(`
-----BEGIN PGP SIGNATURE-----

iQGzBAABCgAdFiEE7Tt9z6mw3TnwoHhUKIPSk2aqDz4FAmsD/c8ACgkQKIPSk2aq
Dz73VAv+MOj96+q4a8y6e9AGagZO955mrBoaXwi1Qff4akc52BxF8iD/KWkYoFGt
EXxuA5pDwCJ6seQOBe+7405b2H0ChCyl1GURdT2KuGf/B0YvuskslM3Y7gQ943bV
fBcLeLPH+uLYQTPuY9tZwnRspYEjb/HuYvcaGyHWr2FLCJppy6Z6xg6XA3MAK4HX
3mP6WRY2/3uX/etT+zH/yfxYwkKwTC5nKgZCGlyXOXzYBiNUdDU9w4PWDLPRth20
d2XTSJnlCfyO8Lx/EEFS4DPFtqSvAqjBcbITTMzqSoqkFnmdYVKbjYdViQoBwfBp
knOHxAyJaPk/+Q3Do+HhRdHtXfEgPCtRSdHGn7wcCXhuMUwwBzRf+B+ADsh8Rt6A
AbREsfrLiU8FU6eCNVJ3XxXvbSTWEGrYvXb6tLG1KgNHA/slN75JQSMVURAOUtg6
c5Hq2ZaJT9Otq5LTTxu/qYbpk6+1RSvCtGIhVznYu2uJGsaqdxKty/wne0EZYpW6
HQD1IuC5
=TkFY
-----END PGP SIGNATURE-----

`)

var testData = []byte(`gopass-sign-test
`)

func TestGPGVerify(t *testing.T) {
	t.Parallel()

	ok, err := gpgVerify(testData, testSignature)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestArchiveName(t *testing.T) {
	t.Parallel()

	ext := "tar.gz"
	if runtime.GOOS == "windows" {
		ext = "zip"
	}

	for _, tc := range []struct {
		version string
		want    string
	}{
		{version: "1.15.0", want: "gopass-1.15.0-" + runtime.GOOS + "-" + runtime.GOARCH + "." + ext},
		{version: "1.16.0-rc.1", want: "gopass-1.16.0-rc.1-" + runtime.GOOS + "-" + runtime.GOARCH + "." + ext},
	} {
		assert.Equal(t, tc.want, archiveName(semver.MustParse(tc.version)), "archiveName(%s)", tc.version)
	}
}

func TestChecksumsOfAnotherRelease(t *testing.T) {
	t.Parallel()

	want := make([]byte, 32)
	want[0], want[1] = 0x00, 0xff
	sums := []byte("00ff" + "000000000000000000000000000000000000000000000000000000000000  " + archiveName(semver.MustParse("1.15.0")) + "\n")

	got, err := findHashForFile(sums, archiveName(semver.MustParse("1.15.0")))
	require.NoError(t, err)
	assert.Equal(t, want, got)

	_, err = findHashForFile(sums, archiveName(semver.MustParse("1.16.0")))
	require.Error(t, err)
}
