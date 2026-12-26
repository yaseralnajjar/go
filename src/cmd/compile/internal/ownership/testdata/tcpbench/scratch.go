// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !tcppool && !tcpbuffered && !tcppeek && !tcplines && !tcpcollect && !tcprecords && !tcpjson && !tcptext && !tcplatin1 && !tcpmetrics && !tcppaths && !tcpnormalize && !tcpvectors && !tcptelemetry && !tcpendpoints && !tcpdigest

package main

func transfer(fd int) int {
	p := make([]byte, bufferSize)
	return echoStream(fd, p)
}
