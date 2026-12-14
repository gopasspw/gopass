package argon2id

import (
	"encoding/base64"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	// Verify production defaults remain intact before lowering cost parameters
	// for tests. Under -race, 4 concurrent 512 MiB hashes allocate >10 GiB RSS
	// in ThreadSanitizer shadow memory and time out on arm64 (pure-Go blamka_ref).
	if DefaultParams.Memory != 512*1024 || DefaultParams.Iterations != 3 || DefaultParams.Parallelism != 4 || DefaultParams.SaltLen != 32 || DefaultParams.KeyLen != 32 {
		panic("unexpected argon2id DefaultParams")
	}

	DefaultParams = &Params{
		Memory:      64,
		Iterations:  1,
		Parallelism: 1,
		SaltLen:     32,
		KeyLen:      32,
	}

	os.Exit(m.Run())
}

func TestArgon2ID(t *testing.T) {
	t.Parallel()

	pw := "foobar"
	hash, err := Generate(pw, 0)
	require.NoError(t, err)

	t.Logf("PW: %s - Hash: %s", pw, hash)
	ok, err := Validate(pw, hash)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestArgon2IDGenerateDoesNotMutateDefaultParamsAndBoundsSaltLen(t *testing.T) {
	origSaltLen := DefaultParams.SaltLen

	// Reject salt lengths below RFC 9106 minimum (16) or above max (1024).
	_, err := Generate("pw", 1)
	require.ErrorIs(t, err, ErrInvalidHash)
	_, err = Generate("pw", 15)
	require.ErrorIs(t, err, ErrInvalidHash)
	_, err = Generate("pw", 1025)
	require.ErrorIs(t, err, ErrInvalidHash)
	assert.Equal(t, origSaltLen, DefaultParams.SaltLen)

	// Concurrent Generate calls with varying saltLen must not race or mutate DefaultParams.
	var wg sync.WaitGroup
	for _, sl := range []uint32{0, 16, 24, 32} {
		wg.Add(1)
		go func(saltLen uint32) {
			defer wg.Done()
			h, gErr := Generate("secret", saltLen)
			assert.NoError(t, gErr)
			assert.NotEmpty(t, h)
		}(sl)
	}
	wg.Wait()
	assert.Equal(t, origSaltLen, DefaultParams.SaltLen)
}

func TestArgon2IDValidateRejectsMalformedAndExtremeParams(t *testing.T) {
	t.Parallel()

	validSalt := base64.RawStdEncoding.EncodeToString(make([]byte, 16))
	validKey := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	shortKey := base64.RawStdEncoding.EncodeToString([]byte{1})
	shortSalt := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3})

	cases := []struct {
		name string
		hash string
	}{
		{"huge memory OOM", "$argon2id$v=19$m=4294967295,t=1,p=1$" + validSalt + "$" + validKey},
		{"memory below min", "$argon2id$v=19$m=4,t=1,p=1$" + validSalt + "$" + validKey},
		{"memory above 1 GiB", "$argon2id$v=19$m=2097152,t=1,p=1$" + validSalt + "$" + validKey},
		{"zero iterations panic", "$argon2id$v=19$m=8,t=0,p=1$" + validSalt + "$" + validKey},
		{"huge iterations CPU DoS", "$argon2id$v=19$m=8,t=4294967295,p=1$" + validSalt + "$" + validKey},
		{"zero parallelism panic", "$argon2id$v=19$m=8,t=1,p=0$" + validSalt + "$" + validKey},
		{"excessive parallelism", "$argon2id$v=19$m=8,t=1,p=64$" + validSalt + "$" + validKey},
		{"empty key nil-deref panic", "$argon2id$v=19$m=8,t=1,p=1$" + validSalt + "$"},
		{"1-byte weak key", "$argon2id$v=19$m=8,t=1,p=1$" + validSalt + "$" + shortKey},
		{"empty salt", "$argon2id$v=19$m=8,t=1,p=1$$" + validKey},
		{"short salt", "$argon2id$v=19$m=8,t=1,p=1$" + shortSalt + "$" + validKey},
		{"garbage prefix before first dollar", "garbage$argon2id$v=19$m=8,t=1,p=1$" + validSalt + "$" + validKey},
		{"trailing junk in params", "$argon2id$v=19$m=8,t=1,p=1extra$" + validSalt + "$" + validKey},
		{"trailing junk in version", "$argon2id$v=19extra$m=8,t=1,p=1$" + validSalt + "$" + validKey},
		{"wrong scheme", "$argon2i$v=19$m=8,t=1,p=1$" + validSalt + "$" + validKey},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ok, err := Validate("password", tc.hash)
			require.ErrorIs(t, err, ErrInvalidHash)
			assert.False(t, ok)
		})
	}
}

func TestGenerateKeepsDefaultParams(t *testing.T) {
	t.Parallel()

	orig := DefaultParams.SaltLen
	_, err := Generate("foobar", 24)
	require.NoError(t, err)
	assert.Equal(t, orig, DefaultParams.SaltLen)
}
