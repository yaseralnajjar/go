// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"encoding/binary"
	"runtime"
	"testing"
)

// The reference map assigns slots in arrival order. Exercise repeated
// builds in the same dirty storage, including a full-depth search where
// every new key agrees with its ancestors in all earlier bits.
func FuzzOwnershipPollIndex(f *testing.F) {
	var deep []byte
	for i := range 31 {
		deep = binary.LittleEndian.AppendUint32(deep, 1<<i)
	}
	deep = binary.LittleEndian.AppendUint32(deep, 0)
	f.Add(append(deep, deep...))
	f.Add([]byte{0, 0, 0, 0, 255, 255, 255, 127, 0, 0, 0, 0})
	f.Add(make([]byte, 4*512))
	f.Fuzz(func(t *testing.T, b []byte) {
		b = b[:min(len(b), 512*4)]
		var p runtime.OwnershipTestPoll
		for pass := range 2 {
			p.Reset()
			slots := make(map[int32]int)
			n := len(b) / 4
			for j := range n {
				at := j
				if pass == 1 {
					at = n - 1 - j
				}
				fd := int32(binary.LittleEndian.Uint32(b[4*at:]) & 0x7fffffff)
				i, ok := slots[fd]
				if !ok {
					i = len(slots)
					slots[fd] = i
				}
				if got := p.Add(fd); got != i {
					t.Fatalf("pass %d, fd %d: slot %d, want %d", pass, fd, got, i)
				}
			}
			for fd, i := range slots {
				if got, events := p.Entry(i); got != fd || events != 1 {
					t.Fatalf("slot %d: got (%d,%d), want (%d,1)", i, got, events, fd)
				}
			}
		}
	})
}
