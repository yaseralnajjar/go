// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// With goownership.heap, the statistics would include the objects of the tests
// themselves.

//go:build (goownership || goownership.nogc) && !goownership.heap

package runtime_test

import (
	"fmt"
	"internal/testenv"
	"math/rand/v2"
	"os"
	. "runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// startOwnalloc prepares for a test that uses the allocator. It turns the
// garbage collector off until the test ends, empties the caches, and
// returns the statistics at that point.
func startOwnalloc(t testing.TB) OwnStats {
	percent := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(percent) })
	Ownflush()
	return ReadOwnStats()
}

// checkOwnflush checks that nothing allocated since base is still held once
// the caches are empty.
func checkOwnflush(t *testing.T, base OwnStats) {
	t.Helper()
	if got := ReadOwnStats(); got.Live != base.Live {
		t.Errorf("%d live bytes, want %d", got.Live, base.Live)
	}
	Ownflush()
	if got := ReadOwnStats(); got.WithoutRecords() != base.WithoutRecords() {
		t.Errorf("after flush: %+v, want %+v", got, base)
	}
}

// An ownObject is an allocation filled with a pattern.
type ownObject struct {
	p    unsafe.Pointer
	size uintptr
	seed byte
}

func (o ownObject) bytes() []byte { return unsafe.Slice((*byte)(o.p), o.size) }

// newOwnObject allocates an object, checks that it is zeroed and fills it.
func newOwnObject(size uintptr, seed byte) (ownObject, error) {
	o := ownObject{Ownalloc(size), size, seed}
	b := o.bytes()
	for i, v := range b {
		if v != 0 {
			return o, fmt.Errorf("new object %p of size %d: byte %d is %#x", o.p, size, i, v)
		}
		b[i] = seed + byte(i)
	}
	return o, nil
}

// free checks that the object has not changed and frees it.
func (o ownObject) free() error {
	for i, v := range o.bytes() {
		if v != o.seed+byte(i) {
			return fmt.Errorf("object %p of size %d: byte %d is %#x, want %#x", o.p, o.size, i, v, o.seed+byte(i))
		}
	}
	Ownfree(o.p, o.size)
	return nil
}

func TestOwnallocSizes(t *testing.T) {
	base := startOwnalloc(t)

	if p := Ownalloc(0); p != OwnZeroBase() {
		t.Errorf("Ownalloc(0) = %p, want %p", p, OwnZeroBase())
	}
	Ownfree(Ownalloc(0), 0)

	sizes := []uintptr{32761, 32769, 40960, 40961, 1<<20 - 1, 1 << 20, 1<<20 + 1}
	for _, class := range OwnSizeClasses() {
		sizes = append(sizes, uintptr(class)-1, uintptr(class), uintptr(class)+1)
	}
	for _, size := range sizes {
		if size == 0 {
			continue
		}
		before := ReadOwnStats().Live
		rounded := OwnRoundedSize(size)
		// The heap aligns an object to the largest power of 2 that
		// divides its rounded size, up to the page size.
		align := min(rounded&-rounded, 8192)
		// Fill several spans, and then use each object again.
		n := int(3 * OwnSpanSize(size) / rounded)
		for range 2 {
			var objs []ownObject
			for i := range n {
				// The whole size class must be zeroed and usable.
				o, err := newOwnObject(rounded, byte(i+1))
				if err != nil {
					t.Fatal(err)
				}
				if uintptr(o.p)%align != 0 {
					t.Fatalf("object of size %d at %p, want alignment %d", size, o.p, align)
				}
				objs = append(objs, o)
			}
			if got, want := ReadOwnStats().Live-before, uint64(n)*uint64(rounded); got != want {
				t.Fatalf("%d objects of size %d: %d live bytes, want %d", n, size, got, want)
			}
			for _, o := range objs {
				// Any size in the class will do.
				o.size = size
				if err := o.free(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	checkOwnflush(t, base)
}

// randOwnSize returns a random size. Small sizes are the most frequent, and
// one in 32 needs its own span.
func randOwnSize(r *rand.Rand) uintptr {
	if r.IntN(32) == 0 {
		return 32769 + uintptr(r.IntN(100000))
	}
	return 1 + uintptr(r.IntN(2<<r.IntN(15)))
}

// Allocate and free concurrently. Half of the objects are freed by
// another goroutine. Flushes and stack growth happen at the same time.
func TestOwnallocConcurrent(t *testing.T) {
	base := startOwnalloc(t)
	defer GOMAXPROCS(GOMAXPROCS(8))

	const workers = 8
	rounds := 60000
	if testing.Short() {
		rounds /= 10
	}

	stop := make(chan bool)
	var flusher, wg sync.WaitGroup
	flusher.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				Ownflush()
				Gosched()
			}
		}
	})

	exchange := make(chan ownObject, 100)
	for w := range workers {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(1, uint64(w)))
			var live []ownObject
			for i := range rounds {
				if len(live) < 200 && r.IntN(2) == 0 {
					var o ownObject
					var err error
					size, seed := randOwnSize(r), byte(r.Uint32())
					if i%64 == 0 {
						// Start near the end of a small stack.
						done := make(chan bool)
						go func() {
							o, err = newOwnObjectDeep(size, seed, r.IntN(20))
							close(done)
						}()
						<-done
					} else {
						o, err = newOwnObject(size, seed)
					}
					if err != nil {
						t.Error(err)
						return
					}
					select {
					case exchange <- o:
					default:
						live = append(live, o)
					}
					continue
				}
				var o ownObject
				select {
				case o = <-exchange:
				default:
					if len(live) == 0 {
						continue
					}
					k := r.IntN(len(live))
					o = live[k]
					live[k] = live[len(live)-1]
					live = live[:len(live)-1]
				}
				if err := o.free(); err != nil {
					t.Error(err)
					return
				}
			}
			for _, o := range live {
				if err := o.free(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	flusher.Wait()
	close(exchange)
	for o := range exchange {
		if err := o.free(); err != nil {
			t.Error(err)
		}
	}
	checkOwnflush(t, base)
}

//go:noinline
func newOwnObjectDeep(size uintptr, seed byte, depth int) (ownObject, error) {
	if depth == 0 {
		return newOwnObject(size, seed)
	}
	var frame [100]byte
	o, err := newOwnObjectDeep(size, seed+frame[depth], depth-1)
	return o, err
}

// Allocate on one P and free on another. Everything the allocator holds
// must stay within the objects in flight plus what the caches may keep.
func TestOwnallocCrossP(t *testing.T) {
	defer GOMAXPROCS(GOMAXPROCS(4))
	const inFlight = 256
	for _, size := range []uintptr{8, 48, 256, 4096, 16384, 65536} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			base := startOwnalloc(t)
			n := min(1<<20, 1<<30/int(size))
			if testing.Short() {
				n /= 8
			}
			c := make(chan unsafe.Pointer, inFlight)
			go func() {
				for range n {
					p := Ownalloc(size)
					*(*int32)(p) = OwnPid()
					c <- p
				}
				close(c)
			}()
			var peak uint64
			i, crossed := 0, 0
			for p := range c {
				if *(*int32)(p) != OwnPid() {
					crossed++
				}
				Ownfree(p, size)
				if i++; i%(n/1024) == 0 {
					peak = max(peak, ReadOwnStats().Mapped-base.Mapped)
				}
			}

			// Objects in use are in the channel, held by one of the two
			// goroutines, or cached. Allow as much again for free objects
			// in the same spans, and a few spans that are nearly empty.
			objs, _ := OwnCacheLimit(size)
			used := inFlight + 2 + objs*uintptr(GOMAXPROCS(0))
			limit := uint64(2*used*size + 4*OwnSpanSize(size))
			t.Logf("%d of %d objects freed on another P, %d KiB in total, peak %d KiB, limit %d KiB",
				crossed, n, uint64(n)*uint64(size)>>10, peak>>10, limit>>10)
			if crossed < n/100 {
				t.Errorf("only %d of %d objects freed on another P", crossed, n)
			}
			if peak > limit {
				t.Errorf("%d bytes mapped, want at most %d", peak, limit)
			}
			checkOwnflush(t, base)
		})
	}
}

// After a burst, only the caches may hold memory. A flush releases that as
// well, including the caches of Ps that no longer exist.
func TestOwnallocBurst(t *testing.T) {
	const procs = 12 // more than the first table of caches has room for
	defer GOMAXPROCS(GOMAXPROCS(procs))
	base := startOwnalloc(t)

	const workers, bytes = 16, 4 << 20
	var peak OwnStats
	for round := range 3 {
		var wg sync.WaitGroup
		objs := make([][]ownObject, workers)
		for w := range objs {
			wg.Go(func() {
				r := rand.New(rand.NewPCG(uint64(round), uint64(w)))
				for total := uintptr(0); total < bytes; {
					size := randOwnSize(r)
					total += size
					objs[w] = append(objs[w], ownObject{p: Ownalloc(size), size: size})
				}
			})
		}
		wg.Wait()
		peak = ReadOwnStats()
		if peak.Live < base.Live+workers*bytes {
			t.Fatalf("%d live bytes after allocating %d", peak.Live-base.Live, workers*bytes)
		}
		for w := range objs {
			wg.Go(func() {
				// Free the objects that another goroutine allocated.
				for _, o := range objs[(w+1)%workers] {
					Ownfree(o.p, o.size)
				}
			})
		}
		wg.Wait()
	}

	got := ReadOwnStats()
	_, limit := OwnCacheLimit(1)
	t.Logf("peak %+v, after free %+v, cache limit per P %d", peak, got, limit)
	if got.Cached > uint64(limit*procs) {
		t.Errorf("%d bytes cached, want at most %d", got.Cached, limit*procs)
	}
	GOMAXPROCS(1)
	checkOwnflush(t, base)
}

// Flushes must not keep other goroutines from stopping the world.
func TestOwnflushFair(t *testing.T) {
	startOwnalloc(t)
	defer GOMAXPROCS(GOMAXPROCS(4))
	var stop atomic.Bool
	var flushes atomic.Int64
	var wg sync.WaitGroup
	wg.Go(func() {
		for !stop.Load() {
			Ownflush()
			flushes.Add(1)
		}
	})
	for flushes.Load() == 0 {
		Gosched()
	}
	const n = 21
	var waits []int64 // number of flushes during each call
	for range n {
		// Let the flusher have the semaphore again.
		time.Sleep(100 * time.Microsecond)
		before := flushes.Load()
		ReadOwnStats()
		waits = append(waits, flushes.Load()-before)
	}
	stop.Store(true)
	wg.Wait()
	slices.Sort(waits)
	if median := waits[n/2]; median > 10 {
		t.Errorf("stopping the world waited for %d flushes, want at most 10", median)
	}
	t.Logf("flushes during each stop of the world: %v", waits)
}

// Each P must stay within the cache limit for each class.
func TestOwnallocCacheLimit(t *testing.T) {
	defer GOMAXPROCS(GOMAXPROCS(1))
	base := startOwnalloc(t)
	for _, class := range OwnSizeClasses() {
		size := uintptr(class)
		limit, _ := OwnCacheLimit(size)
		if limit == 0 || limit > 1 && limit*size > 16<<10 {
			t.Errorf("size %d: caches %d objects", size, limit)
		}
		var objs []unsafe.Pointer
		for range 3*limit + 1 {
			objs = append(objs, Ownalloc(size))
		}
		for _, p := range objs {
			Ownfree(p, size)
			if got := max(OwnCached(size), ReadOwnStats().WithoutRecords().Cached); got > uint64(limit*size) {
				t.Fatalf("size %d: %d bytes cached, want at most %d", size, got, limit*size)
			}
		}
		Ownflush()
	}
	checkOwnflush(t, base)
}

func TestOwnallocSystemStack(t *testing.T) {
	base := startOwnalloc(t)
	for _, size := range []uintptr{0, 1, 1024, 32768, 100000} {
		OwnallocSystemStack(size)
	}
	checkOwnflush(t, base)
}

var ownallocGlobal [64]byte

// An ownInvalidTest is a function that misuses the allocator, and the error
// that it causes.
type ownInvalidTest struct {
	name string
	f    func()
	want string
}

// ownInvalidTests has more tests for some builds.
var ownInvalidTests []ownInvalidTest

func TestOwnallocInvalid(t *testing.T) {
	const (
		notObject = "fatal error: ownfree: not an allocated object"
		interior  = "fatal error: ownfree: pointer to the interior of an object"
		wrongSize = "fatal error: ownfree: wrong size"
		double    = "fatal error: ownfree: double free"
	)
	tests := []ownInvalidTest{
		{"Double", func() {
			p := Ownalloc(48)
			Ownfree(p, 48)
			Ownfree(p, 48)
		}, double},
		{"DoubleInlineBits", func() {
			p := Ownalloc(2048)
			Ownfree(p, 2048)
			Ownfree(p, 2048)
		}, double},
		{"DoubleNotLast", func() {
			p := Ownalloc(8)
			for range 1000 {
				Ownfree(Ownalloc(8), 8)
				defer Ownfree(Ownalloc(8), 8)
			}
			Ownfree(p, 8)
			for range 10 {
				q := Ownalloc(8)
				defer Ownfree(q, 8)
				r := Ownalloc(8)
				Ownfree(r, 8)
				Ownfree(r, 8)
			}
		}, double},
		{"DoubleAfterFlush", func() {
			// The other object keeps the span.
			p, _ := Ownalloc(48), Ownalloc(48)
			Ownfree(p, 48)
			Ownflush()
			Ownfree(p, 48)
		}, double},
		{"DoubleOtherP", func() {
			defer GOMAXPROCS(GOMAXPROCS(2))
			p := Ownalloc(48)
			pid := OwnPid()
			Ownfree(p, 48)
			done := make(chan bool)
			go func() {
				for OwnPid() == pid {
				}
				Ownfree(p, 48)
				close(done)
			}()
			for { // Keep this P busy.
				select {
				case <-done:
					return
				default:
				}
			}
		}, double},
		{"DoubleRacing", func() {
			defer GOMAXPROCS(GOMAXPROCS(4))
			p := Ownalloc(48)
			var ready atomic.Int32
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					for ready.Add(1); ready.Load() < 2; {
					}
					Ownfree(p, 48)
				})
			}
			wg.Wait()
		}, double},
		{"DoubleReused", func() {
			p := Ownalloc(48)
			OwnfreeLate(p, 48, func() {
				Ownfree(p, 48)
				Ownflush()
				// Fill the page with 64 objects, so that both the old
				// bitmap and the one in the new mspan have all bits set.
				n := 0
				for range 100000 {
					q := Ownalloc(128)
					for i := range 128 {
						*(*byte)(unsafe.Add(q, i)) = 0xff
					}
					if uintptr(q)&^8191 == uintptr(p)&^8191 {
						if n++; n == 64 {
							return
						}
					}
				}
				fmt.Println("span not reused")
				os.Exit(0)
			})
		}, double},
		{"DoubleLargeReused", func() {
			p := Ownalloc(100000)
			OwnfreeLate(p, 100000, func() {
				Ownfree(p, 100000)
				Ownalloc(200000)
			})
		}, double},
		{"SpanFreed", func() {
			p := Ownalloc(48)
			Ownfree(p, 48)
			Ownflush()
			Ownfree(p, 48)
		}, notObject},
		{"DoubleLarge", func() {
			p := Ownalloc(100000)
			Ownfree(p, 100000)
			Ownfree(p, 100000)
		}, notObject},
		{"Nil", func() { Ownfree(nil, 48) }, notObject},
		{"Global", func() { Ownfree(unsafe.Pointer(&ownallocGlobal), 64) }, notObject},
		{"Heap", func() { Ownfree(unsafe.Pointer(new([48]byte)), 48) }, notObject},
		{"Stack", func() { Ownfree(OwnStackSpan(), 2048) }, notObject},
		{"NotCanonical", func() { Ownfree(unsafe.Pointer(uintptr(1<<60)), 48) }, notObject},
		{"ZeroSize", func() { Ownfree(Ownalloc(8), 0) }, notObject},
		{"ZeroBase", func() { Ownfree(Ownalloc(0), 8) }, notObject},
		{"Bitmap", func() {
			// The bitmap is at the end of the page.
			p := uintptr(Ownalloc(8))
			Ownfree(unsafe.Pointer(p|8191&^7), 8)
		}, notObject},
		{"Interior", func() { Ownfree(unsafe.Add(Ownalloc(48), 8), 48) }, interior},
		{"InteriorLarge", func() { Ownfree(unsafe.Add(Ownalloc(100000), 8192), 100000) }, interior},
		{"SizeSmaller", func() { Ownfree(Ownalloc(48), 32) }, wrongSize},
		{"SizeLarger", func() { Ownfree(Ownalloc(48), 49) }, wrongSize},
		{"SizeSmallAsLarge", func() { Ownfree(Ownalloc(32768), 32769) }, wrongSize},
		{"SizeLargeAsSmall", func() { Ownfree(Ownalloc(32769), 32768) }, wrongSize},
		{"SizeOverflow", func() { Ownfree(Ownalloc(32769), ^uintptr(0)) }, wrongSize},
		{"AllocOverflow", func() { Ownalloc(^uintptr(0)) }, "fatal error: out of memory"},
		{"NoP", func() { OwnallocBadContext(false) }, "fatal error: ownalloc or ownfree without a P"},
		{"Signal", func() { OwnallocBadContext(true) }, "fatal error: ownalloc or ownfree during signal"},
	}
	tests = append(tests, ownInvalidTests...)

	const key = "GO_TEST_OWNALLOC_INVALID"
	if name := os.Getenv(key); name != "" {
		startOwnalloc(t)
		for _, tt := range tests {
			if tt.name == name {
				tt.f()
				fmt.Println("no error")
				os.Exit(0)
			}
		}
		t.Fatalf("no test named %s", name)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := testenv.Command(t, testenv.Executable(t), "-test.run=^TestOwnallocInvalid$")
			cmd = testenv.CleanCmdEnv(cmd)
			cmd.Env = append(cmd.Env, key+"="+tt.name)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tt.want+"\n") {
				t.Errorf("got %v, want %q in output:\n%s", err, tt.want, out)
			}
		})
	}
}

// FuzzOwnalloc runs a sequence of operations on the allocator and on a
// model that maps the address of each live object to its size. The model
// predicts the statistics, and that no two objects overlap.
func FuzzOwnalloc(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0, 1, 1, 0, 0, 2, 0, 0})
	f.Add([]byte{0, 0, 32, 0, 1, 32, 0, 0, 128, 1, 1, 0, 1, 1, 0, 3, 0, 0, 1, 0, 0})
	// Reuse an object that has its own span.
	f.Add([]byte{0, 0, 200, 1, 0, 0, 0, 0, 200, 1, 0, 0})
	// Cover classes with more than 64 objects in a span, and larger ones.
	var many []byte
	for i := range 200 {
		many = append(many, 0, byte(i%8), 0, 0, byte(i*37), byte(i%5))
	}
	for i := range 150 {
		many = append(many, 1, byte(i*91), 0)
	}
	f.Add(append(many, many...))

	f.Fuzz(func(t *testing.T, ops []byte) {
		base := startOwnalloc(t)
		var live []ownObject
		var bytes uint64
		check := func() OwnStats {
			t.Helper()
			got := ReadOwnStats()
			if got.Live-base.Live != bytes {
				t.Fatalf("%d live bytes, want %d", got.Live-base.Live, bytes)
			}
			if got.Live+got.Cached > got.Mapped {
				t.Fatalf("inconsistent statistics %+v", got)
			}
			return got
		}
		free := func(k int) {
			o := live[k]
			live[k] = live[len(live)-1]
			live = live[:len(live)-1]
			bytes -= uint64(OwnRoundedSize(o.size))
			if err := o.free(); err != nil {
				t.Fatal(err)
			}
		}
		for ; len(ops) >= 3; ops = ops[3:] {
			arg := int(ops[1]) | int(ops[2])<<8
			switch ops[0] % 4 {
			case 0: // allocate
				size := uintptr(arg) + 1
				o, err := newOwnObject(size, byte(arg*7+1))
				if err != nil {
					t.Fatal(err)
				}
				start, end := uintptr(o.p), uintptr(o.p)+OwnRoundedSize(size)
				for _, l := range live {
					if start < uintptr(l.p)+OwnRoundedSize(l.size) && uintptr(l.p) < end {
						t.Fatalf("object %p of size %d overlaps %p of size %d", o.p, size, l.p, l.size)
					}
				}
				live = append(live, o)
				bytes += uint64(OwnRoundedSize(size))
			case 1: // free
				if len(live) != 0 {
					free(arg % len(live))
				}
			case 2: // free on another goroutine
				if len(live) != 0 {
					done := make(chan bool)
					go func() {
						defer close(done)
						o := live[arg%len(live)]
						Ownfree(o.p, o.size)
					}()
					<-done
					k := arg % len(live)
					bytes -= uint64(OwnRoundedSize(live[k].size))
					live[k] = live[len(live)-1]
					live = live[:len(live)-1]
				}
			case 3: // flush
				Ownflush()
				if got := check().WithoutRecords(); got.Cached != 0 {
					t.Fatalf("%d bytes cached after flush", got.Cached)
				}
			}
		}
		check()
		for len(live) > 0 {
			free(len(live) - 1)
		}
		checkOwnflush(t, base)
	})
}

type ownallocAPI struct {
	name  string
	alloc func(uintptr) unsafe.Pointer
	free  func(unsafe.Pointer, uintptr)
}

// ownallocAPIs has the allocators to compare. Some builds have another one.
var ownallocAPIs = []ownallocAPI{{"Ownalloc", Ownalloc, Ownfree}}

// Allocate and free an object while others are live.
func BenchmarkOwnalloc(b *testing.B) {
	startOwnalloc(b)
	for _, size := range []uintptr{48, 256, 2048, 16384} {
		for _, live := range []int{0, 1000} {
			for _, api := range ownallocAPIs {
				b.Run(fmt.Sprintf("size=%d/live=%d/%s", size, live, api.name), func(b *testing.B) {
					held := make([]unsafe.Pointer, live)
					for i := range held {
						held[i] = api.alloc(size)
					}
					for b.Loop() {
						api.free(api.alloc(size), size)
					}
					for _, p := range held {
						api.free(p, size)
					}
				})
			}
		}
	}
}

// Allocate 100 objects and then free them, which exceeds the cache limits.
func BenchmarkOwnallocBatch(b *testing.B) {
	startOwnalloc(b)
	for _, size := range []uintptr{48, 256, 2048, 16384} {
		for _, api := range ownallocAPIs {
			b.Run(fmt.Sprintf("size=%d/%s", size, api.name), func(b *testing.B) {
				var objs [100]unsafe.Pointer
				for b.Loop() {
					for i := range objs {
						objs[i] = api.alloc(size)
					}
					for _, p := range objs {
						api.free(p, size)
					}
				}
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(objs)), "ns/object")
			})
		}
	}
}

func BenchmarkOwnallocParallel(b *testing.B) {
	startOwnalloc(b)
	for _, api := range ownallocAPIs {
		b.Run(api.name, func(b *testing.B) {
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					api.free(api.alloc(256), 256)
				}
			})
		})
	}
}
