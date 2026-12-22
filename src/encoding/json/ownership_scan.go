// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package json checks the syntax of JSON as defined in RFC 7159.
package json

import "encoding/binary"

// Match the nesting limit of the ordinary scanner.
const maxNestingDepth = 10000

// Valid reports whether data is a valid JSON encoding.
func Valid(data []byte) bool {
	// The grammar needs only the closing delimiter of each open
	// container. After a nested value, both kinds of parent resume
	// at a comma or their closing delimiter.
	const (
		value = iota
		firstElement
		firstKey
		key
		colon
		separator
	)
	state := value
	stack := make([]byte, 0, 32)
	for len(data) > 0 {
		c := data[0]
		switch c {
		case ' ', '\t', '\r', '\n':
			data = data[1:]
			continue
		}
		switch state {
		case colon:
			if c != ':' {
				return false
			}
			state = value
			data = data[1:]
			continue
		case separator:
			if len(stack) == 0 {
				return false
			}
			if c == ',' {
				state = value
				if stack[len(stack)-1] == '}' {
					state = key
				}
				data = data[1:]
				continue
			}
			if c != stack[len(stack)-1] {
				return false
			}
		case firstKey, key:
			if c == '"' {
				n := quoted(data)
				if n <= 0 || n > len(data) {
					return false
				}
				data = data[n:]
				state = colon
				continue
			}
			if state != firstKey || c != '}' {
				return false
			}
		case firstElement, value:
			if state != firstElement || c != ']' {
				if c == '{' || c == '[' {
					if len(stack) == maxNestingDepth {
						return false
					}
					if c == '{' {
						stack = append(stack, '}')
						state = firstKey
					} else {
						stack = append(stack, ']')
						state = firstElement
					}
					data = data[1:]
					continue
				}
				n := literal(data)
				if n <= 0 || n > len(data) {
					return false
				}
				data = data[n:]
				state = separator
				continue
			}
		}
		// End of a nonempty container, or an immediate close after
		// its opening delimiter. A comma never permits an empty value.
		if len(stack) == 0 {
			return false
		}
		stack = stack[:len(stack)-1]
		state = separator
		data = data[1:]
	}
	return state == separator && len(stack) == 0
}

// literal and quoted return a token's byte length, or zero on error.
// The enclosing grammar checks the separator after the token.
func literal(p []byte) int {
	if len(p) == 0 {
		return 0
	}
	switch p[0] {
	case '"':
		return quoted(p)
	case 'n':
		if len(p) >= 4 && string(p[:4]) == "null" {
			return 4
		}
	case 't':
		if len(p) >= 4 && string(p[:4]) == "true" {
			return 4
		}
	case 'f':
		if len(p) >= 5 && string(p[:5]) == "false" {
			return 5
		}
	default:
		return number(p)
	}
	return 0
}

// Like the v1 scanner, validate escapes and control bytes but allow
// invalid UTF-8 and unpaired UTF-16 surrogates in quoted strings.
func quoted(p []byte) int {
	if len(p) == 0 || p[0] != '"' {
		return 0
	}
	size := len(p)
	p = p[1:]
	// Skip whole words until a byte might be a control character,
	// a quote or a backslash. Subtraction sets the high bit of the
	// first byte below the threshold. A borrow can affect later
	// bytes, so check the entire matching word in the scalar loop.
	const ones = 0x0101010101010101
	for len(p) >= 8 {
		w := binary.LittleEndian.Uint64(p)
		q := w ^ ('"' * ones)
		b := w ^ ('\\' * ones)
		controls := (w - ' '*ones) &^ w
		quotes := (q - ones) &^ q
		slashes := (b - ones) &^ b
		if (controls|quotes|slashes)&(ones<<7) != 0 {
			break
		}
		p = p[8:]
	}
	escape := false
	hex := 0
	for i, c := range p {
		switch {
		case hex != 0:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return 0
			}
			hex--
		case escape:
			escape = false
			switch c {
			case 'u':
				hex = 4
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			default:
				return 0
			}
		case c == '"':
			return size - len(p) + i + 1
		case c == '\\':
			escape = true
		case c < ' ':
			return 0
		}
	}
	return 0
}

// digits returns the length of the longest prefix of decimal digits.
func digits(p []byte) int {
	for i, c := range p {
		if c < '0' || c > '9' {
			return i
		}
	}
	return len(p)
}

func number(p []byte) int {
	size := len(p)
	if len(p) > 0 && p[0] == '-' {
		p = p[1:]
	}
	if len(p) > 0 && p[0] == '0' {
		p = p[1:]
	} else {
		n := digits(p)
		if n == 0 {
			return 0
		}
		p = p[n:]
	}
	if len(p) > 0 && p[0] == '.' {
		p = p[1:]
		n := digits(p)
		if n == 0 {
			return 0
		}
		p = p[n:]
	}
	if len(p) > 0 && (p[0] == 'e' || p[0] == 'E') {
		p = p[1:]
		if len(p) > 0 && (p[0] == '+' || p[0] == '-') {
			p = p[1:]
		}
		n := digits(p)
		if n == 0 {
			return 0
		}
		p = p[n:]
	}
	return size - len(p)
}
