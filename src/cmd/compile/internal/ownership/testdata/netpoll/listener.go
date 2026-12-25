// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Serve eight simultaneous connections and drain every handler before exit.
package main

import "syscall"

func handle(fd int, done chan int) { done <- serve(fd) }

func accept(l int) (fd int) {
	defer func() {
		if recover() != nil {
			fd = -1
		}
	}()
	for {
		n, _, e := syscall.Accept4(l, syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC)
		if e == syscall.EINTR {
			continue
		}
		if e != nil {
			return -1
		}
		return n
	}
}

func main() {
	l, e := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if e != nil {
		return
	}
	defer syscall.Close(l)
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
		fd := accept(l)
		if fd < 0 {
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
