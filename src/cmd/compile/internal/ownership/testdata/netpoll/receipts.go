// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Read framed requests and return JSON receipts on the same socket.
package main

import (
	"bufio"
	"encoding/json"
	"internal/poll"
	"io"
	"sync"
	"syscall"
	"time"
)

type counter struct {
	mu sync.Mutex
	n  int
}

var requests counter

func (c *counter) next() int {
	c.mu.Lock()
	c.n++
	n := c.n
	c.mu.Unlock()
	return n
}

type receipt struct {
	Request int
	Total   int
	Size    int
}

func serve(fd int) int {
	f := &poll.FD{Sysfd: fd, IsStream: true, ZeroReadIsEOF: true}
	if f.Init("tcp", true) != nil {
		syscall.Close(fd)
		return -2
	}
	defer f.Close()
	if f.SetDeadline(time.Now().Add(10*time.Second)) != nil {
		return -3
	}
	r := bufio.NewReaderSize(f, 256)
	enc := json.NewEncoder(f)
	total := 0
	for {
		line, e := r.ReadBytes('\n')
		if e == io.EOF && len(line) == 0 {
			break
		}
		if e != nil && e != io.EOF {
			return -4
		}
		total += len(line)
		if enc.Encode(receipt{requests.next(), total, len(line)}) != nil {
			return -5
		}
	}
	return total
}
