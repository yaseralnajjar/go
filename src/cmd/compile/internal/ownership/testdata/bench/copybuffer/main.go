// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type source int
type sink struct{ bytes int }

const payload = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func (source) Read(p []byte) (int, error) {
	return copy(p, payload), io.EOF
}

func (s *sink) Write(p []byte) (int, error) {
	if len(p) != len(payload) || cap(p) != 128 || p[0] != '0' || p[63] != 'f' {
		return 0, io.ErrShortWrite
	}
	s.bytes += len(p)
	return len(p), nil
}

func main() {
	const rounds = 262144
	var dst sink
	w := &dst
	buf := make([]byte, 128)
	for range rounds {
		n, err := io.CopyBuffer(w, source(0), buf)
		if n != int64(len(payload)) || err != nil {
			return
		}
	}
	if dst.bytes == rounds*len(payload) && buf[63] == 'f' {
		println("ok")
	}
}
