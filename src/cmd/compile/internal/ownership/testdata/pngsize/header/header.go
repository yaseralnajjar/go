// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package header reads PNG dimensions without decoding image data.
package header

import (
	"encoding/binary"
	"io"
	"syscall"
)

type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(fd), p)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

// Size reads through the height field of the first IHDR chunk.
// It does not validate the rest of the image or the checksum.
func Size(fd int) (width, height uint32, ok bool) {
	var buf [24]byte
	if _, err := io.ReadFull(descriptor(fd), buf[:]); err != nil {
		return 0, 0, false
	}
	const (
		signature = 0x89504e470d0a1a0a
		ihdr      = 0x49484452 // "IHDR"
	)
	if binary.BigEndian.Uint64(buf[:8]) != signature ||
		binary.BigEndian.Uint32(buf[8:12]) != 13 ||
		binary.BigEndian.Uint32(buf[12:16]) != ihdr {
		return 0, 0, false
	}
	w := binary.BigEndian.Uint32(buf[16:20])
	h := binary.BigEndian.Uint32(buf[20:])
	if w == 0 || h == 0 || w > 1<<31-1 || h > 1<<31-1 {
		return 0, 0, false
	}
	return w, h, true
}
