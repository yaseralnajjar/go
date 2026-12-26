// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command htmlescape escapes standard input as HTML text. It treats
// non-ASCII bytes as opaque so a split UTF-8 sequence passes through.
package main

import (
	"strings"
	"syscall"
)

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func main() {
	buf := make([]byte, 4096)
	var b strings.Builder
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			println("htmlescape: read failed")
			return
		}
		if n == 0 {
			return
		}
		b.Reset()
		b.Grow(n)
		for _, c := range buf[:n] {
			switch c {
			case '&':
				b.WriteString("&amp;")
			case '<':
				b.WriteString("&lt;")
			case '>':
				b.WriteString("&gt;")
			case '"':
				b.WriteString("&#34;")
			case '\'':
				b.WriteString("&#39;")
			default:
				b.WriteByte(c)
			}
		}
		s := b.String()
		if !write([]byte(s)) {
			println("htmlescape: write failed")
			return
		}
	}
}
