// Package jsonenc appends JSON values byte-for-byte as encoding/json's Encoder writes them with its
// defaults (SetEscapeHTML(true)). It exists for the request log line, the one JSON value GoFr writes
// on every request; differential tests pin it to encoding/json.
package jsonenc

import (
	"bytes"
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

// rawReplacement reports whether the running encoding/json writes a byte of invalid UTF-8 as the raw
// replacement character instead of the escape `\ufffd`. Go 1.25 and 1.26 write the escape; Go 1.27,
// whose encoding/json is built on json/v2, writes the character. It is measured from encoding/json
// itself so this package matches whichever toolchain compiled it.
//
//nolint:gochecknoglobals // computed once from the standard library, read-only afterwards
var rawReplacement = func() bool {
	b, err := json.Marshal("\xff")

	return err == nil && !bytes.Contains(b, []byte(`\ufffd`))
}()

// AppendString appends s as a quoted JSON string: `"` and `\` escaped, control characters as \b \f \n
// \r \t or \u00XX, `<` `>` `&` as \u003c \u003e \u0026, U+2028 and U+2029 escaped, and each byte of
// invalid UTF-8 replaced as encoding/json does.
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

		switch {
		case c == utf8.RuneError && size == 1:
			dst = append(dst, s[start:i]...)

			if rawReplacement {
				dst = append(dst, "\ufffd"...)
			} else {
				dst = append(dst, `\ufffd`...)
			}

			i += size
			start = i
		case c == '\u2028' || c == '\u2029':
			dst = append(dst, s[start:i]...)
			dst = append(dst, `\u202`...)
			dst = append(dst, hexDigits[c&0xF])
			i += size
			start = i
		default:
			i += size
		}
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
