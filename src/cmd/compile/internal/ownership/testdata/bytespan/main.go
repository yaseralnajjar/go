// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command bytespan prints the size and byte range of a stream.
package main

import (
	"slices"
	"syscall"
)

func main() {
	data := make([]byte, 32768)
	lo, hi := byte(255), byte(0)
	total := int64(0)
	for {
		n, err := syscall.Read(syscall.Stdin, data)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			println(err.Error())
			return
		}
		if n == 0 {
			break
		}
		b := data[:n]
		lo = min(lo, slices.Min(b))
		hi = max(hi, slices.Max(b))
		total += int64(n)
	}
	if total == 0 {
		println("empty")
		return
	}
	println(total, lo, hi)
}
