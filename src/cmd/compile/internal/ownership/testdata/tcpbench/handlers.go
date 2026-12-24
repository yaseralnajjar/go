// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers

package main

import (
	"syscall"
	"time"
)

const (
	connectionsPerWorker = 1
	requests             = 1024
)

// Each accepted descriptor belongs to exactly one handler. Publish its
// byte count only after flushing the stream and closing the connection.
func handle(fd, port int, result chan<- int) {
	n := echo(fd, port)
	if err := syscall.Close(fd); err != nil {
		n = -6
	}
	result <- n
}

func acceptAll(listener int, result chan<- int) {
	for range requests {
		fd, port := accept(listener)
		if fd < 0 {
			result <- -1
			return
		}
		go handle(fd, port, result)
	}
}

func main() {
	listener := listen()
	if listener < 0 {
		return
	}
	defer syscall.Close(listener)
	result := make(chan int, 8)
	go acceptAll(listener, result)
	total := 0
	for range requests {
		select {
		case n := <-result:
			if n < 0 {
				return
			}
			total += n
		case <-time.After(10 * time.Second):
			return
		}
	}
	println(total)
}
