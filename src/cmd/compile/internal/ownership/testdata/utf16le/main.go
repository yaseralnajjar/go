// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command utf16le converts UTF-16LE on stdin to UTF-8 on stdout.
// It preserves a leading BOM and replaces malformed units with U+FFFD.
package main

import (
	"syscall"
	"unicode/utf16"
)

// A read can split a code unit or a surrogate pair. Hold the low byte
// and a possible leading surrogate until the next unit is complete.
type pending struct {
	high uint16
	low  byte
	odd  bool
}

func unpack(p []byte, tail pending) ([]uint16, pending) {
	var words []uint16
	for _, b := range p {
		if !tail.odd {
			tail.low = b
			tail.odd = true
			continue
		}
		unit := uint16(b)<<8 | uint16(tail.low)
		tail.odd = false
		if tail.high != 0 {
			words = append(words, tail.high)
			tail.high = 0
		}
		if 0xd800 <= unit && unit <= 0xdbff {
			tail.high = unit
		} else {
			words = append(words, unit)
		}
	}
	return words, tail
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

func output(blocks <-chan []uint16, done chan<- bool) {
	ok := true
	for words := range blocks {
		if ok {
			runes := utf16.Decode(words)
			text := string(runes)
			ok = write([]byte(text))
		}
	}
	done <- ok
}

func main() {
	blocks := make(chan []uint16, 2)
	done := make(chan bool)
	go output(blocks, done)
	buf := make([]byte, 32767)
	var tail pending
	for {
		n, err := syscall.Read(0, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			println("utf16le: read failed")
			break
		}
		if n == 0 {
			var last []uint16
			if tail.high != 0 {
				last = append(last, tail.high)
			}
			if tail.odd {
				last = append(last, 0xfffd)
			}
			blocks <- last
			break
		}
		words, next := unpack(buf[:n], tail)
		tail = next
		blocks <- words
	}
	close(blocks)
	if !<-done {
		println("utf16le: write failed")
	}
}
