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

func TestOwnershipMixedWait(t *testing.T) {
	var r runtime.OwnershipTestPollRetry
	now := uint64(1<<63 - 1)
	for _, us := range []uint64{16, 32, 64, 128, 256, 512, 1000, 1000, 1000} {
		if got := r.Idle(now); got != now+us*1000 {
			t.Fatalf("at %d: next poll %d, want %d µs later", now, got, us)
		}
		now -= 123456
	}
}

// Compare the sparse walk and shared vector with a dense, per-descriptor
// model. Widths can cut through the middle of a nonzero mask word.
func FuzzOwnershipPollMasks(f *testing.F) {
	f.Add(uint16(1024), uint16(65), []byte{255, 255, 255, 255, 255, 255, 255, 255, 2})
	f.Add(uint16(0), uint16(1023), []byte{1, 2, 0, 1, 4, 8, 0, 0, 4, 32, 128})
	f.Add(uint16(1), uint16(64), []byte{1})
	f.Fuzz(func(t *testing.T, a, b uint16, data []byte) {
		if len(data) == 0 {
			return
		}
		var p runtime.OwnershipTestPoll
		var masks [2][48]uint64
		widths := [2]int{int(a) % 1025, int(b) % 1025}
		var want [2][1024]int16
		var index [1024]int
		var order []int
		at := 0
		next := func() byte { x := data[at%len(data)]; at++; return x }
		for i := range masks {
			for k := range masks[i] {
				for shift := range 8 {
					masks[i][k] |= uint64(next()) << (8 * shift)
				}
			}
			for fd := range widths[i] {
				for set, events := range [...]int16{0xc1, 0x304, 2} {
					if masks[i][set*16+fd/64]&(1<<(fd%64)) != 0 {
						want[i][fd] |= events
					}
				}
				if want[i][fd] != 0 && index[fd] == 0 {
					order = append(order, fd)
					index[fd] = len(order)
				}
			}
			if n := p.Pack(&masks[i], widths[i]); n != len(order) {
				t.Fatalf("packed %d entries, want %d", n, len(order))
			}
		}
		var result [1024]int16
		for k, fd := range order {
			got, events := p.Entry(k)
			if int(got) != fd || events != want[0][fd]|want[1][fd] {
				t.Fatalf("entry %d: fd %d, events %#x", k, got, events)
			}
			result[fd] = (int16(next()) | int16(next())<<8) & (events | 0x38)
			p.Notify(k, result[fd])
		}
		for i := range masks {
			var ready, direct bool
			for fd, events := range want[i] {
				if events == 0 || result[fd]&(events|0x38) == 0 {
					continue
				}
				ready, direct = true, result[fd]&0x38 != 0
				break
			}
			if r, d := p.Wake(&masks[i], widths[i]); r != ready || d != direct {
				t.Fatalf("set %d: wake %t, direct %t, want %t, %t", i, r, d, ready, direct)
			}
		}
	})
}
