// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command bytefreq prints the decimal byte value and frequency of
// each byte present in standard input, in ascending order.
package main

import (
	"strconv"
	"syscall"
)

const workers = 4

type block struct {
	data [8192]byte
	n    int
}

type histogram [256]uint64

func count(in <-chan *block, stop <-chan bool, out chan<- *histogram) {
	h := new(histogram)
loop:
	for {
		select {
		case <-stop:
			break loop
		case b, ok := <-in:
			if !ok {
				break loop
			}
			for i := range b.data {
				if i == b.n {
					break
				}
				h[b.data[i]]++
			}
		}
	}
	out <- h
}

func read(fd int, in chan<- *block, stop chan<- bool, done chan<- bool) {
	failed := false
	for {
		b := new(block)
		n, err := syscall.Read(fd, b.data[:])
		if err != nil {
			failed = true
			close(stop)
			break
		}
		if n == 0 {
			break
		}
		b.n = n
		in <- b
	}
	close(in)
	done <- failed
}

func main() {
	in := make(chan *block, workers)
	stop := make(chan bool)
	out := make(chan *histogram, workers)
	for range workers {
		go count(in, stop, out)
	}
	done := make(chan bool)
	go read(syscall.Stdin, in, stop, done)
	failed := <-done
	var total histogram
	for range workers {
		h := <-out
		for i := range total {
			total[i] += h[i]
		}
	}
	if failed {
		println("bytefreq: read failed")
		return
	}
	row := make([]byte, 0, 32)
	for i, n := range total {
		if n == 0 {
			continue
		}
		row = row[:0]
		row = strconv.AppendInt(row, int64(i), 10)
		row = append(row, ' ')
		row = strconv.AppendUint(row, n, 10)
		row = append(row, '\n')
		written, err := syscall.Write(syscall.Stdout, row)
		if err != nil || written != len(row) {
			println("bytefreq: write failed")
			return
		}
	}
}
