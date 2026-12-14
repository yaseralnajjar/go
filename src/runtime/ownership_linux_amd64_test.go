// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"internal/testenv"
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
	jobs := make(chan ownedBlock, workers)
	var producers, consumers sync.WaitGroup
	for id := range workers {
		producers.Go(func() {
			for i := range rounds {
				sizes := [...]uintptr{1, 64, 65, 256, 257, 4096, 4097, 8192, 8193}
				size := sizes[(id+i)%len(sizes)]
				b := ownedBlock{runtime.OwnershipAlloc(size), size, byte(1 + (i+id)%255)}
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
			runtime.OwnershipFree(runtime.OwnershipClaimSpan(), runtime.OwnershipPageBytes)
		case "span-interior":
			runtime.OwnershipFree(unsafe.Add(runtime.OwnershipClaimSpan(), runtime.OwnershipPageBytes), runtime.OwnershipSpanBytes)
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
	for _, op := range []string{"empty", "nil", "span-size", "span-interior", "adjacent-pages", "cell-size", "page-size", "page-overflow", "cell-interior", "page-interior", "cell-twice", "page-twice"} {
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
		p := runtime.OwnershipClaimSpan()
		if p == nil {
			t.Fatalf("full at %d", i)
		}
		blocks[i] = ownedBlock{p, size, byte(i + 1)}
		data := blocks[i].bytes()
		for j := range data {
			data[j] = blocks[i].tag
		}
	}
	if p := runtime.OwnershipClaimSpan(); p != nil {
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
					b.ptr = runtime.OwnershipClaimSpan()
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
