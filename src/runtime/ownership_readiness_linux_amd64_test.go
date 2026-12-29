// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"encoding/binary"
	"runtime"
	"syscall"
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
		r.Miss(tc.count, now)
		for i := 0; i <= tc.turns; i++ {
			if r.Skip(now, 0) != (i < tc.turns) {
				t.Fatalf("%d descriptors, turn %d", tc.count, i)
			}
		}
	}
	// A new arrival can shorten the deadline without starting a
	// fresh batch. The next turn must see that change.
	r.Miss(128, now)
	if !r.Skip(now, 0) || r.Skip(now+1, now+1) {
		t.Fatal("skipped a newly due deadline")
	}
	for _, deadline := range []uint64{0, now, now + 1, now + 15999, now + 16000, now + 20000} {
		r.Miss(128, now)
		end := uint64(now + 16000)
		if deadline != 0 && deadline < end {
			end = deadline
		}
		if end > now && !r.Skip(end-1, deadline) || r.Skip(end, deadline) {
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
		count := 0
		for k, fd := range order {
			got, events := p.Entry(k)
			if int(got) != fd || events != want[0][fd]|want[1][fd] {
				t.Fatalf("entry %d: fd %d, events %#x", k, got, events)
			}
			result[fd] = (int16(next()) | int16(next())<<8) & (events | 0x38)
			p.Notify(k, result[fd])
			if result[fd] != 0 {
				count++
			}
		}
		p.Dispatch(count)
		for i := range masks {
			var ready, direct bool
			for fd, events := range want[i] {
				if events == 0 || result[fd]&(events|0x38) == 0 {
					continue
				}
				ready = true
				// Translate terminal bits to Linux select classes.
				got := result[fd]
				if got&0x10 != 0 {
					got |= 1
				}
				if got&8 != 0 {
					got |= 1 | 4
				}
				direct = got&events == 0
				if !direct {
					break
				}
			}
			if r, d := p.Wake(&masks[i], widths[i]); r != ready || d != direct {
				t.Fatalf("set %d: wake %t, direct %t, want %t, %t", i, r, d, ready, direct)
			}
		}
	})
}

// Compare a single shared ppoll with private Linux selects. The read
// end sees HUP after its last writer exits and the write end sees ERR
// after its last reader exits. Neither event is exceptional data.
func TestOwnershipPollSelect(t *testing.T) {
	var fds [2]int
	for i := range fds {
		var pipe [2]int
		if err := syscall.Pipe(pipe[:]); err != nil {
			t.Fatal(err)
		}
		fds[i] = pipe[i]
		defer syscall.Close(fds[i])
		if err := syscall.Close(pipe[1-i]); err != nil {
			t.Fatal(err)
		}
	}
	width := max(fds[0], fds[1]) + 1
	if width > 1024 {
		t.Skip("pipe outside FD_SETSIZE")
	}
	var p runtime.OwnershipTestPoll
	var masks [64][48]uint64
	for classes := range masks {
		for i, fd := range fds {
			for k := range 3 {
				if classes&(1<<(3*i+k)) != 0 {
					masks[classes][16*k+fd/64] |= 1 << (fd % 64)
				}
			}
		}
		p.Pack(&masks[classes], width)
	}
	for {
		n := p.Probe()
		if n == -int(syscall.EINTR) {
			continue
		}
		if n != 2 {
			t.Fatalf("ppoll returned %d, want both pipe ends", n)
		}
		p.Dispatch(n)
		break
	}
	for classes, m := range masks {
		var n int
		for {
			var sets [3]syscall.FdSet
			for i := range sets {
				for j := range sets[i].Bits {
					sets[i].Bits[j] = int64(m[16*i+j])
				}
			}
			var err error
			n, err = syscall.Select(width, &sets[0], &sets[1], &sets[2], &syscall.Timeval{})
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			break
		}
		wake, direct := p.Wake(&m, width)
		if wake != (classes != 0) || direct != (classes != 0 && n == 0) {
			t.Fatalf("interests %06b: wake %t, direct %t, select returned %d", classes, wake, direct, n)
		}
	}
}

// Reuse one scheduler across dispatches. The second result overwrites
// one word and leaves another inactive. Neither old notification can
// survive. A descriptor above FD_SETSIZE is visible only to epoll.
func TestOwnershipPollReuse(t *testing.T) {
	var p runtime.OwnershipTestPoll
	var m [48]uint64
	m[0], m[1] = 1, 3
	p.Pack(&m, 66)
	high := p.Add(1 << 30)
	p.Notify(0, 0x20) // POLLNVAL on the first descriptor
	p.Notify(1, 1)
	p.Dispatch(2)
	if ready, direct := p.Wake(&m, 64); !ready || !direct {
		t.Fatal("missing invalid descriptor")
	}
	if ready, direct := p.Wake(&m, 66); !ready || direct {
		t.Fatal("earlier terminal event masked a readable descriptor")
	}
	p.Notify(0, 0)
	p.Notify(1, 0)
	p.Notify(2, 1)
	p.Notify(high, 8)
	p.Dispatch(2)
	if ready, _ := p.Wake(&m, 65); ready {
		t.Fatal("stale event or unmasked tail")
	}
	if ready, direct := p.Wake(&m, 66); !ready || direct {
		t.Fatal("lost new event")
	}
	p.Notify(2, 0)
	p.Dispatch(1)
	if ready, _ := p.Wake(&m, 66); ready {
		t.Fatal("epoll event reached select")
	}
}

// Measure one dispatch after a successful poll. Vary which descriptor is
// ready and how many callers share it. The request masks remain private to each G.
func BenchmarkOwnershipPollMasks(b *testing.B) {
	for _, tc := range []struct {
		name                string
		width, count, ready int
	}{
		{"single", 1, 1, 0},
		{"shared", 1, 128, 0},
		{"medium", 64, 32, 63},
		{"first", 1024, 1, 0},
		{"last", 1024, 1, 1023},
		{"wideFirst", 1024, 128, 0},
		{"wideLast", 1024, 128, 1023},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var p runtime.OwnershipTestPoll
			masks := make([][48]uint64, tc.count)
			for i := range masks {
				for fd := 0; fd < tc.width; fd++ {
					masks[i][fd/64] |= 1 << uint(fd%64)
				}
				p.Pack(&masks[i], tc.width)
			}
			p.Notify(tc.ready, 1)
			for b.Loop() {
				p.Dispatch(1)
				for i := range masks {
					if ready, direct := p.Wake(&masks[i], tc.width); !ready || direct {
						b.Fatal("lost ready descriptor")
					}
				}
			}
		})
	}
}

// Measure building the interest vector, independent of kernel wait time.
// Reuse dirty storage as the scheduler does after every wakeup.
func BenchmarkOwnershipPollPack(b *testing.B) {
	for _, tc := range []struct {
		name                   string
		width, stride, waiters int
	}{
		{"single", 1, 1, 1},
		{"sparse", 1024, 1024, 1},
		{"disjoint", 1024, 1024, 128},
		{"shared", 1024, 16, 128},
		{"dense", 1024, 1, 1},
		{"overlap", 1024, 1, 128},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var p runtime.OwnershipTestPoll
			masks := make([][48]uint64, tc.waiters)
			for i := range masks {
				for fd := i % tc.stride; fd < tc.width; fd += tc.stride {
					masks[i][16*(i%3)+fd/64] |= 1 << uint(fd%64)
				}
			}
			for b.Loop() {
				p.Reset()
				for i := range masks {
					p.Pack(&masks[i], tc.width)
				}
			}
		})
	}
}

// Pack successive waiters into the same prefix. A narrower caller must
// neither publish out-of-range bits nor hide later interest in a new class.
func TestOwnershipPollInterests(t *testing.T) {
	var p runtime.OwnershipTestPoll
	var m [48]uint64
	m[1] = 3
	for round := range 3 {
		p.Reset()
		if round != 0 && p.Add(64) != 0 {
			t.Fatal("epoll index")
		}
		if n := p.Pack(&m, 65); n != 1 {
			t.Fatalf("narrow prefix has %d entries", n)
		}
		if n := p.Pack(&m, 66); n != 2 {
			t.Fatalf("wide prefix has %d entries", n)
		}
		var w [48]uint64
		w[17], w[33] = 1, 2
		for range 3 {
			if n := p.Pack(&w, 66); n != 2 {
				t.Fatalf("duplicate prefix has %d entries", n)
			}
		}
		for i, want := range [...]int16{0xc1 | 0x304, 0xc1 | 2} {
			if fd, events := p.Entry(i); int(fd) != 64+i || events != want {
				t.Fatalf("entry %d: fd %d events %#x, want %#x", i, fd, events, want)
			}
		}
		p.Notify(0, 4)
		p.Notify(1, 2)
		p.Dispatch(2)
		if ready, _ := p.Wake(&m, 66); ready {
			t.Fatal("read waiter woke on write or priority")
		}
		if ready, direct := p.Wake(&w, 66); !ready || direct {
			t.Fatal("missing write or priority")
		}
	}
}

func TestOwnershipPollRegistration(t *testing.T) {
	for _, mode := range []int{'r', 'w', 'c'} {
		for _, notify := range []int{'r', 'w', 'c', 'r' + 'w', 'x'} {
			for _, same := range []bool{false, true} {
				parked, retry := runtime.OwnershipTestPollRegistration(mode, notify, same)
				want := same && (notify == mode || notify == 'x' || notify == 'r'+'w' && mode != 'c')
				if parked != want || !retry {
					t.Errorf("mode %d notify %d same fd %t: wake %t, want %t, retry %t", mode, notify, same, parked, want, retry)
				}
			}
		}
	}
}
