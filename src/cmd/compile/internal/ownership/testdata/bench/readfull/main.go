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

func main() {
	const rounds = 1 << 17
	const width = 8
	c := new(cursor)
	c.left = rounds*width + 3
	var r io.Reader = c
	var b [width]byte
	for i := range rounds {
		n, err := io.ReadFull(r, b[:])
		if n != width || err != nil {
			return
		}
		for j, v := range b {
			if v != byte((rounds-i)*width+2-j) {
				return
			}
		}
	}
	n, err := io.ReadFull(r, b[:])
	if n == 3 && err == io.ErrUnexpectedEOF && b[0] == 2 && b[2] == 0 {
		println("ok")
	}
}
