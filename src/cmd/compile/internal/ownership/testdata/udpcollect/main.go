// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/json"
	"io"
	"syscall"
)

// The collector reads one JSON value per UDP datagram and emits a
// receipt on stdout. Closing stdin stops the receiver. Run with pipes
// for stdin and stdout so the controller can drain and then shut down.
type receipt struct {
	Port      int  `json:"port"`
	Bytes     int  `json:"bytes"`
	Truncated bool `json:"truncated"`
	Valid     bool `json:"valid"`
}

type output int

func (fd output) Write(p []byte) (int, error) {
	for {
		n, err := syscall.Write(int(fd), p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n < len(p) {
			return n, io.ErrShortWrite
		}
		return n, nil
	}
}

func collect(fd int) int {
	if syscall.SetNonblock(fd, true) != nil {
		return -1
	}
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return -1
	}
	defer syscall.Close(ep)
	var interest syscall.EpollEvent
	interest.Events = syscall.EPOLLIN
	interest.Fd = int32(fd)
	if syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd, &interest) != nil {
		return -1
	}
	interest.Fd = int32(syscall.Stdin)
	if syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, syscall.Stdin, &interest) != nil {
		return -1
	}

	enc := json.NewEncoder(output(syscall.Stdout))
	events := make([]syscall.EpollEvent, 1)
	buf := make([]byte, 4096)
	total := 0
	for {
		count, err := syscall.EpollWait(ep, events, -1)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || count != 1 {
			return -1
		}
		if int(events[0].Fd) == syscall.Stdin {
			return total
		}
		n, from, err := syscall.Recvfrom(fd, buf, syscall.MSG_TRUNC)
		if err == syscall.EINTR || err == syscall.EAGAIN {
			continue
		}
		if err != nil || n < 0 {
			return -1
		}
		if src, ok := from.(*syscall.SockaddrInet4); ok {
			truncated := n > len(buf)
			valid := false
			if !truncated {
				valid = json.Valid(buf[:n])
			}
			if err := enc.Encode(receipt{src.Port, n, truncated, valid}); err != nil {
				return -1
			}
			total++
		}
	}
}

func receive(fd int, done chan int) {
	n := collect(fd)
	done <- n
}

func main() {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer syscall.Close(fd)
	var local syscall.SockaddrInet4
	local.Addr = [4]byte{127, 0, 0, 1}
	if syscall.Bind(fd, &local) != nil {
		return
	}
	addr, err := syscall.Getsockname(fd)
	if err != nil {
		return
	}
	if ip, ok := addr.(*syscall.SockaddrInet4); ok {
		println(ip.Port)
		done := make(chan int)
		go receive(fd, done)
		println(<-done)
	}
}
