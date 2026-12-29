// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type source struct{ left int }
type sink struct{ sum uint64 }

func (s *source) Read(b []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	for i := range b {
		b[i] = byte(i + s.left)
	}
	s.left--
	if s.left == 0 {
		return len(b), io.EOF
	}
	return len(b), nil
}

func (s *sink) Write(b []byte) (int, error) {
	for _, c := range b {
		s.sum += uint64(c)
	}
	return len(b), nil
}

func transfer() bool {
	var r source
	var w sink
	r.left = 32
	src := &r
	dst := &w
	n, err := io.Copy(dst, src)
	// Every 256 bytes contains one permutation of all byte values.
	return err == nil && n == 1<<20 && r.left == 0 && w.sum == (1<<19)*255
}

func main() {
	for range 16 {
		if !transfer() {
			return
		}
	}
	println("ok")
}
