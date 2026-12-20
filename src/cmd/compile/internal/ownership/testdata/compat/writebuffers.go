// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"io"
	"strings"
)

func write(w io.Writer, s string) (int, error) {
	return io.WriteString(w, s)
}

func main() {
	var b bytes.Buffer
	var s strings.Builder
	for range 128 {
		if n, err := write(&b, "π"); err != nil || n != 2 {
			return
		}
	}
	text := b.String()
	b.Reset()
	n, err := write(&s, text)
	result := s.String()
	if err == nil && n == 256 && result == text && b.Len() == 0 {
		println("ok")
	}
}
