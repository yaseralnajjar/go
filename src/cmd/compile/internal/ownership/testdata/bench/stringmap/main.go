// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Count a rotating set of immutable keys. Include a repeated prefix,
// different lengths, an empty key and embedded zero bytes.
func label(i int) string {
	switch i & 15 {
	case 0:
		return ""
	case 1:
		return "task"
	case 2:
		return "task-queue"
	case 3:
		return "task-queue-latency"
	case 4:
		return "channel"
	case 5:
		return "channel-send"
	case 6:
		return "channel-receive"
	case 7:
		return "channel-close"
	case 8:
		return "msg"
	case 9:
		return "msg\x00"
	case 10:
		return "msg\x00id"
	case 11:
		return "bytes-in"
	case 12:
		return "bytes-out"
	case 13:
		return "requests"
	case 14:
		return "errors"
	default:
		return "retries"
	}
}

func main() {
	const n = 1_000_000
	m := make(map[string]int)
	for i := range n {
		m[label(i)]++
	}
	if len(m) != 16 {
		return
	}
	for i := range 16 {
		if m[label(i)] != n/16 {
			return
		}
	}
	println("ok")
}
