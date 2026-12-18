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
		b := s[i]

		if b < utf8.RuneSelf {
			if !needsEscape(b) {
				i++

				continue
			}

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

// needsEscape reports whether the ASCII byte b is escaped: control characters, the quote, the
// backslash, and the HTML characters encoding/json escapes by default.
func needsEscape(b byte) bool {
	return b < ' ' || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&'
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
