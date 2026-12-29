// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package packet builds independent storage for two adjacent messages.
package packet

type Packet struct {
	Sequence *int
	Data     []byte
	Next     *Packet
}

func Pair(first, second int) *Packet {
	return &Packet{
		Sequence: new(first),
		Data:     make([]byte, 64),
		Next:     &Packet{Sequence: new(second), Data: make([]byte, 64)},
	}
}
