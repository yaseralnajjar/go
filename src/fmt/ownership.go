// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package fmt

import (
	"internal/ownership"
	"io"
	"strconv"
)

// Fprint formats using the default formats for its operands and writes to w.
// Spaces are added between operands when neither is a string.
// It returns the number of bytes written and any write error encountered.
func Fprint(w io.Writer, a ...any) (n int, err error) {
	b := defaultFormat(false, a...)
	return w.Write(b)
}

// Fprintln formats using the default formats for its operands and writes to w.
// Spaces are always added between operands and a newline is appended.
// It returns the number of bytes written and any write error encountered.
func Fprintln(w io.Writer, a ...any) (n int, err error) {
	b := defaultFormat(true, a...)
	return w.Write(b)
}

// Sprint formats using the default formats for its operands and returns the resulting string.
// Spaces are added between operands when neither is a string.
func Sprint(a ...any) string {
	b := defaultFormat(false, a...)
	return string(b)
}

// Sprintln formats using the default formats for its operands and returns the resulting string.
// Spaces are always added between operands and a newline is appended.
func Sprintln(a ...any) string {
	b := defaultFormat(true, a...)
	return string(b)
}

// Append formats using the default formats for its operands, appends the result to
// the byte slice, and returns the updated slice.
// Spaces are added between operands when neither is a string.
func Append(b []byte, a ...any) []byte {
	p := defaultFormat(false, a...)
	b = append(b, p...)
	return b
}

// Appendln formats using the default formats for its operands, appends the result
// to the byte slice, and returns the updated slice. Spaces are always added
// between operands and a newline is appended.
func Appendln(b []byte, a ...any) []byte {
	p := defaultFormat(true, a...)
	b = append(b, p...)
	return b
}

// As in doPrint and doPrintln, produce the entire message before the
// single Write or append. A private buffer replaces the pooled printer.
// The compiler resolves each type switch before checking ownership.
// Match exact types so a defined type cannot bypass a Format, Error or
// String method even when its underlying representation is supported.
func defaultFormat(line bool, a ...any) []byte {
	b := make([]byte, 0, 64)
	prevString := false
	for i, arg := range a {
		isString := false
		switch arg.(type) {
		case string:
			isString = true
		}
		if i > 0 && (line || !isString && !prevString) {
			b = append(b, ' ')
		}
		switch x := arg.(type) {
		case string:
			b = append(b, x...)
		case bool:
			b = strconv.AppendBool(b, x)
		case int:
			b = strconv.AppendInt(b, int64(x), 10)
		case int8:
			b = strconv.AppendInt(b, int64(x), 10)
		case int16:
			b = strconv.AppendInt(b, int64(x), 10)
		case int32:
			b = strconv.AppendInt(b, int64(x), 10)
		case int64:
			b = strconv.AppendInt(b, int64(x), 10)
		case uint:
			b = strconv.AppendUint(b, uint64(x), 10)
		case uint8:
			b = strconv.AppendUint(b, uint64(x), 10)
		case uint16:
			b = strconv.AppendUint(b, uint64(x), 10)
		case uint32:
			b = strconv.AppendUint(b, uint64(x), 10)
		case uint64:
			b = strconv.AppendUint(b, uint64(x), 10)
		case uintptr:
			b = strconv.AppendUint(b, uint64(x), 10)
		case []byte:
			b = append(b, '[')
			for j, c := range x {
				if j > 0 {
					b = append(b, ' ')
				}
				b = strconv.AppendUint(b, uint64(c), 10)
			}
			b = append(b, ']')
		default:
			ownership.Unreachable("fmt requires a supported concrete operand for default formatting")
		}
		prevString = isString
	}
	if line {
		b = append(b, '\n')
	}
	return b
}
