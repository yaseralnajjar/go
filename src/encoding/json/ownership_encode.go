// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package json

import (
	"internal/goexperiment"
	"internal/ownership"
	"io"
	"strconv"
	"unicode/utf8"
)

// An Encoder writes JSON values to an output stream.
type Encoder struct {
	w   io.Writer
	err error
}

// NewEncoder returns a new encoder that writes to w.
func NewEncoder(w io.Writer) *Encoder {
	return &Encoder{w: w}
}

// Encode writes the JSON encoding of v followed by a newline.
func (enc *Encoder) Encode(v any) error {
	if enc.err != nil {
		return enc.err
	}
	wrote, err := writeValue(enc.w, v)
	if wrote {
		enc.err = err
	}
	return err
}

// Only a writer error persists across calls. Keep the buffer in the
// helper's frame until Write has finished borrowing it.
func writeValue(w io.Writer, v any) (bool, error) {
	b, err := Marshal(v)
	if err != nil {
		return false, err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return true, err
}

// Marshal returns the JSON encoding of v.
//
// The compiler specializes this switch before checking the result's
// ownership. Match exact types: a defined type may have a Marshaler
// or TextMarshaler method even when its underlying type is an integer.
func Marshal(v any) ([]byte, error) {
	switch x := v.(type) {
	case bool:
		return marshalBool(x), nil
	case int:
		return marshalInt(int64(x)), nil
	case int8:
		return marshalInt(int64(x)), nil
	case int16:
		return marshalInt(int64(x)), nil
	case int32:
		return marshalInt(int64(x)), nil
	case int64:
		return marshalInt(x), nil
	case uint:
		return marshalUint(uint64(x)), nil
	case uint8:
		return marshalUint(uint64(x)), nil
	case uint16:
		return marshalUint(uint64(x)), nil
	case uint32:
		return marshalUint(uint64(x)), nil
	case uint64:
		return marshalUint(x), nil
	case uintptr:
		return marshalUint(uint64(x)), nil
	case string:
		return marshalString(x), nil
	case []byte:
		return marshalBytes(x), nil
	default:
		// The compiler resolves this projection once per record type.
		const spec = "json,omitempty,omitzero,string"
		const (
			omitEmpty = 1 << iota
			omitZero
			asString
		)
		b := make([]byte, 0, 8)
		b = append(b, '{')
		for i := 0; i < ownership.NumField(v, spec); i++ {
			name, opts, kind, bits := ownership.Field(v, spec, i)
			if bits == 0 && opts&(omitEmpty|omitZero) != 0 {
				continue
			}
			if len(b) > 1 {
				b = append(b, ',')
			}
			b = append(b, '"')
			b = append(b, name...)
			b = append(b, '"', ':')
			quoted := opts&asString != 0
			if quoted {
				b = append(b, '"')
			}
			switch kind {
			case ownership.Signed:
				b = strconv.AppendInt(b, int64(bits), 10)
			case ownership.Unsigned:
				b = strconv.AppendUint(b, bits, 10)
			case ownership.Boolean:
				b = strconv.AppendBool(b, bits != 0)
			}
			if quoted {
				b = append(b, '"')
			}
		}
		b = append(b, '}')
		return b, nil
	}
}

func marshalBool(x bool) []byte {
	b := make([]byte, 0, 8)
	b = strconv.AppendBool(b, x)
	return b
}

func marshalInt(x int64) []byte {
	b := make([]byte, 0, 8)
	b = strconv.AppendInt(b, x, 10)
	return b
}

func marshalUint(x uint64) []byte {
	b := make([]byte, 0, 8)
	b = strconv.AppendUint(b, x, 10)
	return b
}

// Like appendString, escape HTML-sensitive characters, both JavaScript
// line separators, and each ill-formed byte separately. A literal U+FFFD
// must survive unchanged.
func marshalString(s string) []byte {
	const hex = "0123456789abcdef"
	b := make([]byte, 0, 8)
	b = append(b, '"')
	for len(s) > 0 {
		c := s[0]
		if c < utf8.RuneSelf {
			switch c {
			case '\\', '"':
				b = append(b, '\\', c)
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				if c < 0x20 || c == '<' || c == '>' || c == '&' {
					b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
				} else {
					b = append(b, c)
				}
			}
			s = s[1:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			// The legacy scanner writes the escape sequence. The
			// v2 wire encoder emits the replacement rune itself.
			if goexperiment.JSONv2 {
				b = append(b, "\ufffd"...)
			} else {
				b = append(b, "\\ufffd"...)
			}
		} else if r == '\u2028' || r == '\u2029' {
			b = append(b, '\\', 'u', '2', '0', '2', hex[r&15])
		} else {
			b = append(b, s[:n]...)
		}
		s = s[n:]
	}
	b = append(b, '"')
	return b
}

// Encode non-nil byte slices with the standard padded alphabet, as in
// encoding/base64.Encoding.Encode. Keep the result in a single owner.
func marshalBytes(p []byte) []byte {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	b := make([]byte, 0, 8)
	if p == nil {
		b = append(b, "null"...)
		return b
	}
	b = append(b, '"')
	for len(p) >= 3 {
		v := uint32(p[0])<<16 | uint32(p[1])<<8 | uint32(p[2])
		b = append(b, alphabet[v>>18&63], alphabet[v>>12&63], alphabet[v>>6&63], alphabet[v&63])
		p = p[3:]
	}
	if len(p) == 1 {
		v := uint32(p[0]) << 16
		b = append(b, alphabet[v>>18&63], alphabet[v>>12&63], '=', '=')
	} else if len(p) == 2 {
		v := uint32(p[0])<<16 | uint32(p[1])<<8
		b = append(b, alphabet[v>>18&63], alphabet[v>>12&63], alphabet[v>>6&63], '=')
	}
	b = append(b, '"')
	return b
}
