package cli

import (
	"bytes"
	"fmt"
)

// limitedBuffer is a buffer that fails the write that would exceed its limit.
// The buffer is a named field so that io.Copy cannot bypass Write through
// bytes.Buffer.ReadFrom.
type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (g *GPG) newOutputBuffer() *limitedBuffer {
	if g.maxOutput > 0 {
		return &limitedBuffer{limit: g.maxOutput}
	}

	return &limitedBuffer{limit: MaxOutput}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		b.exceeded = true

		return 0, b.err()
	}

	return b.buf.Write(p)
}

func (b *limitedBuffer) err() error {
	return fmt.Errorf("gpg wrote more than %d bytes", b.limit)
}
