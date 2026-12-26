// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type source struct{ blocks int }

func (s *source) Read(p []byte) (int, error) {
	if len(p) != 8192 {
		return 0, io.ErrShortBuffer
	}
	for i := range p {
		p[i] = byte(i + s.blocks)
	}
	s.blocks--
	if s.blocks == 0 {
		return len(p), io.EOF
	}
	return len(p), nil
}

func transfer() bool {
	var s source
	s.blocks = 128
	n, err := io.Copy(io.Discard, &s)
	return err == nil && n == 1<<20 && s.blocks == 0
}

func main() {
	for range 16 {
		if !transfer() {
			return
		}
	}
	println("ok")
}
