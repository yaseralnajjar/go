// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type cursor struct{ next byte }

//go:noinline
func (r *cursor) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	b[0] = r.next
	r.next++
	return 1, nil
}

type marker int

//go:noinline
func (marker) Read(b []byte) (int, error) {
	return copy(b, "abcd"), io.EOF
}

func main() {
	const rounds = 1 << 17
	src := new(cursor)
	var r io.Reader = src
	var b [4]byte
	for i := range rounds {
		n, e := io.ReadFull(r, b[:])
		if n != 4 || e != nil || b[0] != byte(4*i) || b[3] != byte(4*i+3) {
			return
		}
		n, e = io.ReadFull(marker(1), b[:])
		if n != 4 || e != nil || b[0] != 'a' || b[3] != 'd' {
			return
		}
	}
	if src.next == 0 {
		println("ok")
	}
}
