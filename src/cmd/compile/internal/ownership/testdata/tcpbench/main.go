// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Exercise concurrent connections on a shared loopback listener.
package main

import (
	"syscall"

	"example.org/tcpbench/endpoint"
)

func accept(listener int) (accepted, remotePort int) {
	defer func() {
		if recover() != nil {
			accepted = -1
		}
	}()
	for {
		fd, remote, e := endpoint.Accept(listener)
		if e == syscall.EINTR {
			continue
		}
		if e != nil {
			return -1, 0
		}
		port := 0
		if addr, ok := remote.(*syscall.SockaddrInet4); ok {
			port = addr.Port
		}
		return fd, port
	}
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
	return transfer(fd)
}

func serve(listener int) int {
	total := 0
	for range connectionsPerWorker {
		fd, port := accept(listener)
		if fd < 0 {
			return -1
		}
		n := echo(fd, port)
		if err := syscall.Close(fd); err != nil {
			return -6
		}
		if n < 0 {
			return n
		}
		total += n
	}
	return total
}

func listen() int {
	fd, e := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if e != nil {
		return -1
	}

	var addr syscall.SockaddrInet4
	addr.Addr = [4]byte{127, 0, 0, 1}
	if e := syscall.Bind(fd, &addr); e != nil {
		syscall.Close(fd)
		return -1
	}
	if e := syscall.Listen(fd, 32); e != nil {
		syscall.Close(fd)
		return -1
	}
	port := endpoint.Port(fd)
	if port < 1 {
		syscall.Close(fd)
		return -1
	}
	println(port)
	return fd
}
