// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package leaf

import "encoding/binary"

type Packet [8]byte

type Key struct {
	Station uint16
	Sensor  uint16
}

type Stats struct {
	Count uint32
	Sum   int32
}

// The wire format has two 16-bit identifiers and a signed 32-bit reading.
func Record(m map[Key]Stats, p Packet) {
	b := p[:]
	k := Key{binary.BigEndian.Uint16(b), binary.BigEndian.Uint16(b[2:4])}
	v := m[k]
	v.Count++
	v.Sum += int32(binary.BigEndian.Uint32(b[4:]))
	m[k] = v
}
