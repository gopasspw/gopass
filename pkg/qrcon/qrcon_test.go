package qrcon

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/skip2/go-qrcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ExampleQRCode() { //nolint:testableexamples
	code, err := QRCode("foo")
	if err != nil {
		panic(err)
	}

	fmt.Println(code)
}

func TestQRCode(t *testing.T) {
	t.Parallel()

	code, err := QRCode("https://www.gopass.pw/")
	require.NoError(t, err)
	assert.Contains(t, code, "\033[40m")
	assert.Contains(t, code, "\033[47m")
}

func TestCompactQRCodeDimensionsAndQuietZone(t *testing.T) {
	t.Parallel()

	// Typical GP1 pairing frame of 121 alphanumeric characters (10-char header + 111 Base45 chars).
	frame := "GP1:1/4:" + strings.Repeat("AB8", 37)

	rendered, err := CompactQRCode(frame)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(rendered, "\n"))

	lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")

	q, err := qrcode.New(frame, qrcode.Medium)
	require.NoError(t, err)
	bits := q.Bitmap()

	expectedHeight := (len(bits) + 1) / 2
	expectedWidth := len(bits[0])

	require.Len(t, lines, expectedHeight)
	// Pairing frame must fit inside a standard 80x24 terminal.
	assert.LessOrEqual(t, expectedWidth, 80, "compact QR width must fit 80 columns")
	assert.LessOrEqual(t, expectedHeight, 24, "compact QR height must fit 24 rows")

	// Verify every line has uniform rune width and uses only half-block runes.
	for rowIdx, line := range lines {
		assert.Equal(t, expectedWidth, utf8.RuneCountInString(line), "line %d width mismatch", rowIdx)
		for _, r := range line {
			assert.Contains(t, []rune{'▀', '▄', '█', ' '}, r, "unexpected rune %q on line %d", r, rowIdx)
		}
	}

	// Verify 4-module quiet zone:
	// - Top 2 lines (4 module rows) and bottom 2 lines (last 3 module rows + padded quiet row) must be solid '█'.
	solidBorder := strings.Repeat("█", expectedWidth)
	assert.Equal(t, solidBorder, lines[0], "top quiet zone row 0")
	assert.Equal(t, solidBorder, lines[1], "top quiet zone row 1")
	assert.Equal(t, solidBorder, lines[len(lines)-2], "bottom quiet zone row -2")
	assert.Equal(t, solidBorder, lines[len(lines)-1], "bottom quiet zone row -1")

	// - Left 4 columns and right 4 columns of every line must be '█'.
	for rowIdx, line := range lines {
		runes := []rune(line)
		for col := range 4 {
			assert.Equal(t, '█', runes[col], "left quiet zone at (%d,%d)", rowIdx, col)
			assert.Equal(t, '█', runes[len(runes)-1-col], "right quiet zone at (%d,%d)", rowIdx, col)
		}
	}
}

func TestCompactQRCodeLosslessBitmapRoundTrip(t *testing.T) {
	t.Parallel()

	for _, level := range []qrcode.RecoveryLevel{qrcode.Low, qrcode.Medium, qrcode.High, qrcode.Highest} {
		content := "https://www.gopass.pw/"
		rendered, err := CompactQRCodeWithLevel(content, level)
		require.NoError(t, err)

		q, err := qrcode.New(content, level)
		require.NoError(t, err)
		bits := q.Bitmap()

		lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")
		require.Len(t, lines, (len(bits)+1)/2)

		for y := 0; y < len(bits); y += 2 {
			runes := []rune(lines[y/2])
			require.Len(t, runes, len(bits[y]))

			for x, r := range runes {
				var topDark, bottomDark bool
				switch r {
				case '█':
					topDark, bottomDark = false, false
				case '▀':
					topDark, bottomDark = false, true
				case '▄':
					topDark, bottomDark = true, false
				case ' ':
					topDark, bottomDark = true, true
				default:
					t.Fatalf("unexpected rune %q", r)
				}

				assert.Equal(t, bits[y][x], topDark, "top pixel mismatch at (%d,%d)", x, y)
				if y+1 < len(bits) {
					assert.Equal(t, bits[y+1][x], bottomDark, "bottom pixel mismatch at (%d,%d)", x, y+1)
				} else {
					assert.False(t, bottomDark, "padded bottom quiet-zone pixel must be light")
				}
			}
		}
	}
}

func TestCompactQRCodeErrors(t *testing.T) {
	t.Parallel()

	t.Run("empty content", func(t *testing.T) {
		t.Parallel()

		_, err := CompactQRCode("")
		require.Error(t, err)
	})

	t.Run("oversized content", func(t *testing.T) {
		t.Parallel()

		_, err := CompactQRCode(strings.Repeat("A", 10000))
		require.Error(t, err)
	})

	t.Run("invalid recovery level still handled cleanly", func(t *testing.T) {
		t.Parallel()

		_, err := CompactQRCodeWithLevel("", qrcode.Low)
		require.Error(t, err)
	})
}
