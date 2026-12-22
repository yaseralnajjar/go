// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command utf8to16 converts UTF-8 on stdin to UTF-16LE on stdout.
// As in a Go string range, each ill-formed byte produces U+FFFD.
package main

import (
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
)

func pack(words []uint16) []byte {
	p := make([]byte, 0, 2*len(words))
	for _, w := range words {
		p = append(p, byte(w), byte(w>>8))
	}
	return p
}

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(1, p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func output(blocks <-chan []rune, done chan<- bool) {
	ok := true
	for block := range blocks {
		if ok {
			words := utf16.Encode(block)
			p := pack(words)
			ok = write(p)
		}
	}
	done <- ok
}

func main() {
	blocks := make(chan []rune, 2)
	done := make(chan bool)
	go output(blocks, done)
	buf := make([]byte, 32767)
	var tail []byte
	for {
		n, err := syscall.Read(0, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			println("utf8to16: read failed")
			break
		}
		tail = append(tail, buf[:n]...)
		var block []rune
		i := 0
		for i < len(tail) {
			// At EOF every remaining byte belongs to the final block.
			if n != 0 && !utf8.FullRune(tail[i:]) {
				break
			}
			r, w := utf8.DecodeRune(tail[i:])
			block = append(block, r)
			i += w
		}
		blocks <- block
		if n == 0 {
			break
		}
		// Carry at most three bytes across the next read.
		left := copy(tail, tail[i:])
		tail = tail[:left]
	}
	close(blocks)
	if !<-done {
		println("utf8to16: write failed")
	}
}
