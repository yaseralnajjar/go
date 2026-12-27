// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime_test

import (
	"fmt"
	"internal/platform"
	"internal/testenv"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

// ownHeapTags selects the runtime in which each object is released by a call of
// ownrelease.
const ownHeapTags = "-tags=goownership.nogc,goownership.heap"

// TestOwnHeap checks that a program can release what it allocates, and that
// the parts of the runtime that look up objects find them.
func TestOwnHeap(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	for _, name := range []string{"OwnHeapForms", "OwnHeapKept", "OwnHeapExchange", "OwnHeapLookup", "OwnHeapStats", "OwnHeapSame"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runOwnHeap(t, exe, name)
		})
	}
}

// TestOwnHeapWait checks that the memory of a channel or timer that the program
// has released is not used again before the runtime is done with it, that it is
// used again after that, and that not much of it waits.
func TestOwnHeapWait(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	for _, name := range []string{"OwnHeapChannels", "OwnHeapTimers", "OwnHeapWaiting", "OwnHeapPinned"} {
		t.Run(name, func(t *testing.T) {
			var env []string
			if testing.Short() {
				env = append(env, "RUNTIME_TEST_SHORT=1")
			}
			runOwnHeap(t, exe, name, env...)
		})
	}
}

// TestOwnHeapSync checks that a goroutine does not access a lock or condition
// any more when another one can know that it is done with it.
func TestOwnHeapSync(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	var env []string
	if testing.Short() {
		env = append(env, "RUNTIME_TEST_SHORT=1")
	}
	runOwnHeap(t, exe, "OwnHeapSync", env...)
}

// TestOwnMap checks that a map can be released with everything it has
// allocated, that it needs a bounded amount of memory until then, and that it
// works like any other map although it uses some of its memory again.
func TestOwnMap(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	var env []string
	if testing.Short() {
		env = append(env, "RUNTIME_TEST_SHORT=1")
	}
	for _, name := range []string{"OwnMapModel", "OwnMapBound", "OwnMapForms"} {
		t.Run(name, func(t *testing.T) { runOwnHeap(t, exe, name, env...) })
	}
	t.Run("Clobber", func(t *testing.T) {
		runOwnHeap(t, exe, "OwnMapModel", append(env, "GODEBUG=clobberfree=1", "OWNMAP_SEED=2")...)
	})
}

// TestOwnHeapSkip checks that TestOwnHeap notices a single missing release of
// an object, and reports the size of the object.
func TestOwnHeapSkip(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	for _, tt := range []struct {
		form string
		size int
	}{
		{"new", 48},
		{"new byte", 8},
		{"new large", 106496},
		{"make pointers with header", 3200},
		{"append", 48},
		{"string from rune", 8},
		{"closure", 16},
		{"box string", 16},
	} {
		t.Run(tt.form, func(t *testing.T) {
			t.Parallel()
			out := runBuiltTestProg(t, exe, "OwnHeapForms", "OWNHEAP_SKIP="+tt.form)
			if want := fmt.Sprintf("10 rounds: 1 objects with %d bytes were not released\n", tt.size); out != want {
				t.Errorf("output:\n%s\nwant:\n%s", out, want)
			}
		})
	}
}

// TestOwnHeapInvalid checks that invalid operations stop the program.
func TestOwnHeapInvalid(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	for _, tt := range []struct{ name, want string }{
		{"Double", "ownfree: double free"},
		{"DoubleInterior", "ownfree: double free"},
		{"DoubleOtherThread", "ownfree: double free"},
		{"DoubleChannel", "ownfree: double free"},
		{"DoubleTimer", "ownfree: double free"},
		{"DoubleLarge", "ownrelease: not an allocated object"},
		{"DoubleLargeInterior", "ownrelease: not an allocated object"},
		{"DoubleMap", "ownfree: double free"},
		{"DoubleFrameMap", "release of released map"},
		{"DoubleSpanFreed", "ownrelease: not an allocated object"},
		{"DoubleStack", "ownrelease: memory belongs to a stack"},
		{"DeadFrame", "ownrelease: memory belongs to a stack"},
		{"SpanTail", "ownrelease: not an allocated object"},
		{"Finalizer", "ownrelease: object has a finalizer"},
		{"Cleanup", "ownrelease: object has a cleanup"},
		{"Weak", "ownrelease: object has a weak pointer"},
		{"Pinned", "ownrelease: object is pinned"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := runBuiltTestProg(t, exe, "OwnHeapInvalid", "OWNHEAP_CASE="+tt.name)
			if !strings.Contains(out, "fatal error: "+tt.want+"\n") {
				t.Errorf("output:\n%s\nwant: %s", out, tt.want)
			}
		})
	}
}

// TestOwnHeapCaps checks that append makes slices of the same capacity as in an
// ordinary program.
func TestOwnHeapCaps(t *testing.T) {
	exe := buildOwnHeap(t, ownHeapTags)
	want := fmt.Sprintf("%#x\n", ownHeapCaps())
	if got := runBuiltTestProg(t, exe, "OwnHeapCaps"); got != want {
		t.Errorf("hash of capacities is %swant %s", got, want)
	}
}

// Keep in sync with the function in testdata/testprog/ownheap.go.
func ownHeapCaps() (hash uint64) {
	add := func(c int) { hash = hash*1000003 + uint64(c) }
	for i := range 1000 {
		n := i
		if i >= 900 {
			n = i * i / 100 // up to about 10000
		}
		add(cap(append([]byte(nil), make([]byte, n)...)))
		add(cap(append([]*int(nil), make([]*int, n)...)))
		add(cap(append([][3]*int(nil), make([][3]*int, n)...)))
		add(cap(append(make([]string, n), "")))
		add(cap([]byte(strings.Repeat("x", n))))
		add(cap([]rune(strings.Repeat("x", n))))
	}
	return hash
}

// TestOwnHeapCgo checks that passing a pointer to C that would need to be
// checked fails, since the runtime does not know the pointers in the object.
func TestOwnHeapCgo(t *testing.T) {
	testenv.MustHaveCGO(t)
	t.Parallel()
	exe, err := buildTestProg(t, "testprogcgo", ownHeapTags)
	if err != nil {
		t.Fatal(err)
	}
	const want = "cgo argument is an object without pointer information"
	if out := runBuiltTestProg(t, exe, "OwnHeapCgo"); !strings.Contains(out, want) {
		t.Errorf("output:\n%s\nwant: %s", out, want)
	}
	if out := runBuiltTestProg(t, exe, "OwnHeapCgo", "GODEBUG=cgocheck=0"); out != "OK\n" {
		t.Errorf("with cgocheck=0, output:\n%s\nwant OK", out)
	}
}

// TestOwnHeapRace checks that the race detector knows the objects.
func TestOwnHeapRace(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode; builds with -race")
	}
	if !platform.RaceDetectorSupported(runtime.GOOS, runtime.GOARCH) {
		t.Skip("skipping; no race detector")
	}
	testenv.MustHaveCGO(t)
	exe := buildOwnHeap(t, ownHeapTags, "-race")
	for _, name := range []string{"OwnHeapExchange", "OwnHeapLookup", "OwnHeapChannels", "OwnHeapTimers", "OwnHeapSync"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runOwnHeap(t, exe, name, "RUNTIME_TEST_SHORT=1")
		})
	}
	t.Run("Checkptr", func(t *testing.T) {
		t.Parallel()
		out := runBuiltTestProg(t, exe, "OwnHeapInvalid", "OWNHEAP_CASE=Checkptr")
		if !strings.Contains(out, "fatal error: checkptr: ") {
			t.Errorf("output:\n%s\nwant an error from checkptr", out)
		}
	})
}

// TestOwnHeapLockRank checks the order in which the allocator acquires locks.
func TestOwnHeapLockRank(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode; builds with another GOEXPERIMENT")
	}
	t.Setenv("GOEXPERIMENT", "staticlockranking")
	// The additional tag makes buildTestProg build another program.
	exe := buildOwnHeap(t, ownHeapTags+",lockrank")
	for _, name := range []string{"OwnHeapForms", "OwnHeapKept", "OwnHeapExchange", "OwnHeapLookup", "OwnHeapStats", "OwnHeapChannels", "OwnHeapTimers", "OwnHeapWaiting", "OwnHeapSync"} {
		t.Run(name, func(t *testing.T) {
			out := runOwnHeap(t, exe, name, "RUNTIME_TEST_SHORT=1")
			if name == "OwnHeapExchange" && !strings.Contains(out, "lock ranking: true\n") {
				t.Error("the program does not check the order of locks")
			}
		})
	}
}

func buildOwnHeap(t *testing.T, flags ...string) string {
	switch runtime.GOOS {
	case "plan9", "windows", "js", "wasip1":
		t.Skip("skipping; the test program needs a Unix system")
	}
	exe, err := buildTestProg(t, "testprog", flags...)
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func runOwnHeap(t *testing.T, exe, name string, env ...string) string {
	out := runBuiltTestProg(t, exe, name, env...)
	if !strings.HasSuffix(out, "OK\n") {
		t.Fatalf("output:\n%s\nwant OK at the end", out)
	}
	t.Logf("output:\n%s", out)
	return out
}

// ownRelease is runtime.ownrelease if the test itself is built with
// ownHeapTags. Otherwise, the collector does its work.
var ownRelease = func(unsafe.Pointer) {}

// BenchmarkOwnHeap measures an allocation together with its release. The
// memory is not accessed.
func BenchmarkOwnHeap(b *testing.B) {
	b.Run("16", benchmarkOwnHeap[[16]byte])
	b.Run("64", benchmarkOwnHeap[[64]byte])
	b.Run("512", benchmarkOwnHeap[[512]byte])
	b.Run("4096", benchmarkOwnHeap[[4096]byte])
}

func benchmarkOwnHeap[T any](b *testing.B) {
	for _, procs := range []int{1, 4} {
		b.Run(fmt.Sprintf("procs=%d", procs), func(b *testing.B) {
			defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					ownRelease(unsafe.Pointer(new(T)))
				}
			})
		})
	}
}
