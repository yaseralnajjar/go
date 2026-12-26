// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpvectors

package main

import (
	"encoding/binary"
	"math"
)

type measurement struct {
	Magnitude int  `json:"magnitude"`
	Valid     bool `json:"valid"`
}

// Accept pairs of network-order binary64 coordinates. Round the
// distance to the nearest unit, breaking ties to even. A non-finite
// or out-of-range result has no integer representation on the wire.
func measure(x, y float64) measurement {
	d := math.RoundToEven(math.Hypot(x, y))
	if math.IsNaN(d) || d > math.MaxInt32 {
		return measurement{}
	}
	return measurement{int(d), true}
}

func decodeFrame(frame []byte) measurement {
	return measure(
		math.Float64frombits(binary.BigEndian.Uint64(frame[:8])),
		math.Float64frombits(binary.BigEndian.Uint64(frame[8:])),
	)
}
