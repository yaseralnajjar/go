// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// A line leaves a matching input prefix in place. It allocates a byte
// buffer only after the first difference.
type line struct {
	input string
	buf   []byte
	n     int
}

func (l *line) put(c byte) {
	if l.buf == nil {
		if l.n < len(l.input) && l.input[l.n] == c {
			l.n++
			return
		}
		l.buf = make([]byte, len(l.input))
		copy(l.buf, l.input[:l.n])
	}
	l.buf[l.n] = c
	l.n++
}

func (l *line) text() string {
	if l.buf == nil {
		return l.input[:l.n]
	}
	return string(l.buf[:l.n])
}

// Fold horizontal whitespace in an unquoted field value.
func fold(s string) string {
	out := line{input: s}
	blank := true
	for i := range len(s) {
		c := s[i]
		if c == ' ' || c == '\t' {
			if blank {
				continue
			}
			blank = true
			c = ' '
		} else {
			blank = false
		}
		out.put(c)
	}
	if blank && out.n > 0 {
		out.n--
	}
	return out.text()
}

func main() {
	const rounds = 32768
	count := 0
	for range rounds {
		a := fold("application/json; charset=utf-8")
		b := fold(" \tapplication/json;   \tcharset=utf-8 ")
		c := fold("application/json;   charset=utf-8")
		if a == "application/json; charset=utf-8" && a == b && b == c {
			count++
		}
	}
	if count == rounds {
		println("ok")
	}
}
