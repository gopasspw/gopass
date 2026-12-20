package pair

import (
	"fmt"
	"strings"
)

const (
	base45Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:"
	base45Base     = 45
	base45BaseSq   = base45Base * base45Base
)

var base45DecodeTable = func() [256]int8 {
	var tbl [256]int8
	for i := range tbl {
		tbl[i] = -1
	}
	for i := range len(base45Alphabet) {
		tbl[base45Alphabet[i]] = int8(i)
	}

	return tbl
}()

// EncodeBase45 encodes raw bytes using RFC 9285 Base45 (strictly QR Alphanumeric
// characters).
func EncodeBase45(src []byte) string {
	if len(src) == 0 {
		return ""
	}

	outLen := (len(src)/2)*3 + (len(src)%2)*2
	var sb strings.Builder
	sb.Grow(outLen)

	i := 0
	for i+1 < len(src) {
		v := uint32(src[i])<<8 | uint32(src[i+1])
		e := v / base45BaseSq
		rem := v % base45BaseSq
		d := rem / base45Base
		c := rem % base45Base

		sb.WriteByte(base45Alphabet[c])
		sb.WriteByte(base45Alphabet[d])
		sb.WriteByte(base45Alphabet[e])
		i += 2
	}

	if i < len(src) {
		v := uint32(src[i])
		d := v / base45Base
		c := v % base45Base
		sb.WriteByte(base45Alphabet[c])
		sb.WriteByte(base45Alphabet[d])
	}

	return sb.String()
}

// DecodeBase45 decodes an RFC 9285 Base45 string into raw bytes, enforcing
// strict alphabet, length, and uint16/uint8 overflow validation.
func DecodeBase45(s string) ([]byte, error) {
	return DecodeBase45Limited(s, MaxPayloadBytes)
}

// DecodeBase45Limited decodes an RFC 9285 Base45 string while enforcing that
// the decoded output does not exceed maxBytes (if maxBytes > 0).
func DecodeBase45Limited(s string, maxBytes int) ([]byte, error) {
	if len(s) == 0 {
		return []byte{}, nil
	}

	if len(s)%3 == 1 {
		return nil, fmt.Errorf("%w: invalid length %d", ErrInvalidBase45, len(s))
	}

	outLen := (len(s)/3)*2 + (len(s)%3)/2
	if maxBytes > 0 && outLen > maxBytes {
		return nil, fmt.Errorf("%w: decoded length %d exceeds cap %d", ErrPayloadTooLarge, outLen, maxBytes)
	}

	out := make([]byte, 0, outLen)
	i := 0
	for i+2 < len(s) {
		c := base45DecodeTable[s[i]]
		d := base45DecodeTable[s[i+1]]
		e := base45DecodeTable[s[i+2]]
		if c < 0 || d < 0 || e < 0 {
			clear(out)

			return nil, fmt.Errorf("%w: character outside RFC 9285 alphabet", ErrInvalidBase45)
		}

		v := uint32(c) + uint32(d)*base45Base + uint32(e)*base45BaseSq
		if v > 0xffff {
			clear(out)

			return nil, fmt.Errorf("%w: triplet value overflows uint16", ErrInvalidBase45)
		}

		out = append(out, byte(v>>8), byte(v&0xff))
		i += 3
	}

	if i < len(s) {
		c := base45DecodeTable[s[i]]
		d := base45DecodeTable[s[i+1]]
		if c < 0 || d < 0 {
			clear(out)

			return nil, fmt.Errorf("%w: character outside RFC 9285 alphabet", ErrInvalidBase45)
		}

		v := uint32(c) + uint32(d)*base45Base
		if v > 0xff {
			clear(out)

			return nil, fmt.Errorf("%w: trailing pair overflows uint8", ErrInvalidBase45)
		}

		out = append(out, byte(v))
	}

	return out, nil
}

func isValidBase45Chars(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := range len(s) {
		if base45DecodeTable[s[i]] < 0 {
			return false
		}
	}

	return true
}

func maxBase45LenForBytes(n int) int {
	return (n/2)*3 + (n%2)*2
}
