// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !tcpgroups && !tcpqueued && !tcphandlers

package main

import (
	"syscall"
	"time"
)

const connectionsPerWorker = 256

func worker(listener int, done chan int) { done <- serve(listener) }

func main() {
	fd := listen()
	if fd < 0 {
		return
	}
	defer syscall.Close(fd)
	done := make(chan int, 4)
	for range 4 {
		go worker(fd, done)
	}
	total := 0
	for range 4 {
		select {
		case x := <-done:
			total += x
		case <-time.After(10 * time.Second):
			return
		}
	}
	println(total)
}
