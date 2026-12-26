// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"math/bits"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

func TestOwnershipGuardedStacks(t *testing.T) {
	const n = 4
	var stacks [n]runtime.OwnershipTestStack
	var data [n][]byte
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for i := range stacks {
		b := stacks[i].Alloc()
		if len(b) != ownershipabi.StackSize {
			t.Fatalf("stack %d has %d usable bytes", i, len(b))
		}
		lo := uintptr(unsafe.Pointer(&b[0]))
		guard := lo - uintptr(len(b))
		hi := lo + uintptr(len(b))
		for _, other := range data[:i] {
			start := uintptr(unsafe.Pointer(&other[0]))
			if guard < start+uintptr(len(other)) && start-uintptr(len(other)) < hi {
				t.Fatalf("overlapping live stacks at %#x and %#x", lo, start)
			}
		}
		for _, addr := range []uintptr{guard, lo - 1} {
			// A pipe write makes the kernel read the protected byte.
			_, _, errno := syscall.Syscall(syscall.SYS_WRITE, uintptr(pipe[1]), addr, 1)
			if errno != syscall.EFAULT {
				t.Fatalf("read at guard address %#x: %v", addr, errno)
			}
		}
		b[0], b[len(b)-1] = byte(i+1), byte(n-i)
		data[i] = b
		if i%2 == 0 {
			stacks[i].SaveContext()
		}
	}
	// The allocating thread stays pinned and blocked until the other
	// thread has retired and reused every descriptor.
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		for _, i := range []int{2, 0, 3, 1} {
			b := data[i]
			if b[0] != byte(i+1) || b[len(b)-1] != byte(n-i) {
				t.Errorf("stack %d lost its contents", i)
			}
			data[i] = nil
			s := &stacks[i]
			s.Free()
			if !s.Retired() {
				t.Errorf("retired stack %d retains a saved context", i)
			}
			b = s.Alloc()
			if b[0] != 0 || b[len(b)-1] != 0 {
				t.Errorf("reacquired stack %d was not zeroed", i)
			}
			s.Free()
		}
	}()
	<-done
}

// Keep every mapping live until all workers have initialized both ends.
// Releases may race with each other, but each descriptor has one owner.
func TestOwnershipConcurrentStackLifetimes(t *testing.T) {
	const n = 8
	var stacks [n]runtime.OwnershipTestStack
	var data [n][]byte
	start, release := make(chan struct{}), make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	for i := range stacks {
		done.Go(func() {
			<-start
			b := stacks[i].Alloc()
			b[0], b[len(b)-1] = byte(i+1), byte(n-i)
			data[i] = b
			ready.Done()
			<-release
			stacks[i].Free()
		})
	}
	close(start)
	ready.Wait()
	for i, b := range data {
		if b[0] != byte(i+1) || b[len(b)-1] != byte(n-i) {
			t.Errorf("concurrent stack %d lost its contents", i)
		}
		data[i] = nil
	}
	close(release)
	done.Wait()
}

func TestOwnershipStackInvalidLifetime(t *testing.T) {
	const key = "GO_TEST_OWNERSHIP_STACK_INVALID"
	if kind := os.Getenv(key); kind != "" {
		var s runtime.OwnershipTestStack
		data := s.Alloc()
		fmt.Fprintln(os.Stderr, "armed")
		s.InvalidLifetime(kind, data)
		return
	}
	for _, kind := range []string{
		"allocate twice", "release twice", "allocate attached", "allocate on user stack",
		"stale sp", "stale pc", "stale g", "stale ctxt", "stale lr", "stale bp",
		"allocate dead", "runnable", "running", "parked", "scan", "dead with resume SP", "idle with saved BP",
		"live context", "attached", "user stack", "waiting", "linked", "deferred call",
		"panic frame", "pending value", "syscall stack", "syscall frame", "wrong extent",
	} {
		t.Run(kind, func(t *testing.T) {
			cmd := testenv.Command(t, os.Args[0], "-test.run=^TestOwnershipStackInvalidLifetime$")
			cmd.Env = append(os.Environ(), key+"="+kind)
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || string(out) != "armed\n" {
				t.Fatalf("want ownership fatal exit: %v, %q", err, out)
			}
		})
	}
}

// Each pair includes entering g0 for allocation and release, and the
// three kernel calls to map, protect, and unmap the stack.
func BenchmarkOwnershipGuardedStack(b *testing.B) {
	var s runtime.OwnershipTestStack
	b.ReportAllocs()
	for b.Loop() {
		s.Alloc()
		s.Free()
	}
}

// Compare the growth loop with a closed form based on the ratio of
// required to current space. Include page counts that are not powers of two.
func FuzzOwnershipStackTarget(f *testing.F) {
	const page, maxLimit = ownershipabi.StackPageSize, ownershipabi.MaxStackGrowth
	for _, seed := range [][3]uint64{
		{4 * page, 0, 1}, {4 * page, 4 * page, 1}, {5 * page, 4 * page, page}, {5 * page, 4 * page, page + 1},
		{17 * page, 17 * page, maxLimit - 17*page}, {maxLimit, maxLimit, 1}, {maxLimit, maxLimit - 1, 1},
		{1, 0, 1}, {0, 0, 0}, {maxLimit - 1, 0, 1}, {maxLimit, 1, ^uint64(0)}, {maxLimit, ^uint64(0), 1},
	} {
		f.Add(seed[0], seed[1], seed[2])
	}
	f.Fuzz(func(t *testing.T, size, used, need uint64) {
		check := func(size, used, need, limit uint64) {
			t.Helper()
			got := runtime.OwnershipStackTarget(uintptr(size), uintptr(used), uintptr(need), uintptr(limit))
			var want uint64
			if limit >= ownershipabi.MinStackGrowth && limit <= maxLimit && bits.OnesCount64(limit) == 1 && size >= ownershipabi.StackSize && size <= limit && size%page == 0 && used <= size && need > 0 && need <= limit && used+need <= limit {
				want = min(size<<bits.Len64((used+need-1)/size), limit)
			}
			if uint64(got) != want {
				t.Fatalf("size %d used %d need %d limit %d: got %d, want %d", size, used, need, limit, got, want)
			}
		}
		check(size, used, need, maxLimit)
		check(ownershipabi.StackSize, 0, 1, size)
		levels := bits.Len64(maxLimit / ownershipabi.MinStackGrowth)
		limit := uint64(ownershipabi.MinStackGrowth) << (used % uint64(levels))
		aligned := ownershipabi.StackSize + size%((limit-ownershipabi.StackSize)/page+1)*page
		check(aligned, used%(aligned+1), need%(limit+1), limit)
	})
}

func TestOwnershipStackReuse(t *testing.T) {
	n, drain := runtime.OwnershipTestStackPool(ownershipabi.StackSize)
	defer drain()
	if n != ownershipabi.InlineWorkers {
		t.Fatalf("stack cache holds %d workers, want one batch of %d", n, ownershipabi.InlineWorkers)
	}
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	stacks := make([]runtime.OwnershipTestStack, n+1)
	previous := make([]uintptr, n)
	for round := range 64 {
		for i := range stacks {
			s := &stacks[i]
			b := s.Alloc()
			lo := uintptr(unsafe.Pointer(&b[0]))
			if i < n {
				if round > 0 && lo != previous[n-1-i] {
					t.Fatalf("round %d, slot %d: got %#x, want %#x", round, i, lo, previous[n-1-i])
				}
			}
			if _, _, errno := syscall.Syscall(syscall.SYS_WRITE, uintptr(pipe[1]), lo-1, 1); errno != syscall.EFAULT {
				t.Fatalf("round %d: guard read returned %v", round, errno)
			}
			for j, x := range b {
				if x != 0 {
					t.Fatalf("round %d, slot %d: stale byte %d at %d", round, i, x, j)
				}
				b[j] = byte(round + 1)
			}
			if i < n && round == 0 {
				previous[i] = lo
			}
			s.SaveContext()
		}
		for i := range stacks {
			stacks[i].Free()
			if !stacks[i].Retired() {
				t.Fatalf("round %d, slot %d still live", round, i)
			}
		}
		if round > 0 {
			slices.Reverse(previous)
		}
	}
}

// Poison the normally unreachable prefix as well. It must remain
// untouched while the entire usable suffix is cleared before reuse.
func TestOwnershipStackClearRange(t *testing.T) {
	const line = ownershipabi.StackClearAlign
	for depth := line; depth <= ownershipabi.StackSize; depth += line {
		t.Run(fmt.Sprint(depth), func(t *testing.T) {
			_, drain := runtime.OwnershipTestStackPool(uintptr(depth))
			defer drain()
			var first, second runtime.OwnershipTestStack
			b := first.Alloc()
			base := uintptr(unsafe.Pointer(&b[0]))
			for i := range b {
				b[i] = 0xa5
			}
			first.SaveContext()
			first.Free()
			b = second.Alloc()
			defer second.Free()
			if uintptr(unsafe.Pointer(&b[0])) != base {
				t.Fatal("worker stack was not reused")
			}
			for i, x := range b {
				var want byte
				if i < len(b)-depth {
					want = 0xa5
				}
				if x != want {
					t.Fatalf("byte %d = %#x, want %#x", i, x, want)
				}
			}
		})
	}
}

func TestOwnershipCancelStacks(t *testing.T) {
	for width := 2; width <= ownershipabi.InlineWorkers; width++ {
		for _, n := range []int{1, 2, width / 2, width - 1, width} {
			if !runtime.OwnershipCancelStacks(width, n, false) || !runtime.OwnershipCancelStacks(width, n, true) {
				t.Fatalf("inconsistent reservation after starting %d of %d workers", n, width)
			}
		}
	}
}

// Compare against exact endpoints in page units. Include slots that
// overlap, straddle address zero, or have unaligned starting addresses.
func FuzzOwnershipStackRange(f *testing.F) {
	const stride = 2 * ownershipabi.StackSize
	const page = ownershipabi.StackPageSize
	const maxPage = ^uint64(0) / page
	const pages = stride / page
	for _, slot := range []uint64{0, 1, stride - 1, stride, stride + page, 2 * stride, 3 * stride, 4 * stride, ^uint64(0) - stride + 1} {
		f.Add(uint64(2*stride), uint64(stride), slot)
	}
	f.Add(^uint64(0)-2*stride+1, uint64(stride), ^uint64(0)-stride+1)
	f.Add(uint64(0), uint64(ownershipabi.InlineWorkers*stride), uint64(ownershipabi.InlineWorkers*stride))
	f.Fuzz(func(t *testing.T, base, size, slot uint64) {
		b, s, k := base/page, size/page, slot/page
		lo, hi := min(b, k), max(b+s, k+pages)
		want := b*page == base && k*page == slot && s*page == size && s%pages == 0 && s >= pages && s < ownershipabi.InlineWorkers*pages &&
			hi <= maxPage && hi-lo == s+pages
		start, n, ok := runtime.OwnershipExtendStacks(uintptr(base), uintptr(size), uintptr(slot))
		if want {
			base, size = lo*page, (hi-lo)*page
		}
		if ok != want || uint64(start) != base || uint64(n) != size {
			t.Fatalf("got %#x+%d %v, want %#x+%d %v", start, n, ok, base, size, want)
		}
	})
}

// Check that the guard contains either unguarded sequence and only
// reserves whole pages, even if the recursive step is bigger than the
// startup frame or the budget lies between two reservation sizes.
func FuzzOwnershipGuardBudget(f *testing.F) {
	const page, floor, limit = ownershipabi.StackPageSize, ownershipabi.MinStackGrowth, ownershipabi.MaxStackSize
	for _, initial := range []uint64{ownershipabi.StackSize, floor, floor + page, limit} {
		for _, step := range []uint64{1, floor - 1, floor, floor + 1, limit} {
			f.Add(initial, step)
		}
	}
	f.Fuzz(func(t *testing.T, initial, step uint64) {
		initial = min(limit, max(ownershipabi.StackSize, initial%(2*limit)/page*page))
		step = min(limit, max(1, step%(2*limit)))
		guard := uint64(runtime.OwnershipStackGuard(uintptr(initial), uintptr(step)))
		if guard%page != 0 || guard > limit || guard < floor || guard < step || guard < initial {
			t.Fatalf("guard %d does not cover initial %d, step %d", guard, initial, step)
		}
		if guard > floor && guard-page >= step && guard-page >= initial {
			t.Fatalf("guard %d wastes pages for initial %d, step %d", guard, initial, step)
		}
	})
}

func FuzzOwnershipStackRetain(f *testing.F) {
	const (
		page    = ownershipabi.StackPageSize
		minimum = ownershipabi.StackSize
		maximum = ownershipabi.MaxStackGrowth
	)
	for _, used := range []uint32{0, minimum - 1, minimum, minimum + 1, 8 * minimum, maximum} {
		f.Add(uint32(8*minimum), used, uint32(minimum), uint32(minimum))
	}
	f.Add(uint32(maximum), uint32(3*page), uint32(minimum), uint32(0))
	f.Add(uint32(maximum), uint32(3*page), uint32(minimum), uint32(ownershipabi.MaxStackSize))
	f.Fuzz(func(t *testing.T, total, depth, start, step uint32) {
		size := max(min(uintptr(total), maximum)&^(page-1), minimum)
		initial := max(min(uintptr(start), size, ownershipabi.MaxStackSize)&^(page-1), minimum)
		step = min(step, ownershipabi.MaxStackSize)
		depth %= uint32(size) + 1
		got := runtime.OwnershipStackRetain(size, uintptr(depth), initial, uintptr(step))
		required := uintptr(depth) + max(initial, uintptr(step))
		if step == 0 || required*4 >= size {
			if got != size {
				t.Fatalf("trimmed fixed or busy stack from %d to %d", size, got)
			}
			return
		}
		if got%page != 0 || got >= size || got < 2*required || got-2*required >= page {
			t.Fatalf("retained %d of %d bytes with %d required", got, size, required)
		}
		if runtime.OwnershipStackTarget(got, uintptr(depth), uintptr(step), maximum) != got {
			t.Fatal("resuming the continuation would require immediate growth")
		}
	})
}

// Observe the pages themselves, independently of the trim calculation
// and the syscall trace. Reopening discarded pages must yield zeros.
func TestOwnershipStackResident(t *testing.T) {
	const page = ownershipabi.StackPageSize
	const size = 256 * page
	const initial = ownershipabi.StackSize
	const step = 9*page + 1
	const used = 17*page + 8
	b, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(b)
	for i := range b {
		b[i] = 0x7c
	}
	var s runtime.OwnershipTestStack
	base := uintptr(unsafe.Pointer(&b[0]))
	boundary := s.Shrink(b, used, initial, step)
	if boundary <= base || boundary%page != 0 || boundary > base+size-used-step {
		t.Fatalf("bad boundary %#x, base %#x", boundary, base)
	}
	var vec [size / page]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_MINCORE, base, size, uintptr(unsafe.Pointer(&vec[0]))); errno != 0 {
		t.Fatal(errno)
	}
	for i, v := range vec {
		if (v&1 != 0) != (base+uintptr(i)*page >= boundary) {
			t.Fatalf("page %d residency %d, retained from page %d", i, v&1, (boundary-base)/page)
		}
	}
	if err := syscall.Mprotect(b, syscall.PROT_READ|syscall.PROT_WRITE); err != nil {
		t.Fatal(err)
	}
	for i, v := range b {
		var want byte
		if base+uintptr(i) >= boundary {
			want = 0x7c
		}
		if v != want {
			t.Fatalf("byte %d = %#x, want %#x", i, v, want)
		}
	}
}

// Start a single reservation, retire two disjoint ranges, then add
// launches while much of the reservation is still unopened. Check the
// exact addresses, guards and full contents on every reuse. The sibling
// between the two ranges remains live throughout.
func TestOwnershipDetachedStackReuse(t *testing.T) {
	const slots = ownershipabi.InlineWorkers
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	addr := func(b []byte) uintptr { return uintptr(unsafe.Pointer(&b[0])) }
	for _, extra := range []int{0, 1, 2, 3, 4} {
		t.Run(fmt.Sprint(extra), func(t *testing.T) {
			var run runtime.OwnershipTestStackRun
			defer run.Finish()
			run.Queue(slots)
			take := func() []byte {
				t.Helper()
				b := run.Take()
				if len(b) != ownershipabi.StackSize {
					t.Fatalf("got %d bytes", len(b))
				}
				for i, c := range b {
					if c != 0 {
						t.Fatalf("byte %d contains %#x", i, c)
					}
				}
				for _, guard := range []uintptr{addr(b) - ownershipabi.StackSize, addr(b) - 1} {
					_, _, errno := syscall.Syscall(syscall.SYS_WRITE, uintptr(pipe[1]), guard, 1)
					if errno != syscall.EFAULT {
						t.Fatalf("stack guard at %#x: %v", guard, errno)
					}
				}
				return b
			}
			var data [slots][]byte
			for i := range 5 {
				b := take()
				for j := range b {
					b[j] = byte(i + 1)
				}
				data[i] = b
			}
			for _, i := range []int{0, 3, 1, 4} {
				run.Retire(data[i])
			}
			run.Queue(extra)
			order := [4]int{1, 0, 4, 3}
			for _, i := range order[:extra] {
				b := take()
				if addr(b) != addr(data[i]) {
					t.Fatalf("allocated %#x instead of retired slot %d", addr(b), i)
				}
				data[i] = b
			}
			for i := 5; i < slots; i++ {
				b := take()
				if addr(b) != addr(data[0])+uintptr(2*i*ownershipabi.StackSize) {
					t.Fatalf("slot %d skipped unopened tail", i)
				}
				data[i] = b
			}
			for j, c := range data[2] {
				if c != 3 {
					t.Fatalf("live stack changed at %d", j)
				}
			}
			for _, i := range order[:extra] {
				run.Retire(data[i])
			}
			run.Retire(data[2])
			for _, b := range data[5:] {
				run.Retire(b)
			}
		})
	}
}

// A launch must consume a retired stack at most once, even when it
// empties one interval and promotes a second. Model the intervals
// with lists of individual end addresses.
func FuzzOwnershipPopRetired(f *testing.F) {
	for _, s := range [][5]uint8{{0, 0, 0, 0, 1}, {64, 0, 64, 0, 64}, {64, 63, 1, 2, 3}, {6, 2, 2, 2, 5}, {2, 2, 1, 1, 2}, {5, 1, 1, 2, 1}} {
		f.Add(s[0], s[1], s[2], s[3], s[4])
	}
	f.Fuzz(func(t *testing.T, queued, unused, first, second, limit uint8) {
		const max = ownershipabi.InlineWorkers
		const stride = 2 * ownershipabi.StackSize
		first %= max + 1
		second %= max + 1 - first
		if first == 0 {
			first, second = second, 0
		}
		unused %= max + 1
		limit %= max + 1
		ends := func(base uintptr, n uint8) []uintptr {
			var a []uintptr
			for i := range n {
				a = append(a, base+uintptr(i+1)*stride)
			}
			return a
		}
		a, b := ends(stride, first), ends(2*max*stride, second)
		got := make([]uintptr, limit)
		x, n, y, m := runtime.OwnershipPopRetired(uint64(queued), uintptr(unused), uintptr(first), uintptr(second), got)
		for i, hi := range got {
			var want uintptr
			if queued > unused && len(a) > 0 {
				want = a[len(a)-1]
				a = a[:len(a)-1]
				queued--
				if len(a) == 0 {
					a, b = b, nil
				}
			}
			if hi != want {
				t.Fatalf("launch %d: got %#x, want %#x", i, hi, want)
			}
		}
		check := func(base, size uintptr, slots []uintptr) {
			t.Helper()
			var lo uintptr
			if len(slots) > 0 {
				lo = slots[0] - stride
			}
			if base != lo || size != uintptr(len(slots))*stride {
				t.Fatalf("remaining %#x + %d, want %d slots at %#x", base, size, len(slots), lo)
			}
		}
		check(x, n, a)
		check(y, m, b)
	})
}
