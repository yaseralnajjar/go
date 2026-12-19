// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type data byte
type end struct{}

//go:noinline
func (b data) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, io.ErrShortBuffer
	}
	p[0] = byte(b)
	return 1, nil
}

//go:noinline
func (end) Read(p []byte) (int, error) {
	return 0, io.EOF
}

func main() {
	const rounds = 1 << 20
	var r io.Reader = end{}
	var buf [1]byte
	total, eof := 0, 0
	for i := range rounds {
		if i&3 == 3 {
			r = end{}
		} else {
			r = data(1 + i&3)
		}
		n, err := r.Read(buf[:])
		if err == io.EOF {
			if n != 0 || i&3 != 3 {
				return
			}
			eof++
			continue
		}
		if err != nil || n != 1 || buf[0] != byte(1+i&3) {
			return
		}
		total += int(buf[0])
	}
	if total == 6*(rounds/4) && eof == rounds/4 {
		println("ok")
	}
}
