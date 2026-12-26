// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Each record goes through exactly one of the optional and ordinary paths.
package main

import "io"

type direct int
type copied int

func (direct) Write(p []byte) (int, error) {
	return 0, io.ErrShortWrite
}

func (direct) WriteString(s string) (int, error) {
	if len(s) != 64 || s[0] != 'A' {
		return 0, io.ErrClosedPipe
	}
	return len(s), nil
}

func (copied) Write(p []byte) (int, error) {
	if len(p) != 64 || p[0] != 'A' {
		return 0, io.ErrShortBuffer
	}
	return len(p), nil
}

func send(s string) bool {
	n, err := io.WriteString(copied(0), s)
	if err != nil || n != len(s) {
		return false
	}
	n, err = io.WriteString(direct(0), s)
	return n == len(s) && err == nil
}

func main() {
	const block = "ABCDEFGH01234567"
	for range 32768 {
		if !send(block + block + block + block) {
			return
		}
	}
	println("ok")
}
