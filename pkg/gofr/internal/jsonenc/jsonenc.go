// Package jsonenc appends JSON values byte-for-byte as encoding/json's Encoder writes them with its
// defaults (SetEscapeHTML(true)). It exists for the request log line, the one JSON value GoFr writes
// on every request; differential tests pin it to encoding/json.
package jsonenc

import (
	"strconv"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

// AppendString appends s as a quoted JSON string: " and \ escaped, control characters as \b \f \n
// \r \t or \u00XX, < > & as \u003c \u003e \u0026, and U+2028 and U+2029 escaped. s must be valid
// UTF-8: what encoding/json writes for invalid bytes differs between Go versions, so a caller keeps
// such a string on the reflective path.
func AppendString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0

	for i := 0; i < len(s); {
		// Most of a string needs no escaping: skip it 8 bytes at a time, then byte by byte.
		for i+wordSize <= len(s) && plain8(load8(s, i)) {
			i += wordSize
		}

		for i < len(s) && plainByte[s[i]] {
			i++
		}

		if i == len(s) {
			break
		}

		b := s[i]

		if b < utf8.RuneSelf {
			dst = append(dst, s[start:i]...)
			dst = appendEscapedASCII(dst, b)
			i++
			start = i

			continue
		}

		c, size := utf8.DecodeRuneInString(s[i:])

		if c == '\u2028' || c == '\u2029' {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `\u202`...)
			dst = append(dst, hexDigits[c&0xF])
			i += size
			start = i

			continue
		}

		i += size
	}

	dst = append(dst, s[start:]...)

	return append(dst, '"')
}

// plainByte marks the bytes copied as they are: ASCII other than control characters, the quote, the
// backslash, and the HTML characters encoding/json escapes by default.
//
//nolint:gochecknoglobals // a constant lookup table
var plainByte = func() (t [256]bool) {
	for b := ' '; b < utf8.RuneSelf; b++ {
		t[b] = b != '"' && b != '\\' && b != '<' && b != '>' && b != '&'
	}

	return t
}()

const (
	wordSize = 8
	lowBits  = 0x0101010101010101 // the lowest bit of every byte of a word
	highBits = 0x8080808080808080 // the highest bit of every byte of a word
)

// load8 returns the 8 bytes of s from i as one word.
func load8(s string, i int) uint64 {
	s = s[i : i+wordSize]

	return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
		uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
}

// plain8 reports whether all 8 bytes of w are in plainByte. For n up to 128, (x-lowBits*n)&^x has a
// high bit set exactly when some byte of x is below n, and x^(lowBits*c) has a zero byte exactly when
// some byte of x equals c.
func plain8(w uint64) bool {
	below := func(x, n uint64) uint64 { return (x - lowBits*n) &^ x }
	equal := func(c uint64) uint64 { return below(w^(lowBits*c), 1) }

	// w itself has a high bit set for every byte that is not ASCII.
	return (w|below(w, ' ')|equal('"')|equal('\\')|equal('<')|equal('>')|equal('&'))&highBits == 0
}

func appendEscapedASCII(dst []byte, b byte) []byte {
	switch b {
	case '\\', '"':
		return append(dst, '\\', b)
	case '\b':
		return append(dst, '\\', 'b')
	case '\f':
		return append(dst, '\\', 'f')
	case '\n':
		return append(dst, '\\', 'n')
	case '\r':
		return append(dst, '\\', 'r')
	case '\t':
		return append(dst, '\\', 't')
	default:
		return append(dst, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xF])
	}
}

// AppendInt appends v in decimal, as encoding/json writes an integer.
func AppendInt(dst []byte, v int64) []byte {
	const decimal = 10

	return strconv.AppendInt(dst, v, decimal)
}
