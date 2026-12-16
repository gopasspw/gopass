// Package termio provides helpers and functions to work with
// terminal input and output.
package termio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"
)

// LineReader is an unbuffered line reader.
type LineReader struct {
	r   io.Reader
	ctx context.Context //nolint:containedctx
}

// NewReader creates a new line reader.
func NewReader(ctx context.Context, r io.Reader) *LineReader {
	return &LineReader{r: r, ctx: ctx}
}

// Read implements io.Reader.
func (lr LineReader) Read(p []byte) (int, error) {
	return lr.r.Read(p) //nolint:wrapcheck
}

// rr is a composite value to transport the result of Read through a channel.
type rr struct {
	b   byte
	n   int
	err error
}

type readDeadliner interface {
	SetReadDeadline(time.Time) error
}

// ReadLine reads one line w/o buffering.
func (lr LineReader) ReadLine() (string, error) {
	out := &bytes.Buffer{}

	for {
		// Check cancellation before spawning a reader goroutine so an already-
		// cancelled context never leaks a goroutine or steals a byte.
		select {
		case <-lr.ctx.Done():
			return "", ErrAborted
		default:
		}

		// Wait for user input in the background so we can select against
		// context cancellation and immediately quit when the user presses Ctrl+C.
		msg := make(chan rr, 1)

		go func() {
			var b [1]byte // important: we must only read one byte at a time!
			n, err := lr.r.Read(b[:])
			msg <- rr{b: b[0], n: n, err: err}
		}()

		var s rr

		// wait for user input (or a signal to abort)
		select {
		case <-lr.ctx.Done():
			// If the underlying reader supports read deadlines (e.g. pollable
			// *os.File / pipe / socket), interrupt the blocked Read so the
			// goroutine exits cleanly instead of leaking and stealing the next
			// prompt's first byte.
			if dl, ok := lr.r.(readDeadliner); ok {
				if err := dl.SetReadDeadline(time.Unix(1, 0)); err == nil {
					timer := time.NewTimer(50 * time.Millisecond)
					select {
					case <-msg:
					case <-timer.C:
					}
					timer.Stop()
					_ = dl.SetReadDeadline(time.Time{})
				}
			}

			return "", ErrAborted
		case s = <-msg:
		}

		// process the user input
		if s.n > 0 {
			if s.b == '\n' {
				return out.String(), nil
			}
			// err is always nil
			_ = out.WriteByte(s.b)
		}
		// Callers should always process the n > 0 bytes returned before considering the error err.
		if s.err != nil {
			if errors.Is(s.err, io.EOF) {
				return out.String(), nil
			}

			return out.String(), s.err
		}
	}
}
