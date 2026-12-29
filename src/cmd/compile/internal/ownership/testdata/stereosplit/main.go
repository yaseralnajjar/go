// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command stereosplit separates interleaved 16-bit stereo PCM from stdin
// into two mono streams without changing the sample byte order.
//
//	stereosplit <stereo.pcm >left.pcm 3>right.pcm
package main

import "syscall"

// A short read may stop in the middle of a sample. Keep the incomplete
// frame in the low bytes of pending until all four bytes have arrived.
func split(p []byte, pending uint32, used uint) ([]byte, []byte, uint32, uint) {
	var left, right []byte
	for _, b := range p {
		pending |= uint32(b) << (used * 8)
		used++
		if used == 4 {
			left = append(left, byte(pending), byte(pending>>8))
			right = append(right, byte(pending>>16), byte(pending>>24))
			pending = 0
			used = 0
		}
	}
	return left, right, pending, used
}

func write(fd int, p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(fd, p)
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

func output(fd int, blocks <-chan []byte, done chan<- bool) {
	ok := true
	for b := range blocks {
		if ok {
			ok = write(fd, b)
		}
	}
	done <- ok
}

func main() {
	left := make(chan []byte, 2)
	right := make(chan []byte, 2)
	done := make(chan bool, 2)
	go output(1, left, done)
	go output(3, right, done)
	buf := make([]byte, 32768)
	var pending uint32
	var used uint
	for {
		n, err := syscall.Read(0, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			println("stereosplit: read failed")
			break
		}
		if n == 0 {
			if used != 0 {
				println("stereosplit: incomplete frame")
			}
			break
		}
		a, b, next, count := split(buf[:n], pending, used)
		pending, used = next, count
		left <- a
		right <- b
	}
	close(left)
	close(right)
	a, b := <-done, <-done
	if !a || !b {
		println("stereosplit: write failed")
	}
}
