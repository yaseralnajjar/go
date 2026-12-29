// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcptelemetry

package main

import (
	"encoding/binary"

	"example.org/tcpbench/telemetry"
)

type counters struct {
	Received uint32 `unit:"bytes"`
	Requests uint32 `unit:"requests"`
	Sent     uint32 `unit:"bytes"`
	Retries  uint32 `unit:"requests"`
}

type measurement struct {
	Bytes    uint64 `json:"bytes"`
	Requests uint64 `json:"requests"`
}

func decodeFrame(frame []byte) measurement {
	c := counters{
		Received: binary.BigEndian.Uint32(frame[:4]),
		Requests: binary.BigEndian.Uint32(frame[4:8]),
		Sent:     binary.BigEndian.Uint32(frame[8:12]),
		Retries:  binary.BigEndian.Uint32(frame[12:]),
	}
	return measurement{telemetry.Sum(c, "bytes"), telemetry.Sum(c, "requests")}
}
