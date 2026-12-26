// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpbuffered || tcppeek || tcplines || tcpcollect || tcprecords || tcpjson || tcptext || tcplatin1 || tcpmetrics || tcppaths || tcpnormalize || tcpvectors || tcptelemetry || tcpendpoints || tcpdigest

package main

import (
	"io"
	"syscall"

	"example.org/tcpbench/stream"
)

// A descriptor adapts the socket calls to the io.Reader and io.Writer
// contracts. A failed syscall can return -1. Neither interface can.
type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	return stream.Read(int(fd), p)
}

func (fd descriptor) Write(p []byte) (int, error) {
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
