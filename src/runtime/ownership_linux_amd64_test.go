// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"internal/testenv"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"unsafe"
)

type ownedBlock struct {
	ptr  unsafe.Pointer
	size uintptr
	tag  byte
}

func (b ownedBlock) bytes() []byte { return unsafe.Slice((*byte)(b.ptr), b.size) }

// Allocate both pools to exhaustion before any worker may release a slot.
// The controller checks uniqueness before writing to the payloads. Other
// goroutines release the allocations, and the next round checks zeroing.
func TestOwnershipPoolSaturation(t *testing.T) {
	sizes := []uintptr{65, 255, 256, 257, 4095, 4096, 4097, 8191, 8192, 8193}
	full, _ := runtime.OwnershipPoolBits()
	for i := range full {
		full[i] = ^uint64(0)
	}
	for i := range 64*len(full) + 2 {
		sizes = append(sizes, uintptr(1+i%64))
	}
	for i := range 66 {
		sizes = append(sizes, uintptr(65+i*123))
	}
	for range 16 {
		start := make(chan struct{})
		result := make(chan ownedBlock, len(sizes))
		for i, size := range sizes {
			go func() {
				<-start
				result <- ownedBlock{runtime.OwnershipAlloc(size), size, byte(i + 1)}
			}()
		}
		close(start)
		blocks := make(map[unsafe.Pointer]ownedBlock)
		for range sizes {
			b := <-result
			if _, exists := blocks[b.ptr]; exists {
				t.Fatalf("two live owners at %p", b.ptr)
			}
			blocks[b.ptr] = b
		}
		if cells, pages := runtime.OwnershipPoolBits(); cells != full || pages != ^uint64(0) {
			t.Fatalf("saturated pool bitmaps = %#x, %#x", cells, pages)
		}
		var drops sync.WaitGroup
		for _, b := range blocks {
			for i, v := range b.bytes() {
				if v != 0 {
					t.Fatalf("reused allocation at %p contains %#x at %d", b.ptr, v, i)
				}
				b.bytes()[i] = b.tag
			}
			drops.Go(func() {
				for i, v := range b.bytes() {
					if v != b.tag {
						t.Errorf("owner at %p: byte %d = %#x, want %#x", b.ptr, i, v, b.tag)
						break
					}
				}
				runtime.OwnershipFree(b.ptr, b.size)
			})
		}
		drops.Wait()
		if cells, pages := runtime.OwnershipPoolBits(); cells != [len(cells)]uint64{} || pages != 0 {
			t.Fatalf("released pool bitmaps = %#x, %#x", cells, pages)
		}
	}
}

// Exercise reuse while other workers are still acquiring slots. A producer
// relinquishes the allocation on send. Only the receiver may then release it.
func TestOwnershipPoolHandoff(t *testing.T) {
	const workers, rounds = 8, 2048
	const limit = runtime.OwnershipSpanBytes
	sizes := [...]uintptr{
		1, 64, 65, 256, 257, 4096, 4097, 8192, 8193,
		16384, 16385, 32769, 65535, 65536, 65537, limit - 1, limit, limit + 1,
	}
	jobs := make(chan ownedBlock, workers)
	var producers, consumers sync.WaitGroup
	for id := range workers {
		producers.Go(func() {
			for i := range rounds {
				size := sizes[(id+i)%len(sizes)]
				b := ownedBlock{runtime.OwnershipMakeBytes(size), size, byte(1 + (i+id)%255)}
				data := b.bytes()
				if data[0] != 0 || data[size-1] != 0 {
					t.Errorf("dirty allocation at %p", b.ptr)
				}
				data[0], data[size-1] = b.tag, b.tag
				jobs <- b
			}
		})
		consumers.Go(func() {
			for b := range jobs {
				data := b.bytes()
				if data[0] != b.tag || data[b.size-1] != b.tag {
					t.Errorf("changed payload at %p", b.ptr)
				}
				runtime.OwnershipFree(b.ptr, b.size)
			}
		})
	}
	producers.Wait()
	close(jobs)
	consumers.Wait()
	if cells, pages := runtime.OwnershipPoolBits(); cells != [len(cells)]uint64{} || pages != 0 {
		t.Fatalf("handoff left live slots: %#x, %#x", cells, pages)
	}
}

func TestOwnershipPoolInvalid(t *testing.T) {
	const key = "GO_TEST_OWNERSHIP_INVALID"
	if op := os.Getenv(key); op != "" {
		fmt.Fprintln(os.Stderr, "armed")
		switch op {
		case "empty":
			runtime.OwnershipAlloc(0)
		case "nil":
			runtime.OwnershipFree(nil, 1)
		case "cell-size":
			runtime.OwnershipFree(runtime.OwnershipAlloc(1), 65)
		case "page-size":
			runtime.OwnershipFree(runtime.OwnershipAlloc(65), 64)
		case "page-overflow":
			runtime.OwnershipFree(runtime.OwnershipAlloc(8192), 8193)
		case "span-size":
			runtime.OwnershipFree(runtime.OwnershipClaimSpan(runtime.OwnershipSpanBytes), runtime.OwnershipPageBytes)
		case "span-interior":
			runtime.OwnershipFree(unsafe.Add(runtime.OwnershipClaimSpan(runtime.OwnershipSpanBytes), runtime.OwnershipPageBytes), runtime.OwnershipSpanBytes)
		case "short-span":
			runtime.OwnershipFree(runtime.OwnershipClaimSpan(8193), 8194)
		case "interior-page":
			p := runtime.OwnershipClaimSpan(8193)
			runtime.OwnershipFree(unsafe.Add(p, runtime.OwnershipPageBytes), runtime.OwnershipPageBytes)
		case "adjacent-pages":
			p := runtime.OwnershipAlloc(runtime.OwnershipPageBytes)
			for i := uintptr(1); i < runtime.OwnershipSpanBytes/runtime.OwnershipPageBytes; i++ {
				runtime.OwnershipAlloc(runtime.OwnershipPageBytes)
			}
			runtime.OwnershipFree(p, runtime.OwnershipSpanBytes)
		case "cell-interior":
			runtime.OwnershipFree(unsafe.Add(runtime.OwnershipAlloc(64), 1), 1)
		case "page-interior":
			runtime.OwnershipFree(unsafe.Add(runtime.OwnershipAlloc(4096), 1), 65)
		case "cell-twice", "page-twice":
			size := uintptr(64)
			if op == "page-twice" {
				size++
			}
			p := runtime.OwnershipAlloc(size)
			runtime.OwnershipFree(p, size)
			runtime.OwnershipFree(p, size)
		}
		t.Fatal("invalid allocation operation returned")
	}
	for _, op := range []string{"empty", "nil", "span-size", "span-interior", "short-span", "interior-page", "adjacent-pages", "cell-size", "page-size", "page-overflow", "cell-interior", "page-interior", "cell-twice", "page-twice"} {
		t.Run(op, func(t *testing.T) {
			cmd := testenv.Command(t, os.Args[0], "-test.run=^TestOwnershipPoolInvalid$")
			cmd.Env = append(cmd.Environ(), key+"="+op)
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || string(out) != "armed\n" {
				t.Fatalf("expected ownership fatal exit: %v, %q", err, out)
			}
		})
	}
}

// A native goroutine keeps a stack-local slice header across stack growth.
// Only pointer-free bytes live in the ownership allocation.
func TestOwnershipPoolStackTransfer(t *testing.T) {
	handoff := make(chan ownedBlock)
	done := make(chan bool)
	go func() {
		b := <-handoff
		data := b.bytes()
		before := runtime.OwnershipTestStackSize()
		value := readAfterStackGrowth(data, before, 0)
		runtime.OwnershipFree(b.ptr, b.size)
		done <- value == b.tag
	}()
	b := ownedBlock{runtime.OwnershipAlloc(8193), 8193, 0xa5}
	b.bytes()[b.size-1] = b.tag
	handoff <- b
	if !<-done {
		t.Fatal("stack growth or payload check failed")
	}
}

//go:noinline
func readAfterStackGrowth(data []byte, before uintptr, depth int) byte {
	if runtime.OwnershipTestStackSize() > before {
		return data[len(data)-1]
	}
	if depth == 1024 {
		return 0
	}
	var frame [1024]byte
	i := depth % len(frame)
	frame[i] = readAfterStackGrowth(data, before, depth+1)
	return frame[i]
}

// Single pages and spans must exclude each other even when different
// goroutines claim, dirty and release adjacent slots in the pool.
func TestOwnershipSpanReuse(t *testing.T) {
	const size = runtime.OwnershipSpanBytes
	const count = 64 * runtime.OwnershipPageBytes / size
	var blocks [count]ownedBlock
	for i := range blocks {
		p := runtime.OwnershipClaimSpan(runtime.OwnershipSpanBytes)
		if p == nil {
			t.Fatalf("full at %d", i)
		}
		blocks[i] = ownedBlock{p, size, byte(i + 1)}
		data := blocks[i].bytes()
		for j := range data {
			data[j] = blocks[i].tag
		}
	}
	if p := runtime.OwnershipClaimSpan(runtime.OwnershipSpanBytes); p != nil {
		t.Fatalf("claimed %p from full pool", p)
	}
	for _, b := range blocks {
		for _, v := range b.bytes() {
			if v != b.tag {
				t.Fatal("overlapping spans")
			}
		}
		runtime.OwnershipFree(b.ptr, size)
	}
	var work sync.WaitGroup
	for i := range 16 {
		work.Go(func() {
			for j := range 32 {
				b := ownedBlock{size: size, tag: byte(i + 1)}
				if (j+i)%2 == 0 {
					b.size = runtime.OwnershipPageBytes
					b.ptr = runtime.OwnershipAlloc(b.size)
				} else {
					const pages = runtime.OwnershipSpanBytes / runtime.OwnershipPageBytes
					b.size = runtime.OwnershipPageBytes*(1+uintptr(j+i)%(pages-1)) + 1
					b.ptr = runtime.OwnershipClaimSpan(b.size)
					if b.ptr == nil {
						continue
					}
				}
				data := b.bytes()
				for k, v := range data {
					if v != 0 {
						t.Errorf("dirty byte at %p+%d", b.ptr, k)
						break
					}
					data[k] = b.tag
				}
				runtime.Gosched()
				if data[0] != b.tag || data[len(data)-1] != b.tag {
					t.Error("payload changed")
				}
				runtime.OwnershipFree(b.ptr, b.size)
			}
		})
	}
	work.Wait()
	if cells, pages := runtime.OwnershipPoolBits(); cells != [len(cells)]uint64{} || pages != 0 {
		t.Fatalf("live slots: %#x, %#x", cells, pages)
	}
}

// Compare whole-element capacities to the ordinary allocator, including
// size classes that leave a suffix smaller than the element width.
func TestOwnershipSliceRounding(t *testing.T) {
	for width := uintptr(1); width <= 128; width++ {
		check := func(size uintptr) {
			t.Helper()
			n := runtime.OwnershipSliceBytes(size)
			want := runtime.OwnershipRoundedBytes(size)
			count := runtime.OwnershipSliceCount(n, width)
			if n != want || n < size || count != int(want/width) {
				t.Fatalf("request %d width %d: %d bytes, %d elements, want %d bytes, %d elements", size, width, n, count, want, want/width)
			}
		}
		for size := width; size <= 65536; size += width {
			check(size)
		}
		for bit := 17; bit <= 48; bit++ {
			check(1<<bit - 1)
			check(1 << bit)
		}
	}
}

func TestOwnershipPointerRounding(t *testing.T) {
	check := func(n uintptr) {
		t.Helper()
		got, want := runtime.OwnershipPointerBytes(n)
		if got != want || got < n || got%8 != 0 {
			t.Fatalf("pointer array %d bytes rounds to %d, want %d", n, got, want)
		}
	}
	for n := uintptr(8); n <= 65536; n += 8 {
		check(n)
	}
	for bit := 17; bit <= 48; bit++ {
		check(1<<bit - 8)
		check(1 << bit)
		check(1<<bit + 8)
	}
}

// Reserve from overflow directly so a free in one worker can retire
// a page at the same time as another worker takes the last free slot.
func TestOwnershipCellPageHandoff(t *testing.T) {
	const workers = 8
	for range 8 {
		blocks := make(chan ownedBlock, 2*workers)
		var writers, readers sync.WaitGroup
		for w := range workers {
			writers.Go(func() {
				for i := range 2048 {
					p := runtime.OwnershipClaimCell()
					b := ownedBlock{p, 64, byte((i+w)%255 + 1)}
					for j, x := range b.bytes() {
						if x != 0 {
							t.Errorf("claim %p at %d: stale byte %x", p, j, x)
							return
						}
						b.bytes()[j] = b.tag
					}
					blocks <- b
				}
			})
			readers.Go(func() {
				for b := range blocks {
					for j, x := range b.bytes() {
						if x != b.tag {
							t.Errorf("handoff %p at %d: got %x want %x", b.ptr, j, x, b.tag)
							break
						}
					}
					runtime.OwnershipFree(b.ptr, b.size)
				}
			})
		}
		writers.Wait()
		close(blocks)
		readers.Wait()
		if runtime.OwnershipCellPageCached() {
			t.Fatal("cached an empty overflow page")
		}
	}
}

// Empty the first page of each mapping while later slots still own it.
// The final slot of each page then races other pages to retire the group.
func TestOwnershipCellPageLifetime(t *testing.T) {
	const perPage = 63
	const pages = 16
	const groups = 4
	for range 12 {
		var blocks [groups][pages][perPage]*uint64
		for i := range blocks {
			for j := range blocks[i] {
				for k := range blocks[i][j] {
					p := (*uint64)(runtime.OwnershipClaimCell())
					if *p != 0 {
						t.Fatalf("reused cell contains %d", *p)
					}
					*p = uint64(1 + i*pages*perPage + j*perPage + k)
					blocks[i][j][k] = p
				}
			}
		}
		release := func(i, j int) {
			for k, p := range blocks[i][j] {
				if want := uint64(1 + i*pages*perPage + j*perPage + k); *p != want {
					t.Errorf("got %d want %d", *p, want)
				}
				runtime.OwnershipFree(unsafe.Pointer(p), 8)
			}
		}
		for i := range blocks {
			release(i, 0)
		}
		var wg sync.WaitGroup
		for j := 1; j < pages; j++ {
			wg.Go(func() {
				for i := range blocks {
					release(i, j)
				}
			})
		}
		wg.Wait()
		if runtime.OwnershipCellPageCached() {
			t.Fatal("overflow pages still published after final release")
		}
	}
}

// Replace slots across page and mapping boundaries. Keep an independent
// value model and an address set so reuse of a live slot is observable
// even when the next operation would overwrite its contents.
func FuzzOwnershipPointerSlots(f *testing.F) {
	for _, n := range []uint16{1, 62, 63, 64, 1007, 1008, 1009, 2017} {
		f.Add(n, []byte{0, 0, 0, 0, 62, 0, 63, 0, 239, 3, 240, 3})
	}
	f.Fuzz(func(t *testing.T, count uint16, ops []byte) {
		n := max(1, int(count)%2049)
		cells := make([]*uint64, n)
		want := make([]uint64, n)
		live := make(map[*uint64]bool, n)
		var serial uint64
		claim := func() *uint64 {
			p := (*uint64)(runtime.OwnershipClaimCell())
			if live[p] || *p != 0 {
				t.Fatalf("cell %p live=%v value=%d", p, live[p], *p)
			}
			live[p] = true
			serial++
			*p = serial
			return p
		}
		for i := range cells {
			cells[i] = claim()
			want[i] = serial
		}
		for j := 0; j+1 < min(len(ops), 512); j += 2 {
			i := (int(ops[j]) | int(ops[j+1])<<8) % n
			old := cells[i]
			if *old != want[i] {
				t.Fatalf("slot %d before replacement: got %d want %d", i, *old, want[i])
			}
			p := claim()
			runtime.OwnershipReplaceCell(cells, i, p)
			delete(live, old)
			want[i] = serial
		}
		for len(cells) > 0 {
			i := len(cells) - 1
			last := cells[i]
			p := runtime.OwnershipTakeCell(cells)
			if cells[i] != nil || p != last || !live[p] || *p != want[i] {
				t.Fatalf("slot %d: after pop %p, got %p, want %p with value %d", i, cells[i], p, last, want[i])
			}
			cells = cells[:i]
			delete(live, p)
			runtime.OwnershipFree(unsafe.Pointer(p), unsafe.Sizeof(*p))
		}
		if len(live) != 0 || runtime.OwnershipCellPageCached() {
			t.Fatal("cell or spare still live after final release")
		}
	})
}

// Compare each direction against the standard bit conversions. Arithmetic
// equality cannot distinguish signed zeros or check a NaN payload.
func FuzzOwnershipFloatWords(f *testing.F) {
	for _, v := range []uint64{0, 1, 1 << 31, 1 << 63, 0x7f800000, 0xff800000, 0x7fc12345, 0xff812345, 0x7ff0000000000000, 0xfff0000000000000, 0x7ff0123456789abc, 0xfff8123456789abc, ^uint64(0)} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v uint64) {
		if got := runtime.OwnershipFloat64Bits(math.Float64frombits(v)); got != v {
			t.Fatalf("encode64(%x)=%x", v, got)
		}
		if got := math.Float64bits(runtime.OwnershipFloat64Value(v)); got != v {
			t.Fatalf("decode64(%x)=%x", v, got)
		}
		if got := runtime.OwnershipFloat32Bits(math.Float32frombits(uint32(v))); got != uint64(uint32(v)) {
			t.Fatalf("encode32(%x)=%x", v, got)
		}
		if got := math.Float32bits(runtime.OwnershipFloat32Value(v)); got != uint32(v) {
			t.Fatalf("decode32(%x)=%x", v, got)
		}
	})
}

// Make a single hole at every possible offset, including across the old
// eight-page boundary. A run must fit completely and leave its neighbors
// alone. Returning the run must make all its pages individually reusable.
func TestOwnershipSpanHoles(t *testing.T) {
	const page = runtime.OwnershipPageBytes
	var slots [64]unsafe.Pointer
	for _, size := range []uintptr{0, page, runtime.OwnershipSpanBytes + 1, ^uintptr(0)} {
		if p := runtime.OwnershipClaimSpan(size); p != nil {
			t.Fatalf("claimed unsupported size %d", size)
		}
	}
	for i := range slots {
		slots[i] = runtime.OwnershipAlloc(page)
		*(*byte)(slots[i]) = byte(i + 1)
	}
	for n := 2; n <= int(runtime.OwnershipSpanBytes/page); n++ {
		for start := 0; start+n <= len(slots); start++ {
			for _, p := range slots[start : start+n] {
				runtime.OwnershipFree(p, page)
			}
			if p := runtime.OwnershipClaimSpan(uintptr(n)*page + 1); p != nil {
				t.Fatalf("claimed oversized run at %d with %d free pages", start, n)
			}
			size := uintptr(n-1)*page + 1
			p := runtime.OwnershipClaimSpan(size)
			if p != slots[start] {
				t.Fatalf("run of %d at %d: got %p, want %p", n, start, p, slots[start])
			}
			data := unsafe.Slice((*byte)(p), size)
			for i, v := range data {
				if v != 0 {
					t.Fatalf("dirty byte in run of %d at %d+%d", n, start, i)
				}
			}
			data[len(data)-1] = 0xff
			if _, bits := runtime.OwnershipPoolBits(); bits != ^uint64(0) {
				t.Fatalf("incomplete claim: %#x", bits)
			}
			runtime.OwnershipFree(p, size)
			for i := start; i < start+n; i++ {
				q := runtime.OwnershipAlloc(page)
				if q != slots[i] || *(*byte)(q) != 0 {
					t.Fatalf("page %d not returned clean", i)
				}
				*(*byte)(q) = byte(i + 1)
			}
		}
	}
	for i, p := range slots {
		if *(*byte)(p) != byte(i+1) {
			t.Fatalf("page %d clobbered", i)
		}
		runtime.OwnershipFree(p, page)
	}
}

// A transfer preserves the entire accessible tail, even when the
// published length is zero and the private allocation has padding.
func TestOwnershipReturnSlice(t *testing.T) {
	for _, tc := range []struct {
		size, width      uintptr
		length, capacity int
	}{
		{64, 1, 0, 64},
		{64, 3, 1, 21},
		{65536, 1, 0, 9472},
		{65536, 3, 17, 21845},
		{131072, 7, 3, 18724},
		{131072, 128, 1024, 1024},
	} {
		before, pages := runtime.OwnershipPoolBits()
		p := runtime.OwnershipMakeBytes(tc.size)
		data := unsafe.Slice((*byte)(p), tc.size)
		for i := range data {
			data[i] = byte(i*37 + 1)
		}
		q, n, k := runtime.OwnershipReturnSlice(p, tc.size, tc.length, tc.capacity, tc.width)
		size := uintptr(tc.capacity) * tc.width
		if n != tc.length || k != tc.capacity || (q == p) != (size == tc.size) {
			t.Fatalf("%+v: got len %d, cap %d, reused %t", tc, n, k, q == p)
		}
		for i, b := range unsafe.Slice((*byte)(q), size) {
			if b != byte(i*37+1) {
				t.Fatalf("%+v: byte %d = %d", tc, i, b)
			}
		}
		runtime.OwnershipFree(q, size)
		if after, rest := runtime.OwnershipPoolBits(); after != before || rest != pages {
			t.Fatalf("%+v: leaked storage", tc)
		}
	}
}

// Grow past the small append reserve. The next array must preserve
// the live prefix, clear the spare capacity and retain its release
// size whether or not there is space in the page pool.
func TestOwnershipSpanGrowth(t *testing.T) {
	const span = runtime.OwnershipSpanBytes
	const page = runtime.OwnershipPageBytes
	for _, full := range []bool{false, true} {
		var held []unsafe.Pointer
		if full {
			for {
				p := runtime.OwnershipClaimSpan(span)
				if p == nil {
					break
				}
				held = append(held, p)
			}
		}
		_, before := runtime.OwnershipPoolBits()
		for range 2 {
			b, size := runtime.OwnershipGrowBytes(nil, 0, 1024)
			for i := range b {
				b[i] = 123
			}
			for n := int(span/2) + 1; size <= span; n = cap(b) + 1 {
				old := len(b)
				b, size = runtime.OwnershipGrowBytes(b, size, n)
				_, used := runtime.OwnershipPoolBits()
				wantPages := 0
				if !full && size <= span {
					wantPages = int(size / page)
				}
				if size != uintptr(cap(b)) || size%page != 0 || bits.OnesCount64(used^before) != wantPages {
					t.Fatalf("full=%v, len=%d cap=%d, storage=%d, pool=%x before=%x", full, len(b), cap(b), size, used, before)
				}
				// The caller writes all new elements in [old:n).
				// Growth preserves [0:old) and clears [n:cap).
				data := b[:cap(b)]
				for i, v := range data {
					if i < old && v != 123 || i >= n && v != 0 {
						t.Fatalf("full=%v, len=%d, b[%d]=%d", full, n, i, v)
					}
					data[i] = 123
				}
			}
			runtime.OwnershipFree(unsafe.Pointer(unsafe.SliceData(b)), size)
			if _, used := runtime.OwnershipPoolBits(); used != before {
				t.Fatalf("leaked pages: %x, before %x", used, before)
			}
		}
		for _, p := range held {
			runtime.OwnershipFree(p, span)
		}
	}
}

// A shortened mapping still owns every byte up to capacity, including
// partial pages and initialized elements outside the published length.
func TestOwnershipTrimSlice(t *testing.T) {
	const reserved = 2*runtime.OwnershipSpanBytes + 1
	for _, width := range []uintptr{1, 3, 7, 16, 127, 128} {
		for _, length := range []int{0, 1, 37} {
			capacity := int((reserved / 2) / width)
			p := runtime.OwnershipMakeBytes(reserved)
			data := unsafe.Slice((*byte)(p), reserved)
			for i := range data {
				data[i] = byte(1 + 37*i)
			}
			q, n, k := runtime.OwnershipReturnSlice(p, reserved, length, capacity, width)
			if n != length || k != capacity {
				t.Fatalf("width %d: got len %d, cap %d", width, n, k)
			}
			size := uintptr(capacity) * width
			for i, b := range unsafe.Slice((*byte)(q), size) {
				if b != byte(1+37*i) {
					t.Fatalf("width %d, length %d: byte %d = %d", width, length, i, b)
				}
			}
			runtime.OwnershipFree(q, size)
		}
	}
}

// The logical prefix includes a zero-length row with storage. The spare
// slot contains a live but unrelated allocation and must stay untouched.
func TestOwnershipDropRows(t *testing.T) {
	before, pages := runtime.OwnershipPoolBits()
	allocate := func(size int) []byte {
		p := runtime.OwnershipAlloc(uintptr(size))
		return unsafe.Slice((*byte)(p), size)
	}
	spare := allocate(16)
	spare[0] = 42
	rows := [][]byte{nil, {}, allocate(12)[:0], allocate(1024)[:13], allocate(131073), spare}
	prefix := rows[:len(rows)-1]
	runtime.OwnershipDropRows(prefix)
	for i, b := range prefix {
		if b != nil {
			t.Fatalf("row %d still holds a header", i)
		}
	}
	if got := rows[len(prefix)]; len(got) != len(spare) || &got[0] != &spare[0] || got[0] != 42 {
		t.Fatal("touched spare slot")
	}
	runtime.OwnershipFree(unsafe.Pointer(&spare[0]), uintptr(len(spare)))
	if after, rest := runtime.OwnershipPoolBits(); after != before || rest != pages {
		t.Fatal("row storage still live")
	}
}
