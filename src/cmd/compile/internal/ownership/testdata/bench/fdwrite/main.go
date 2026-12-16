// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "syscall"

// Keep each write at PIPE_BUF or smaller so the output check can
// receive exactly one full block per write on a blocking Linux pipe.
func main() {
	b := make([]byte, 4096)
	for i := range 1024 {
		for j := range b {
			b[j] = byte(i + j)
		}
		n, err := syscall.Write(syscall.Stderr, b)
		if err != nil || n != len(b) {
			return
		}
	}
}
