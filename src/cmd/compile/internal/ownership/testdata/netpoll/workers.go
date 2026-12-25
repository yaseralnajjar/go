// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command workers serves streams on independent accepted sockets.
package main

import (
	"internal/poll"
	"io"
	"syscall"
	"time"
)

func handle(fd int, done chan int) { done <- echo(fd) }

func echo(fd int) int {
	f := &poll.FD{Sysfd: fd, IsStream: true, ZeroReadIsEOF: true}
	if f.Init("tcp", true) != nil {
		syscall.Close(fd)
		return -2
	}
	defer f.Close()
	if f.SetDeadline(time.Now().Add(10*time.Second)) != nil {
		return -3
	}
	p := make([]byte, 32768)
	total := 0
	for {
		n, e := f.Read(p)
		if e == io.EOF {
			break
		}
		if e != nil || n < 0 || n > len(p) {
			return -4
		}
		m, w := f.Write(p[:n])
		if w != nil || m != n {
			return -5
		}
		total += n
	}
	return total
}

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
