// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Four workers accept and echo a fixed number of connections each.
package main

import (
	"syscall"
	"time"

	"example.org/tcpbench/endpoint"
)

func accept(listener int) (accepted, remotePort int) {
	defer func() {
		if recover() != nil {
			accepted = -1
		}
	}()
	fd, remote, e := endpoint.Accept(listener)
	if e != nil {
		return -1, 0
	}
	port := 0
	if addr, ok := remote.(*syscall.SockaddrInet4); ok {
		port = addr.Port
	}
	return fd, port
}

const bufferSize = 4097

func echo(fd, port int) int {
	sa, err := syscall.Getpeername(fd)
	if err != nil || port == 0 {
		return -2
	}
	if ip, ok := sa.(*syscall.SockaddrInet4); ok {
		if ip.Port != port || ip.Addr[0] != 127 {
			return -3
		}
	} else {
		return -3
	}
	p := make([]byte, bufferSize)
	total := 0
	for {
		n, e := syscall.Read(fd, p)
		if e == syscall.EINTR {
			continue
		}
		if e != nil {
			return -4
		}
		if n == 0 {
			break
		}
		payload := p[:n]
		total += payloadSize(payload)
		for len(payload) != 0 {
			sent, w := syscall.Write(fd, payload)
			if w == syscall.EINTR {
				continue
			}
			if w != nil || sent <= 0 || sent > len(payload) {
				return -5
			}
			payload = payload[sent:]
		}
	}
	return total
}

func worker(listener int, done chan int) {
	total := 0
	for range 256 {
		fd, port := accept(listener)
		if fd < 0 {
			done <- -1
			return
		}
		n := echo(fd, port)
		if err := syscall.Close(fd); err != nil {
			done <- -6
			return
		}
		if n < 0 {
			done <- n
			return
		}
		total += n
	}
	done <- total
}

func main() {
	fd, e := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if e != nil {
		return
	}
	defer syscall.Close(fd)
	var addr syscall.SockaddrInet4
	addr.Addr = [4]byte{127, 0, 0, 1}
	if e := syscall.Bind(fd, &addr); e != nil {
		return
	}
	if e := syscall.Listen(fd, 32); e != nil {
		return
	}
	port := endpoint.Port(fd)
	if port < 1 {
		return
	}
	println(port)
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
