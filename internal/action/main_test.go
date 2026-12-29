package action

import (
	"os"
	"testing"

	"github.com/gopasspw/gopass/internal/backend/crypto/age"
)

func TestMain(m *testing.M) {
	// Verify production defaults remain intact before lowering scrypt work factor
	// for tests. Under -race (especially on macOS arm64), N=2^18 (256 MiB) per
	// keyring encrypt/decrypt causes tests to approach or exceed the 10m timeout.
	if age.ScryptWorkFactorForTesting() != 0 {
		panic("unexpected age test scrypt work factor")
	}

	age.SetScryptWorkFactorForTesting(10)

	os.Exit(m.Run())
}
