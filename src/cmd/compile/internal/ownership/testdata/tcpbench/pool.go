// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcppool

package main

import "sync"

var buffers = sync.Pool{New: func() any { return new([bufferSize]byte) }}

// Return the buffer on both EOF and I/O errors. Each handler has
// exclusive use of its storage until echoStream returns.
func transfer(fd int) int {
	b := buffers.Get().(*[bufferSize]byte)
	n := echoStream(fd, b[:])
	buffers.Put(b)
	return n
}
