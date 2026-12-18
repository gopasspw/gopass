package pair

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// Frame represents a single parsed GP1 chunked QR pairing frame:
// "GP1:<Index>/<Total>:<Data>".
type Frame struct {
	// Index is the 1-based sequence number of this frame (1 <= Index <= Total).
	Index int
	// Total is the total number of frames in the transfer (1 <= Total <= MaxFrames).
	Total int
	// Data is the RFC 9285 Base45 payload segment carried by this frame.
	Data string
}

// String formats the frame into its canonical wire representation.
func (f Frame) String() string {
	return fmt.Sprintf("%s%d/%d:%s", FramePrefix, f.Index, f.Total, f.Data)
}

// SplitFrames encodes payload in RFC 9285 Base45 and deterministically splits
// it into GP1 QR frames whose Base45 data segment has length at most
// maxChunkChars (defaulting to DefaultMaxFrameChars when maxChunkChars == 0).
//
// Splits are aligned on 3-character Base45 boundaries so every emitted frame's
// Data is valid Base45 on its own and concatenates cleanly to EncodeBase45(payload).
func SplitFrames(payload []byte, maxChunkChars int) ([]string, error) {
	if len(payload) == 0 {
		return nil, fmt.Errorf("%w: empty payload", ErrInvalidInput)
	}
	if len(payload) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds %d", ErrPayloadTooLarge, len(payload), MaxPayloadBytes)
	}

	if maxChunkChars == 0 {
		maxChunkChars = DefaultMaxFrameChars
	}
	if maxChunkChars < MinFrameChars || maxChunkChars > MaxFrameChars {
		return nil, fmt.Errorf("%w: maxChunkChars %d must be in [%d, %d]", ErrInvalidInput, maxChunkChars, MinFrameChars, MaxFrameChars)
	}

	// Align chunk size down to a multiple of 3 Base45 chars (2 raw bytes).
	chunkChars := (maxChunkChars / 3) * 3
	encoded := EncodeBase45(payload)

	total := (len(encoded) + chunkChars - 1) / chunkChars
	if total > MaxFrames {
		return nil, fmt.Errorf("%w: payload requires %d frames (max %d)", ErrTooManyFrames, total, MaxFrames)
	}

	frames := make([]string, 0, total)
	for i := range total {
		start := i * chunkChars
		end := min(start+chunkChars, len(encoded))
		f := Frame{
			Index: i + 1,
			Total: total,
			Data:  encoded[start:end],
		}
		frames = append(frames, f.String())
	}

	return frames, nil
}

// ParseFrame validates and parses a single "GP1:<idx>/<total>:<base45>" frame.
func ParseFrame(raw string) (Frame, error) {
	if len(raw) == 0 {
		return Frame{}, fmt.Errorf("%w: empty frame", ErrInvalidFrame)
	}
	// Quick upper bound before parsing: header ("GP1:64/64:") is at most 10 bytes.
	if len(raw) > len(FramePrefix)+16+MaxFrameChars {
		return Frame{}, fmt.Errorf("%w: frame exceeds maximum length", ErrInvalidFrame)
	}
	if !strings.HasPrefix(raw, FramePrefix) {
		return Frame{}, fmt.Errorf("%w: missing %q prefix", ErrInvalidFrame, FramePrefix)
	}

	rest := raw[len(FramePrefix):]
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return Frame{}, fmt.Errorf("%w: missing header delimiter", ErrInvalidFrame)
	}

	header := rest[:colon]
	data := rest[colon+1:]

	slash := strings.IndexByte(header, '/')
	if slash <= 0 || slash >= len(header)-1 {
		return Frame{}, fmt.Errorf("%w: malformed index/total header", ErrInvalidFrame)
	}

	idxStr := header[:slash]
	totalStr := header[slash+1:]

	idx, err := parseStrictPositiveInt(idxStr)
	if err != nil {
		return Frame{}, fmt.Errorf("%w: invalid frame index", ErrInvalidFrame)
	}
	total, err := parseStrictPositiveInt(totalStr)
	if err != nil {
		return Frame{}, fmt.Errorf("%w: invalid frame total", ErrInvalidFrame)
	}
	if total > MaxFrames {
		return Frame{}, fmt.Errorf("%w: declared total %d exceeds %d", ErrTooManyFrames, total, MaxFrames)
	}
	if idx > total {
		return Frame{}, fmt.Errorf("%w: frame index %d exceeds total %d", ErrInvalidFrame, idx, total)
	}

	if len(data) == 0 || len(data) > MaxFrameChars {
		return Frame{}, fmt.Errorf("%w: invalid frame data length %d", ErrInvalidFrame, len(data))
	}
	if !isValidBase45Chars(data) {
		return Frame{}, fmt.Errorf("%w: frame data contains non-Base45 characters", ErrInvalidBase45)
	}

	return Frame{
		Index: idx,
		Total: total,
		Data:  data,
	}, nil
}

func parseStrictPositiveInt(s string) (int, error) {
	if len(s) == 0 || len(s) > 3 || s[0] == '0' {
		return 0, ErrInvalidFrame
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, ErrInvalidFrame
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, ErrInvalidFrame
	}

	return n, nil
}

// FrameAssembler collects GP1 QR frames out of order, tolerating duplicate
// scans while enforcing strict total-frame, consistency, and total-size caps.
// All methods are safe for concurrent use.
type FrameAssembler struct {
	mu           sync.Mutex
	total        int
	encodedBytes int
	frames       map[int]string
}

// NewFrameAssembler constructs an empty FrameAssembler.
func NewFrameAssembler() *FrameAssembler {
	return &FrameAssembler{}
}

// Add parses and records a raw GP1 QR frame. It returns (true, nil) once all
// expected frames have been received. Duplicate frames with identical payloads
// are accepted idempotently; conflicting duplicates or mismatched totals return
// ErrFrameConflict.
func (a *FrameAssembler) Add(raw string) (bool, error) {
	frame, err := ParseFrame(raw)
	if err != nil {
		return false, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.total == 0 {
		a.total = frame.Total
		a.frames = make(map[int]string, frame.Total)
	} else if a.total != frame.Total {
		return false, fmt.Errorf("%w: frame total %d does not match expected %d", ErrFrameConflict, frame.Total, a.total)
	}

	if existing, ok := a.frames[frame.Index]; ok {
		if existing != frame.Data {
			return false, fmt.Errorf("%w: duplicate frame %d has different content", ErrFrameConflict, frame.Index)
		}

		return len(a.frames) == a.total, nil
	}

	maxEncoded := maxBase45LenForBytes(MaxPayloadBytes)
	if a.encodedBytes+len(frame.Data) > maxEncoded {
		return false, fmt.Errorf("%w: assembled Base45 length exceeds %d", ErrPayloadTooLarge, maxEncoded)
	}

	a.frames[frame.Index] = frame.Data
	a.encodedBytes += len(frame.Data)

	return len(a.frames) == a.total, nil
}

// Progress returns the number of unique frames received so far and the
// expected total (0, 0 before the first valid frame).
func (a *FrameAssembler) Progress() (int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return len(a.frames), a.total
}

// Complete reports whether all frames have been received.
func (a *FrameAssembler) Complete() bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.total > 0 && len(a.frames) == a.total
}

// Missing returns the sorted 1-based indices of frames not yet received.
func (a *FrameAssembler) Missing() []int {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.total == 0 {
		return nil
	}

	missing := make([]int, 0, a.total-len(a.frames))
	for i := 1; i <= a.total; i++ {
		if _, ok := a.frames[i]; !ok {
			missing = append(missing, i)
		}
	}

	return missing
}

// Bytes reassembles all received frames in index order and decodes the RFC 9285
// Base45 payload, enforcing MaxPayloadBytes.
func (a *FrameAssembler) Bytes() ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.total == 0 || len(a.frames) != a.total {
		return nil, fmt.Errorf("%w: have %d of %d frames", ErrIncompleteFrames, len(a.frames), a.total)
	}

	var sb strings.Builder
	sb.Grow(a.encodedBytes)
	for i := 1; i <= a.total; i++ {
		sb.WriteString(a.frames[i])
	}

	return DecodeBase45Limited(sb.String(), MaxPayloadBytes)
}

// Reset discards all accumulated frames so the assembler can be reused.
func (a *FrameAssembler) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.total = 0
	a.encodedBytes = 0
	a.frames = nil
}
