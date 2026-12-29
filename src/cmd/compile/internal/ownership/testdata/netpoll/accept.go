// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"internal/poll"
	"syscall"
	"time"
)

// Deadlines and Close must interrupt a pending accept, including
// callers waiting for another goroutine to release the read side.
func main() {
	defer func() {
		if recover() != nil {
			println("accept panic")
		}
	}()
	l, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return
	}
	var addr syscall.SockaddrInet4
	addr.Addr = [4]byte{127, 0, 0, 1}
	f := &poll.FD{Sysfd: l, IsStream: true, ZeroReadIsEOF: true}
	if syscall.Bind(l, &addr) != nil || syscall.Listen(l, 8) != nil || f.Init("tcp", true) != nil {
		syscall.Close(l)
		return
	}
	if f.SetReadDeadline(time.Now().Add(-time.Second)) != nil {
		return
	}
	n, sa, op, e := f.Accept()
	if n != -1 || sa != nil || op != "" || e != poll.ErrDeadlineExceeded || f.SetReadDeadline(time.Time{}) != nil {
		return
	}

	done := make(chan bool)
	go func() {
		defer func() {
			if recover() != nil {
				println("accept panic")
			}
		}()
		n, sa, op, e := f.Accept()
		done <- n == -1 && sa == nil && (op == "accept4" || op == "") && e == poll.ErrDeadlineExceeded
	}()
	time.Sleep(time.Millisecond)
	if f.SetReadDeadline(time.Now().Add(time.Millisecond)) != nil {
		return
	}
	ok := <-done
	if !ok || f.SetReadDeadline(time.Time{}) != nil {
		return
	}
	for range 4 {
		go func() {
			defer func() {
				if recover() != nil {
					println("accept panic")
				}
			}()
			n, sa, _, e := f.Accept()
			done <- n == -1 && sa == nil && e == poll.ErrNetClosing
		}()
	}
	time.Sleep(time.Millisecond)
	ok = f.Close() == nil
	for range 4 {
		v := <-done
		ok = ok && v
	}
	fd, peer, name, status := f.Accept()
	println(ok && fd == -1 && peer == nil && name == "" && status == poll.ErrNetClosing)
}
