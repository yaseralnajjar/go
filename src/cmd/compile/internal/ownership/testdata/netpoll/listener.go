// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Serve eight simultaneous connections and drain every handler before exit.
package main

import (
	"internal/poll"
	"syscall"
	"time"
)

func handle(fd int, done chan int) { done <- serve(fd) }

func main() {
	defer func() {
		if recover() != nil {
			println("accept panic")
		}
	}()
	l, e := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0)
	if e != nil {
		return
	}
	listener := &poll.FD{Sysfd: l, IsStream: true, ZeroReadIsEOF: true}
	if listener.Init("tcp", true) != nil {
		syscall.Close(l)
		return
	}
	defer listener.Close()
	if listener.SetReadDeadline(time.Now().Add(10*time.Second)) != nil {
		return
	}
	var addr syscall.SockaddrInet4
	addr.Addr = [4]byte{127, 0, 0, 1}
	if syscall.Bind(l, &addr) != nil || syscall.Listen(l, 16) != nil {
		return
	}
	sa, err := syscall.Getsockname(l)
	if err != nil {
		return
	}
	if ip, ok := sa.(*syscall.SockaddrInet4); ok {
		println(ip.Port)
	} else {
		return
	}
	done := make(chan int, 8)
	for range 8 {
		fd, peer, op, err := listener.Accept()
		if err != nil {
			println(op, err.Error())
			return
		}
		if ip, ok := peer.(*syscall.SockaddrInet4); ok {
			if ip.Port == 0 || ip.Addr[0] != 127 {
				syscall.Close(fd)
				return
			}
		} else {
			syscall.Close(fd)
			return
		}
		go handle(fd, done)
	}

	total := 0
	for range 8 {
		v := <-done
		if v < 0 {
			println(v)
			return
		}
		total += v
	}
	println(total)
}
