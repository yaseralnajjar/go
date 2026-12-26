// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "syscall"

// Keep independent epoll instances idle during channel traffic.
// Main blocks in the kernel until every epoll user has seen its event.
const (
	count    = 64
	messages = 16000
)

func wait(ready, done chan int) {
	ep, err := syscall.EpollCreate(1)
	if err != nil {
		ready <- -1
		return
	}
	defer syscall.Close(ep)
	b := make([]syscall.EpollEvent, 1)
	ready <- ep
	for {
		n, err := syscall.EpollWait(ep, b, -1)
		if err == syscall.EINTR {
			continue
		}
		if err == nil && n == 1 && b[0].Fd == 7 {
			done <- 1
		} else {
			done <- 0
		}
		return
	}
}

func send(c chan int) {
	for i := range messages {
		c <- i
	}
}

func pump(fd int, ready, done, traffic chan int) {
	defer syscall.Close(fd)
	var fds [count]int
	for i := range count {
		fds[i] = <-ready
		if fds[i] < 0 {
			return
		}
	}
	for i := range messages {
		if <-traffic != i {
			return
		}
	}
	var event syscall.EpollEvent
	event.Events = syscall.EPOLLOUT
	event.Fd = 7
	for i := range count {
		if syscall.EpollCtl(fds[i], syscall.EPOLL_CTL_ADD, fd, &event) != nil {
			return
		}
	}
	total := 0
	for range count {
		total += <-done
	}
	syscall.Write(fd, []byte{byte(total)})
}

func main() {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return
	}
	defer syscall.Close(pair[0])
	done := make(chan int, count)
	ready := make(chan int, count)
	traffic := make(chan int)
	for range count {
		go wait(ready, done)
	}
	go send(traffic)
	go pump(pair[1], ready, done, traffic)
	b := make([]byte, 8)
	for {
		n, err := syscall.Read(pair[0], b)
		if err == syscall.EINTR {
			continue
		}
		if n == 1 && err == nil && b[0] == count {
			println("ok")
		}
		break
	}
}
