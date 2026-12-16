// Package argon2id provides an Argon2id password hashing scheme.
package argon2id

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	minMemory      uint32 = 8
	maxMemory      uint32 = 1024 * 1024 // 1 GiB in KiB
	minIterations  uint32 = 1
	maxIterations  uint32 = 32
	minParallelism uint8  = 1
	maxParallelism uint8  = 32
	minSaltLen     uint32 = 16
	maxSaltLen     uint32 = 1024
	minKeyLen      uint32 = 16
	maxKeyLen      uint32 = 1024
)

var (
	// ErrInvalidHash is returned if the required parameters can not be obtained
	// from the hash.
	ErrInvalidHash = fmt.Errorf("argon2id: invalid hash format")

	// ErrVersionIncompatible is returned if the Argon2id version generating
	// the hash does not match the version validating it.
	ErrVersionIncompatible = fmt.Errorf("argon2id: incompatible version")

	// Prefix is set to be compatible with Dovecot. Can be set to an empty string.
	Prefix = "{ARGON2ID}"
)

// DefaultParams provides sane default parameters for password hashing as of
// 2021. Depending on your environment you will need to adjust these.
var DefaultParams = &Params{
	Memory:      512 * 1024,
	Iterations:  3,
	Parallelism: 4,
	SaltLen:     32,
	KeyLen:      32,
}

// Params contains the input parameters for the Argon2id algorithm. Memory and
// Iterations tweak the computational cost. If you have more cores available
// you can change the parallelism to reduce runtime without reducing cost. But
// note that this will change the hash.
//
// See https://tools.ietf.org/html/draft-irtf-cfrg-argon2-04#section-4
type Params struct {
	Memory      uint32
	Iterations  uint32
	Parallelism uint8
	SaltLen     uint32
	KeyLen      uint32
}

// Generate generates a new Argon2ID hash with recommended values for it's
// complexity parameters. By default the generated hash is compatible with
// the Dovecot Password Scheme.
//
// See https://doc.dovecot.org/configuration_manual/authentication/password_schemes/
//
// It looks like this
//
//	{ARGON2ID}$argon2id$v=19$m=524288,t=3,p=4$464unwkIcBGXjqWBZ0A5FWClURgYdWFqRlQaBJOE5fs$5ofdht4OkXsg/tftXGgxNchAdgHzpe+QJyizabiKZFk
func Generate(password string, saltLen uint32) (string, error) {
	params := *DefaultParams
	if saltLen > 0 {
		if saltLen < minSaltLen || saltLen > maxSaltLen {
			return "", fmt.Errorf("%w: salt length %d out of range [%d, %d]", ErrInvalidHash, saltLen, minSaltLen, maxSaltLen)
		}
		params.SaltLen = saltLen
	}

	salt := make([]byte, params.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("failed to read rand: %w", err)
	}

	hash := argon2.IDKey([]byte(password), salt, params.Iterations, params.Memory, params.Parallelism, params.KeyLen)

	b64hash := base64.RawStdEncoding.EncodeToString(hash)
	b64salt := base64.RawStdEncoding.EncodeToString(salt)

	return fmt.Sprintf(Prefix+"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, params.Memory, params.Iterations, params.Parallelism, b64salt, b64hash), nil
}

// Validate unpacks the parameters from the hash, computes the hash of the given
// password with these parameters and performs a constant time comparison between
// both hashes.
func Validate(password string, hash string) (bool, error) {
	params, salt, key, err := unpackHash(hash)
	if err != nil {
		return false, err
	}

	otherKey := argon2.IDKey([]byte(password), salt, params.Iterations, params.Memory, params.Parallelism, params.KeyLen)

	return subtle.ConstantTimeCompare(key, otherKey) == 1, nil
}

func parseParamsField(field string) (uint32, uint32, uint8, error) {
	parts := strings.Split(field, ",")
	if len(parts) != 3 {
		return 0, 0, 0, ErrInvalidHash
	}

	mStr, ok := strings.CutPrefix(parts[0], "m=")
	if !ok {
		return 0, 0, 0, ErrInvalidHash
	}
	mem, err := strconv.ParseUint(mStr, 10, 32)
	if err != nil || uint32(mem) < minMemory || uint32(mem) > maxMemory {
		return 0, 0, 0, ErrInvalidHash
	}

	tStr, ok := strings.CutPrefix(parts[1], "t=")
	if !ok {
		return 0, 0, 0, ErrInvalidHash
	}
	iters, err := strconv.ParseUint(tStr, 10, 32)
	if err != nil || uint32(iters) < minIterations || uint32(iters) > maxIterations {
		return 0, 0, 0, ErrInvalidHash
	}

	pStr, ok := strings.CutPrefix(parts[2], "p=")
	if !ok {
		return 0, 0, 0, ErrInvalidHash
	}
	par, err := strconv.ParseUint(pStr, 10, 8)
	if err != nil || uint8(par) < minParallelism || uint8(par) > maxParallelism {
		return 0, 0, 0, ErrInvalidHash
	}

	return uint32(mem), uint32(iters), uint8(par), nil
}

func unpackHash(hash string) (*Params, []byte, []byte, error) {
	hash = strings.TrimPrefix(hash, Prefix)

	p := strings.Split(hash, "$")
	if len(p) != 6 || p[0] != "" || p[1] != "argon2id" {
		return nil, nil, nil, ErrInvalidHash
	}

	vStr, ok := strings.CutPrefix(p[2], "v=")
	if !ok {
		return nil, nil, nil, ErrInvalidHash
	}
	version, err := strconv.ParseUint(vStr, 10, 32)
	if err != nil {
		return nil, nil, nil, ErrInvalidHash
	}
	if version != uint64(argon2.Version) {
		return nil, nil, nil, ErrVersionIncompatible
	}

	mem, iters, par, err := parseParamsField(p[3])
	if err != nil {
		return nil, nil, nil, err
	}

	salt, err := base64.RawStdEncoding.DecodeString(p[4])
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to decode salt: %w", err)
	}
	if len(salt) < int(minSaltLen) || len(salt) > int(maxSaltLen) {
		return nil, nil, nil, ErrInvalidHash
	}

	key, err := base64.RawStdEncoding.DecodeString(p[5])
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to decode hash: %w", err)
	}
	if len(key) < int(minKeyLen) || len(key) > int(maxKeyLen) {
		return nil, nil, nil, ErrInvalidHash
	}

	params := &Params{
		Memory:      mem,
		Iterations:  iters,
		Parallelism: par,
		SaltLen:     uint32(len(salt)), //nolint:gosec // bounded to [minSaltLen, maxSaltLen]
		KeyLen:      uint32(len(key)),  //nolint:gosec // bounded to [minKeyLen, maxKeyLen]
	}

	return params, salt, key, nil
}
