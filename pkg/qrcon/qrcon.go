// Package qrcon implements a QR Code ANSI printer for displaying QR codes on
// the console.
package qrcon

import (
	"fmt"
	"image/color"
	"strings"

	"github.com/skip2/go-qrcode"
)

const (
	black = "\033[40m  \033[0m"
	white = "\033[47m  \033[0m"
)

// ErrUnknowColor is returned when the color is unknown.
var ErrUnknowColor = fmt.Errorf("unknown color")

// QRCode returns a string containing an ANSI encoded QR Code.
// This can be printed to a terminal that supports ANSI escape codes.
func QRCode(content string) (string, error) {
	q, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", fmt.Errorf("failed to create qr code: %w", err)
	}

	var sb strings.Builder

	i := q.Image(0)
	b := i.Bounds()

	for x := b.Min.X; x < b.Max.X; x++ {
		for y := b.Min.Y; y < b.Max.Y; y++ {
			col := i.At(x, y)

			switch {
			case sameColor(col, q.ForegroundColor):
				_, _ = sb.WriteString(black)
			case sameColor(col, q.BackgroundColor):
				_, _ = sb.WriteString(white)
			default:
				return "", fmt.Errorf("error at (%d,%d): %+v: %w", x, y, col, ErrUnknowColor)
			}
		}

		_, _ = sb.WriteString("\n")
	}

	return sb.String(), nil
}

// CompactQRCode returns a compact UTF-8 representation of a QR code rendered
// with Unicode half-block characters ('▀', '▄', '█', ' ') and a standard quiet
// zone, using medium error correction. Because each character encodes two
// vertical modules in a single column, the output occupies one quarter of the
// terminal area of QRCode and fits pairing frames inside an 80x24 terminal.
func CompactQRCode(content string) (string, error) {
	return CompactQRCodeWithLevel(content, qrcode.Medium)
}

// CompactQRCodeWithLevel is like CompactQRCode but allows selecting the QR
// error-correction recovery level (for example qrcode.Low or qrcode.Medium).
func CompactQRCodeWithLevel(content string, level qrcode.RecoveryLevel) (string, error) {
	q, err := qrcode.New(content, level)
	if err != nil {
		return "", fmt.Errorf("failed to create qr code: %w", err)
	}

	bits := q.Bitmap()
	if len(bits) == 0 || len(bits[0]) == 0 {
		return "", fmt.Errorf("failed to create qr code: empty bitmap")
	}

	var sb strings.Builder
	rows := len(bits)
	cols := len(bits[0])
	// Preallocate approximately 3 bytes per UTF-8 block rune plus newline.
	sb.Grow(((rows + 1) / 2) * (cols*3 + 1))

	for y := 0; y < rows; y += 2 {
		topRow := bits[y]
		var bottomRow []bool
		if y+1 < rows {
			bottomRow = bits[y+1]
		}

		for x := range cols {
			topDark := topRow[x]
			bottomDark := false
			if bottomRow != nil && x < len(bottomRow) {
				bottomDark = bottomRow[x]
			}

			switch {
			case !topDark && !bottomDark:
				sb.WriteRune('█')
			case !topDark && bottomDark:
				sb.WriteRune('▀')
			case topDark && !bottomDark:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}

		sb.WriteByte('\n')
	}

	return sb.String(), nil
}

func sameColor(a color.Color, b color.Color) bool {
	r1, g1, b1, a1 := a.RGBA()
	r2, g2, b2, a2 := b.RGBA()

	if r1 == r2 && g1 == g2 && b1 == b2 && a1 == a2 {
		return true
	}

	return false
}
