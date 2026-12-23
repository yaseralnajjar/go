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

// Use a stopped clock to isolate fairness from deadline enforcement.
// Even with the maximum count, the sixteenth turn must reenter Linux.
func TestOwnershipPollRetry(t *testing.T) {
	const now = 1000000
	var r runtime.OwnershipTestPollRetry
	for _, tc := range []struct{ count, turns int }{{1, 0}, {8, 0}, {9, 1}, {16, 1}, {17, 2}, {128, 15}, {4096, 15}} {
		r.Miss(tc.count, now, 0)
		for i := 0; i <= tc.turns; i++ {
			if r.Skip(now) != (i < tc.turns) {
				t.Fatalf("%d descriptors, turn %d", tc.count, i)
			}
		}
	}
	for _, deadline := range []uint64{0, now, now + 1, now + 15999, now + 16000, now + 20000} {
		r.Miss(128, now, deadline)
		end := uint64(now + 16000)
		if deadline != 0 && deadline < end {
			end = deadline
		}
		if end > now && !r.Skip(end-1) || r.Skip(end) {
			t.Fatalf("deadline %d: want retry at %d", deadline, end)
		}
	}
}
