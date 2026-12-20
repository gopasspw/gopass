package pair

import (
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/gopasspw/gopass/pkg/qrcon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSplitAndAssembleRoundTripOutOfOrderAndDuplicates(t *testing.T) {
	t.Parallel()

	payload := make([]byte, 512)
	_, err := rand.Read(payload)
	require.NoError(t, err)

	frames, err := SplitFrames(payload, 0)
	require.NoError(t, err)
	require.Greater(t, len(frames), 1)

	// Verify every default frame renders cleanly inside an 80x24 terminal via qrcon.CompactQRCode.
	for i, f := range frames {
		rendered, qrErr := qrcon.CompactQRCode(f)
		require.NoError(t, qrErr, "frame %d must render as compact QR", i+1)
		lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")
		assert.LessOrEqual(t, len(lines), 24, "frame %d QR height must fit 24 rows", i+1)
		assert.LessOrEqual(t, len([]rune(lines[0])), 80, "frame %d QR width must fit 80 cols", i+1)
	}

	asm := NewFrameAssembler()
	got, total := asm.Progress()
	assert.Equal(t, 0, got)
	assert.Equal(t, 0, total)
	assert.False(t, asm.Complete())

	_, err = asm.Bytes()
	require.ErrorIs(t, err, ErrIncompleteFrames)

	// Feed frames in reverse order with duplicate scans interleaved.
	for i := len(frames) - 1; i >= 0; i-- {
		complete, addErr := asm.Add(frames[i])
		require.NoError(t, addErr)
		if i > 0 {
			assert.False(t, complete)
			// Duplicate scan must be idempotent.
			dupComplete, dupErr := asm.Add(frames[i])
			require.NoError(t, dupErr)
			assert.False(t, dupComplete)
		} else {
			assert.True(t, complete)
		}
	}

	assert.True(t, asm.Complete())
	assert.Empty(t, asm.Missing())

	// Adding an already-received frame after completion remains idempotent.
	complete, err := asm.Add(frames[0])
	require.NoError(t, err)
	assert.True(t, complete)

	reassembled, err := asm.Bytes()
	require.NoError(t, err)
	assert.Equal(t, payload, reassembled)

	asm.Reset()
	assert.False(t, asm.Complete())
	got, total = asm.Progress()
	assert.Equal(t, 0, got)
	assert.Equal(t, 0, total)
}

func TestFrameAssemblerConcurrentAdds(t *testing.T) {
	t.Parallel()

	payload := make([]byte, 1024)
	_, err := rand.Read(payload)
	require.NoError(t, err)

	frames, err := SplitFrames(payload, 99)
	require.NoError(t, err)

	asm := NewFrameAssembler()
	var wg sync.WaitGroup
	for _, f := range frames {
		wg.Add(2)
		go func(frame string) {
			defer wg.Done()
			_, addErr := asm.Add(frame)
			assert.NoError(t, addErr)
		}(f)
		go func(frame string) {
			defer wg.Done()
			_, addErr := asm.Add(frame)
			assert.NoError(t, addErr)
			_, _ = asm.Progress()
			_ = asm.Missing()
		}(f)
	}
	wg.Wait()

	require.True(t, asm.Complete())
	out, err := asm.Bytes()
	require.NoError(t, err)
	assert.Equal(t, payload, out)
}

func TestSplitFramesBounds(t *testing.T) {
	t.Parallel()

	t.Run("empty_payload", func(t *testing.T) {
		t.Parallel()

		_, err := SplitFrames(nil, 0)
		require.ErrorIs(t, err, ErrInvalidInput)
	})

	t.Run("oversized_payload", func(t *testing.T) {
		t.Parallel()

		_, err := SplitFrames(make([]byte, MaxPayloadBytes+1), MaxFrameChars)
		require.ErrorIs(t, err, ErrPayloadTooLarge)
	})

	t.Run("max_payload_fits_in_64_frames", func(t *testing.T) {
		t.Parallel()

		buf := make([]byte, MaxPayloadBytes)
		frames, err := SplitFrames(buf, 1536)
		require.NoError(t, err)
		require.Len(t, frames, MaxFrames)

		asm := NewFrameAssembler()
		for _, f := range frames {
			_, addErr := asm.Add(f)
			require.NoError(t, addErr)
		}
		out, err := asm.Bytes()
		require.NoError(t, err)
		assert.Equal(t, buf, out)
	})

	t.Run("too_many_frames_at_small_chunk_size", func(t *testing.T) {
		t.Parallel()

		buf := make([]byte, 8192)
		_, err := SplitFrames(buf, DefaultMaxFrameChars)
		require.ErrorIs(t, err, ErrTooManyFrames)
	})

	t.Run("invalid_chunk_size", func(t *testing.T) {
		t.Parallel()

		_, err := SplitFrames([]byte("hi"), MinFrameChars-1)
		require.ErrorIs(t, err, ErrInvalidInput)

		_, err = SplitFrames([]byte("hi"), MaxFrameChars+1)
		require.ErrorIs(t, err, ErrInvalidInput)
	})
}

func TestParseFrameAndAssemblerAdversarial(t *testing.T) {
	t.Parallel()

	malformed := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{name: "empty", raw: "", wantErr: ErrInvalidFrame},
		{name: "wrong_prefix", raw: "GP2:1/1:BB8", wantErr: ErrInvalidFrame},
		{name: "missing_second_colon", raw: "GP1:1/1", wantErr: ErrInvalidFrame},
		{name: "missing_slash", raw: "GP1:1:BB8", wantErr: ErrInvalidFrame},
		{name: "zero_index", raw: "GP1:0/2:BB8", wantErr: ErrInvalidFrame},
		{name: "zero_total", raw: "GP1:1/0:BB8", wantErr: ErrInvalidFrame},
		{name: "leading_zero_index", raw: "GP1:01/2:BB8", wantErr: ErrInvalidFrame},
		{name: "leading_zero_total", raw: "GP1:1/02:BB8", wantErr: ErrInvalidFrame},
		{name: "index_gt_total", raw: "GP1:3/2:BB8", wantErr: ErrInvalidFrame},
		{name: "total_exceeds_max", raw: fmt.Sprintf("GP1:1/%d:BB8", MaxFrames+1), wantErr: ErrTooManyFrames},
		{name: "empty_data", raw: "GP1:1/1:", wantErr: ErrInvalidFrame},
		{name: "oversized_data", raw: "GP1:1/1:" + strings.Repeat("0", MaxFrameChars+1), wantErr: ErrInvalidFrame},
		{name: "non_base45_lowercase", raw: "GP1:1/1:abc", wantErr: ErrInvalidBase45},
		{name: "control_char_in_data", raw: "GP1:1/1:BB\x1b", wantErr: ErrInvalidBase45},
		{name: "bidi_char_in_data", raw: "GP1:1/1:BB\u202e", wantErr: ErrInvalidBase45},
	}

	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := ParseFrame(tc.raw)
			require.ErrorIs(t, err, tc.wantErr)
		})
	}

	t.Run("mismatched_total_conflict", func(t *testing.T) {
		t.Parallel()

		asm := NewFrameAssembler()
		_, err := asm.Add("GP1:1/2:BB8")
		require.NoError(t, err)
		_, err = asm.Add("GP1:2/3:BB8")
		require.ErrorIs(t, err, ErrFrameConflict)
	})

	t.Run("conflicting_duplicate_index", func(t *testing.T) {
		t.Parallel()

		asm := NewFrameAssembler()
		_, err := asm.Add("GP1:1/2:BB8")
		require.NoError(t, err)
		_, err = asm.Add("GP1:1/2:000")
		require.ErrorIs(t, err, ErrFrameConflict)
	})

	t.Run("assembled_base45_size_cap", func(t *testing.T) {
		t.Parallel()

		asm := NewFrameAssembler()
		// 64 frames * 1800 chars = 115200 chars > maxBase45LenForBytes(65536) = 98304.
		chunk := strings.Repeat("000", 600)
		var hitLimit bool
		for i := 1; i <= MaxFrames; i++ {
			_, err := asm.Add(fmt.Sprintf("GP1:%d/%d:%s", i, MaxFrames, chunk))
			if err != nil {
				require.ErrorIs(t, err, ErrPayloadTooLarge)
				hitLimit = true

				break
			}
		}
		assert.True(t, hitLimit, "assembler must reject frames exceeding MaxPayloadBytes before completion")
	})

	t.Run("missing_reports_sorted_gaps", func(t *testing.T) {
		t.Parallel()

		asm := NewFrameAssembler()
		_, err := asm.Add("GP1:2/4:BB8")
		require.NoError(t, err)
		_, err = asm.Add("GP1:4/4:BB8")
		require.NoError(t, err)
		assert.Equal(t, []int{1, 3}, asm.Missing())
	})
}
