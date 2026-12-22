// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command jsoncheck validates a single JSON document on standard input.
package main

import (
	"io"
	"syscall"
)

type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(fd), p)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

func space(p []byte, i int) int {
	for i >= 0 && i < len(p) {
		switch p[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// quoted returns the size of a complete JSON string, or zero on error.
func quoted(p []byte) int {
	if len(p) == 0 || p[0] != '"' {
		return 0
	}
	escaped := false
	hex := 0
	for i, c := range p[1:] {
		if hex > 0 {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return 0
			}
			hex--
		} else if escaped {
			switch c {
			case 'u':
				hex = 4
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			default:
				return 0
			}
			escaped = false
		} else if c == '"' {
			return i + 2
		} else if c == '\\' {
			escaped = true
		} else if c < ' ' {
			return 0
		}
	}
	return 0
}

func digits(p []byte, i int) int {
	for i >= 0 && i < len(p) && p[i] >= '0' && p[i] <= '9' {
		i++
	}
	return i
}

func number(p []byte) int {
	i := 0
	if len(p) > 0 && p[0] == '-' {
		i++
	}
	if i < 0 || i >= len(p) {
		return 0
	}
	if p[i] == '0' {
		i++
	} else {
		end := digits(p, i)
		if end <= i {
			return 0
		}
		i = end
	}
	if i >= 0 && i < len(p) && p[i] == '.' {
		i++
		end := digits(p, i)
		if end <= i {
			return 0
		}
		i = end
	}
	if i >= 0 && i < len(p) && (p[i] == 'e' || p[i] == 'E') {
		i++
		if i >= 0 && i < len(p) && (p[i] == '+' || p[i] == '-') {
			i++
		}
		end := digits(p, i)
		if end <= i {
			return 0
		}
		i = end
	}
	return i
}

// value parses one value at the beginning of p. A child receives a
// suffix after its parent's opening delimiter, even for the first item.
func value(p []byte, depth int) int {
	if len(p) == 0 {
		return 0
	}
	close := byte(']')
	switch p[0] {
	case '"':
		return quoted(p)
	case 'n':
		if len(p) >= 4 && string(p[:4]) == "null" {
			return 4
		}
		return 0
	case 't':
		if len(p) >= 4 && string(p[:4]) == "true" {
			return 4
		}
		return 0
	case 'f':
		if len(p) >= 5 && string(p[:5]) == "false" {
			return 5
		}
		return 0
	case '{':
		close = '}'
	case '[':
	default:
		return number(p)
	}
	if depth >= 10000 {
		return 0
	}
	return container(p[1:], close, depth+1)
}

// container starts after the opening delimiter. The parent's opening
// byte has already been consumed, even when the first child starts at 0.
func container(q []byte, close byte, depth int) int {
	i := space(q, 0)
	if i >= 0 && i < len(q) && q[i] == close {
		return i + 2
	}
	for i >= 0 && i < len(q) {
		if close == '}' {
			k := quoted(q[i:])
			if k <= 0 || k > len(q)-i {
				return 0
			}
			i = space(q, i+k)
			if i < 0 || i >= len(q) || q[i] != ':' {
				return 0
			}
			i = space(q, i+1)
		}
		if i < 0 || i >= len(q) {
			return 0
		}
		n := value(q[i:], depth)
		if n <= 0 || n > len(q)-i {
			return 0
		}
		i = space(q, i+n)
		if i < 0 || i >= len(q) {
			return 0
		}
		if q[i] == close {
			return i + 2
		}
		if q[i] != ',' {
			return 0
		}
		i = space(q, i+1)
	}
	return 0
}

func valid(p []byte) bool {
	i := space(p, 0)
	if i < 0 || i >= len(p) {
		return false
	}
	n := value(p[i:], 0)
	return n > 0 && n <= len(p)-i && space(p, i+n) == len(p)
}

func main() {
	src, err := io.ReadAll(descriptor(syscall.Stdin))
	if err != nil {
		println("jsoncheck: read failed")
		return
	}
	if valid(src) {
		println("valid")
	} else {
		println("invalid")
	}
}
