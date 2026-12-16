package recipients

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FuzzRecipients verifies that Unmarshal, Marshal, Hash, Add, and Remove never
// panic, enforce flag/control rejection invariants, and round-trip idempotently.
func FuzzRecipients(f *testing.F) {
	f.Add([]byte("0xDEADBEEF\n0xCAFEBABE # alice\n# full comment\n\n"), "0x12345678")
	f.Add([]byte("age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p\r\n"), "--evil")
	f.Add([]byte("--flag-line\n-o\nvalid-key\rvalid-key-2\r"), "bad\nkey")
	f.Add([]byte("dup\ndup\n  dup  # comment\n"), "has#comment")
	f.Add([]byte(""), "null\x00key")
	f.Add([]byte("# only comments\n\n"), "   ")

	f.Fuzz(func(t *testing.T, data []byte, addKey string) {
		r := Unmarshal(data)
		require.NotNil(t, r)

		ids := r.IDs()
		assert.Len(t, ids, r.Len())
		for _, id := range ids {
			assert.NotEmpty(t, id)
			assert.False(t, strings.HasPrefix(id, "-"), "recipient ID must not start with '-'")
			assert.True(t, r.Has(id))
		}

		marshaled := r.Marshal()
		hash := r.Hash()
		assert.Len(t, hash, 64)

		if r.Err() == nil {
			r2 := Unmarshal(marshaled)
			require.NoError(t, r2.Err())
			assert.Equal(t, ids, r2.IDs())
			assert.Equal(t, hash, r2.Hash())
		}

		added := r.Add(addKey)
		if added {
			trimmed := strings.TrimSpace(addKey)
			assert.NotEmpty(t, trimmed)
			assert.False(t, strings.HasPrefix(trimmed, "-"))
			assert.False(t, strings.ContainsAny(trimmed, "\r\n#\x00"))
			assert.True(t, r.Has(addKey))
			assert.True(t, r.Remove(addKey))
			assert.False(t, r.Has(addKey))
		}
	})
}
