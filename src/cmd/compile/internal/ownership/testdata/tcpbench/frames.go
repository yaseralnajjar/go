// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpframes

package main

import (
	"example.org/tcpbench/codec"
	"example.org/tcpbench/frame"
)

func payloadSize(p []byte) int {
	b := frame.New(p, bufferSize)
	n := copy(frame.Destination(b), frame.Source(b))
	*b.Processed = codec.Size(frame.Destination(b)[:n], 0)
	symbols, width := codec.Histogram(frame.Destination(b)[:n])
	if symbols != n || width != *b.Processed {
		return -7
	}
	return *b.Processed
}
