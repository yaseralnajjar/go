// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpvectors

package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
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

func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	enc := json.NewEncoder(descriptor(fd))
	const size = 16
	total := 0
	for {
		// Decode directly from the reader's buffer. Only the
		// coordinates survive Discard, which ends the borrow.
		frame, err := r.Peek(size)
		if err == io.EOF {
			return total + len(frame)
		}
		if err != nil || len(frame) != size {
			return -4
		}
		x := math.Float64frombits(binary.BigEndian.Uint64(frame[:8]))
		y := math.Float64frombits(binary.BigEndian.Uint64(frame[8:]))
		n, err := r.Discard(size)
		if err != nil || n != size {
			return -4
		}
		total += n
		if err := enc.Encode(measure(x, y)); err != nil {
			return -5
		}
	}
}
