// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !tcpbuffered && !tcppeek && !tcplines && !tcpcollect && !tcprecords && !tcpjson && !tcptext && !tcplatin1 && !tcpmetrics && !tcppaths && !tcpnormalize && !tcpvectors && !tcptelemetry && !tcpendpoints && !tcpdigest

package main

import "syscall"

// Only the bytes returned by Read belong to this connection.
func echoStream(fd int, p []byte) int {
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
