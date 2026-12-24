package tpl

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/hashsum"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMd5sum(t *testing.T) {
	result, err := md5sum()("test")
	require.NoError(t, err)
	assert.Equal(t, hashsum.MD5Hex("test"), result)
}

func TestSha1sum(t *testing.T) {
	result, err := sha1sum()("test")
	require.NoError(t, err)
	assert.Equal(t, hashsum.SHA1Hex("test"), result)
}

func TestSha256sum(t *testing.T) {
	result, err := sha256sum()("test")
	require.NoError(t, err)
	assert.Equal(t, hashsum.SHA256Hex("test"), result)
}

func TestSha512sum(t *testing.T) {
	result, err := sha512sum()("test")
	require.NoError(t, err)
	assert.Equal(t, hashsum.SHA512Hex("test"), result)
}

func TestBlake3sum(t *testing.T) {
	result, err := blake3sum()("test")
	require.NoError(t, err)
	assert.Equal(t, hashsum.Blake3Hex("test"), result)
}

func TestMd5cryptFunc(t *testing.T) {
	result, err := md5cryptFunc()("salt", "password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{MD5-CRYPT}"), result)
}

func TestSshaFunc(t *testing.T) {
	result, err := sshaFunc()("salt", "password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{SSHA}"), result)
}

func TestSsha256Func(t *testing.T) {
	result, err := ssha256Func()("salt", "password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{SSHA256}"), result)
}

func TestSsha512Func(t *testing.T) {
	result, err := ssha512Func()("salt", "password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{SSHA512}"), result)
}

func TestArgon2iFunc(t *testing.T) {
	result, err := argon2iFunc()("salt", "password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{ARGON2I}$argon2i$"), result)
}

func TestArgon2idFunc(t *testing.T) {
	result, err := argon2idFunc()("salt", "password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{ARGON2ID}$argon2id$"), result)
}

func TestBcryptFunc(t *testing.T) {
	result, err := bcryptFunc()("password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result, "{BLF-CRYPT}$2a$"))
}

func TestRoundDuration(t *testing.T) {
	assert.Equal(t, "1h", roundDuration(time.Hour))
	assert.Equal(t, "1m", roundDuration(time.Minute))
	assert.Equal(t, "1s", roundDuration(time.Second))
	assert.Equal(t, "1d", roundDuration(time.Hour*24))
	assert.Equal(t, "1mo", roundDuration(time.Hour*24*30))
	assert.Equal(t, "1y", roundDuration(time.Hour*24*365))
	assert.Equal(t, "0s", roundDuration(-time.Hour))
	assert.Equal(t, "0s", roundDuration("-5m"))
}

func TestDate(t *testing.T) {
	ts := time.Date(2023, 10, 1, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, "2023-10-01", date(ts))
}

func TestTruncate(t *testing.T) {
	for _, tc := range []struct {
		length int
		input  string
		want   string
	}{
		{8, "hello world", "hello wo..."},
		{8, "hello", "hello"},
		{0, "hello", "..."},
		{1, "hello", "h..."},
		{2, "hello", "he..."},
		{3, "hello", "hel..."},
		{4, "hello", "hell..."},
		{3, "hel", "hel..."},
		{2, "hel", "he..."},
		{1, "é", "..."},
		{2, "né", "n..."},
		{3, "né", "né..."},
		{4, "日本語", "日..."}, //nolint:gosmopolitan // needs multi-byte characters
	} {
		got, err := truncate(tc.length, tc.input)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}

	_, err := truncate(-1, "hello")
	require.Error(t, err)
}

func TestHashFuncsMissingArgs(t *testing.T) {
	t.Parallel()

	for name, fn := range map[string]func(...string) (string, error){
		"md5sum":    md5sum(),
		"sha1sum":   sha1sum(),
		"sha256sum": sha256sum(),
		"sha512sum": sha512sum(),
		"blake3":    blake3sum(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := fn()
			require.Error(t, err)
		})
	}
}

func TestSaltLenDoesNotLogSecret(t *testing.T) {
	if os.Getenv("GOPASS_TEST_SALTLEN_HELPER") == "1" {
		_, _ = sshaFunc()("bad-salt-len", "TOPSECRET_PASSWORD_12345")

		return
	}

	logFile := filepath.Join(t.TempDir(), "debug.log")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSaltLenDoesNotLogSecret$")
	cmd.Env = append(os.Environ(),
		"GOPASS_TEST_SALTLEN_HELPER=1",
		"GOPASS_DEBUG_LOG="+logFile,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	data, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.Contains(t, string(data), "bad-salt-len")
	assert.NotContains(t, string(data), "TOPSECRET_PASSWORD_12345")
}

func TestJoin(t *testing.T) {
	assert.Equal(t, "a,b,c", join(",", []string{"a", "b", "c"}))
	assert.Equal(t, "1,2,3", join(",", []int{1, 2, 3}))
}
