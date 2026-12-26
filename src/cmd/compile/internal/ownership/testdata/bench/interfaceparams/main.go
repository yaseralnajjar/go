// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type cursor struct{ left int }

//go:noinline
func (c *cursor) Read(buf []byte) (int, error) {
	if c.left == 0 {
		return 0, io.EOF
	}
	if len(buf) == 0 {
		return 0, io.ErrShortBuffer
	}
	c.left--
	buf[0] = byte(c.left)
	return 1, nil
}

//go:noinline
func read(r io.Reader, b []byte) (int, error) { return r.Read(b) }

//go:noinline
func forward(b []byte, r io.Reader) (int, error) { return read(r, b) }

func main() {
	const rounds = 1 << 20
	c := new(cursor)
	c.left = rounds
	var r io.Reader = c
	var b [1]byte
	for i := range rounds {
		n, err := forward(b[:], r)
		if n != 1 || err != nil || b[0] != byte(rounds-i-1) {
			return
		}
	}
	n, err := forward(b[:], r)
	if n == 0 && err == io.EOF {
		println("ok")
	}
}
