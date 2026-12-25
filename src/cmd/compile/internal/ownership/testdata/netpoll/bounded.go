// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Read fixed-size frames including a short final frame.
// The same descriptor carries JSON replies.
package main

import (
	"encoding/json"
	"internal/poll"
	"io"
	"syscall"
	"time"
)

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
	enc := json.NewEncoder(f)
	total := 0
	buf := make([]byte, 256)
	for {
		r := io.LimitReader(f, 1024)
		size := 0
		for {
			n, e := r.Read(buf)
			size += n
			if e == io.EOF {
				break
			}
			if e != nil {
				return -4
			}
		}
		if size == 0 {
			break
		}
		total += size
		if enc.Encode(receipt{requests.next(), total, size}) != nil {
			return -5
		}
	}
	return total
}
