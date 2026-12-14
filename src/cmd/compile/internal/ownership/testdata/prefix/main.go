// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "internal/byteorder"

func main() {
	b := make([]byte, 8)
	byteorder.BEPutUint64(b, 0x0123456789abcdef)
	if byteorder.BEUint16(b) != 0x0123 || byteorder.LEUint32(b) != 0x67452301 {
		return
	}
	if byteorder.LEUint64(b) != 0xefcdab8967452301 {
		return
	}
	byteorder.LEPutUint16(b[2:4], 0x9080)
	if byteorder.BEUint32(b) != 0x01238090 {
		return
	}
	byteorder.LEPutUint32(b[4:], 0x10203040)
	if byteorder.BEUint64(b) != 0x0123809040302010 {
		return
	}
	println("pass")
}
