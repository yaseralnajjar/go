// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"internal/poll"
	"io"
	"syscall"
	"time"
)

func main() {
	if syscall.SetNonblock(3, true) != nil || syscall.SetNonblock(4, true) != nil {
		return
	}
	a := &poll.FD{Sysfd: 3, IsStream: true, ZeroReadIsEOF: true}
	b := &poll.FD{Sysfd: 4, IsStream: true, ZeroReadIsEOF: true}
	if a.Init("tcp", true) != nil || b.Init("tcp", true) != nil {
		return
	}
	deadline := time.Now().Add(10 * time.Second)
	if a.SetDeadline(deadline) != nil || b.SetDeadline(deadline) != nil {
		return
	}
	done := make(chan int)
	go func() {
		p := make([]byte, 32768)
		total := 0
		for {
			n, e := a.Read(p)
			if e == io.EOF {
				break
			}
			if e != nil || n < 0 || n > len(p) {
				done <- -1
				return
			}
			m, w := b.Write(p[:n])
			if w != nil || m != n {
				done <- -2
				return
			}
			total += n
		}
		done <- total
	}()
	go func() {
		p := make([]byte, 32768)
		total := 0
		for {
			n, e := b.Read(p)
			if e == io.EOF {
				break
			}
			if e != nil || n < 0 || n > len(p) {
				done <- -1
				return
			}
			m, w := a.Write(p[:n])
			if w != nil || m != n {
				done <- -2
				return
			}
			total += n
		}
		done <- total
	}()
	println("ready")
	x := <-done
	y := <-done
	println(x+y, a.Close() == nil, b.Close() == nil)
}
