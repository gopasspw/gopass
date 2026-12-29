package age

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// Verify production defaults remain intact before lowering scrypt work factor
	// for tests. Under -race (especially on arm64), N=2^18 (256 MiB) per keyring
	// encrypt/decrypt times out tests.
	if ScryptWorkFactorForTesting() != 0 {
		panic("unexpected age test scrypt work factor")
	}

	SetScryptWorkFactorForTesting(10)

	os.Exit(m.Run())
}
