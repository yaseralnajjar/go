// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unix && goownership.nogc && goownership.heap

package main

import (
	"fmt"
	"internal/goexperiment"
	"internal/synctest"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
	"weak"
)

func init() {
	register("OwnHeapForms", OwnHeapForms)
	register("OwnHeapKept", OwnHeapKept)
	register("OwnHeapExchange", OwnHeapExchange)
	register("OwnHeapLookup", OwnHeapLookup)
	register("OwnHeapStats", OwnHeapStats)
	register("OwnHeapSame", OwnHeapSame)
	register("OwnHeapCaps", OwnHeapCaps)
	register("OwnHeapInvalid", OwnHeapInvalid)
}

//go:linkname ownrelease runtime.ownrelease
//go:noescape
func ownrelease(p unsafe.Pointer)

//go:linkname ownsame runtime.ownsame
//go:noescape
func ownsame(p, q unsafe.Pointer) bool

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

//go:linkname ownkept runtime.ownkept
func ownkept() (objects, bytes int64)

//go:linkname ownignored runtime.ownignored
//go:noescape
func ownignored(f func(pc uintptr, stack, kept, heap uint64))

// ownIgnored has the number of releases without an effect, by reason.
type ownIgnored struct{ stack, kept, heap uint64 }

func readOwnIgnored() (sum ownIgnored) {
	ownignored(func(_ uintptr, stack, kept, heap uint64) {
		sum.stack += stack
		sum.kept += kept
		sum.heap += heap
	})
	return sum
}

// ownLimitTime makes sure that this process ends, even if it is stuck in a loop
// that nothing can interrupt.
func ownLimitTime() {
	const seconds = 300
	if err := syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: seconds, Max: seconds}); err != nil {
		panic(err)
	}
	time.AfterFunc(seconds*time.Second, func() { panic("timed out") })
}

func ownFail(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
	os.Exit(1)
}

type ownNode struct {
	next *ownNode
	name string
	v    [3]int
}

func (n *ownNode) sum() int { return n.v[0] + n.v[1] }

// Values that the compiler does not know.
var (
	ownN      = 40
	ownOne    = 1
	ownInts   = []int{1, 2, 3, 4, 5}
	ownNil    []int
	ownString = "a string of more than 32 bytes, so that it needs the heap"
	ownBytes  = []byte(ownString)
	ownRunes  = []rune(ownString)
	ownValue  = ownNode{name: "value"}
)

func ownFunc(f func() int) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&f)) }
func ownBox(x any) unsafe.Pointer         { return (*[2]unsafe.Pointer)(unsafe.Pointer(&x))[1] }

// ownNew allocates a T on the heap, even if the caller does not need that.
//
//go:noinline
func ownNew[T any]() *T { return new(T) }

// An ownForm is a function that contains one form of allocation, and returns a
// pointer into the result.
type ownForm struct {
	name string
	new  func() unsafe.Pointer
}

// ownForms has the forms that allocate one object.
var ownForms = []ownForm{
	{"new", func() unsafe.Pointer { return unsafe.Pointer(new([6]int)) }},
	{"new byte", func() unsafe.Pointer { return unsafe.Pointer(new(byte)) }},
	{"new pointer", func() unsafe.Pointer { return unsafe.Pointer(new(*int)) }},
	{"new large", func() unsafe.Pointer { return unsafe.Pointer(new([100000]byte)) }},
	{"composite literal", func() unsafe.Pointer { return unsafe.Pointer(&ownNode{v: [3]int{ownN}}) }},
	{"variable", func() unsafe.Pointer { x := ownN; return unsafe.Pointer(&x) }},
	{"field", func() unsafe.Pointer { return unsafe.Pointer(&new(ownNode).v[2]) }},
	{"slice literal", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData([]int{ownN, 2, 3})) }},
	{"make", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(make([]int, 8))) }},
	{"make variable", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(make([]byte, ownN))) }},
	{"make pointers", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(make([]*int, ownN))) }},
	{"make pointers with header", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(make([]*int, 10*ownN))) }},
	{"make pointers large", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(make([]*int, 1000*ownN))) }},
	{"make element", func() unsafe.Pointer { return unsafe.Pointer(&make([]int, ownN)[ownN-1]) }},
	{"make and copy", func() unsafe.Pointer {
		s := make([]int, len(ownInts))
		copy(s, ownInts)
		return unsafe.Pointer(&s[0])
	}},
	{"append", func() unsafe.Pointer { return unsafe.Pointer(&append(ownInts[:3:3], ownN)[3]) }},
	{"append slice", func() unsafe.Pointer { return unsafe.Pointer(&append([]byte(nil), ownString...)[0]) }},
	{"append zeros", func() unsafe.Pointer { return unsafe.Pointer(&append([]*int(nil), make([]*int, ownN)...)[0]) }},
	{"concatenate", func() unsafe.Pointer { return unsafe.Pointer(unsafe.StringData(ownString + ownString)) }},
	{"string from bytes", func() unsafe.Pointer { return unsafe.Pointer(unsafe.StringData(string(ownBytes))) }},
	{"string from rune", func() unsafe.Pointer { return unsafe.Pointer(unsafe.StringData(string(rune(ownN + 1000)))) }},
	{"string from runes", func() unsafe.Pointer { return unsafe.Pointer(unsafe.StringData(string(ownRunes))) }},
	{"bytes from string", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData([]byte(ownString))) }},
	{"runes from string", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData([]rune(ownString))) }},
	{"closure", func() unsafe.Pointer { x := ownN; return ownFunc(func() int { return x }) }},
	{"method value", func() unsafe.Pointer { return ownFunc(ownBase.sum) }},
	{"box uint16", func() unsafe.Pointer { return ownBox(uint16(ownN + 1000)) }},
	{"box uint32", func() unsafe.Pointer { return ownBox(uint32(ownN + 1000)) }},
	{"box int", func() unsafe.Pointer { return ownBox(ownN + 1000) }},
	{"box string", func() unsafe.Pointer { return ownBox(ownString) }},
	{"box slice", func() unsafe.Pointer { return ownBox(ownInts) }},
	{"box struct", func() unsafe.Pointer { return ownBox(ownValue) }},
	{"box array", func() unsafe.Pointer { return ownBox([2]int{ownN}) }},
	{"channel", func() unsafe.Pointer { c := make(chan int, ownN); return *(*unsafe.Pointer)(unsafe.Pointer(&c)) }},
	{"channel of pointers", func() unsafe.Pointer { c := make(chan *int, ownN); return *(*unsafe.Pointer)(unsafe.Pointer(&c)) }},
	{"reflect.New", func() unsafe.Pointer { return reflect.New(reflect.TypeFor[ownNode]()).UnsafePointer() }},
}

var ownBase = &ownNode{v: [3]int{1, 2}}

// ownStatic has forms that may allocate, but do not with these values.
var ownStatic = []ownForm{
	{"nil", func() unsafe.Pointer { return nil }},
	{"global", func() unsafe.Pointer { return unsafe.Pointer(&ownN) }},
	{"new of size 0", func() unsafe.Pointer { return unsafe.Pointer(new([0]int)) }},
	{"make of size 0", func() unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(make([]int, ownN-40))) }},
	{"append without growth", func() unsafe.Pointer { return unsafe.Pointer(&append(ownSpace[:ownOne], 1)[0]) }},
	{"concatenate with empty", func() unsafe.Pointer { return unsafe.Pointer(unsafe.StringData(ownString + ownString[:ownN-40])) }},
	{"string from one byte", func() unsafe.Pointer { return unsafe.Pointer(unsafe.StringData(string(ownBytes[:ownOne]))) }},
	{"closure without variables", func() unsafe.Pointer { return ownFunc(func() int { return ownN }) }},
	{"box byte", func() unsafe.Pointer { return ownBox(uint8(ownN)) }},
	{"box bool", func() unsafe.Pointer { return ownBox(ownN == 40) }},
	{"box small int", func() unsafe.Pointer { return ownBox(ownN) }},
	{"box empty string", func() unsafe.Pointer { return ownBox(ownString[:ownN-40]) }},
	{"box nil slice", func() unsafe.Pointer { return ownBox(ownNil) }},
	{"box constant", func() unsafe.Pointer { return ownBox("constant") }},
	{"box size 0", func() unsafe.Pointer { return ownBox(struct{}{}) }},
}

var ownSpace [8]int

// ownOnStack releases a string that is in a buffer on the stack.
//
//go:noinline
func ownOnStack() {
	s := ownString[:4] + ownString[4:4+ownOne]
	ownrelease(unsafe.Pointer(unsafe.StringData(s)))
	if s != ownString[:5] {
		ownFail("the string on the stack has changed") // passing it here would move it to the heap
	}
}

// ownRecords makes the runtime allocate for itself.
func ownRecords() {
	noGCRun(func() { time.Sleep(1) })
	noGCRun(runtime.LockOSThread)
	noGCRecover()
	func() {
		for range 4 {
			defer runtime.Gosched()
		}
	}()
	select {
	case <-noGCDone:
	default:
	}
	// The runtime builds caches for these now and then.
	for i := range 3000 {
		x := ownAssert[i%len(ownAssert)]
		if s, ok := x.(fmt.Stringer); ok {
			ownStringer = s
		}
		switch x := x.(type) {
		case error:
			ownError = x
		case fmt.Stringer:
			ownStringer = x
		}
	}
}

var (
	ownAssert   = []any{reflect.ValueOf(1), time.Second, &ownValue, syscall.EPERM, os.ErrExist, 1, "", time.March}
	ownStringer fmt.Stringer
	ownError    error
)

// OwnHeapForms checks that each form of allocation can be released, and that
// nothing is left after many rounds. OWNHEAP_SKIP is the name of a form that is
// not released once.
func OwnHeapForms() {
	ownLimitTime()
	skip := os.Getenv("OWNHEAP_SKIP")

	check := func(name string, f func() unsafe.Pointer, want int64) {
		ignored := readOwnIgnored()
		objects0, _ := ownlive()
		p := f()
		objects1, bytes := ownlive()
		ownrelease(p)
		objects2, _ := ownlive()
		if objects1-objects0 != want || objects2 != objects0 {
			ownFail("%s: %d live objects, then %d (%d bytes in total), then %d", name, objects0, objects1, bytes, objects2)
		}
		if got := readOwnIgnored(); got != ignored {
			ownFail("%s: ignored releases %+v, then %+v", name, ignored, got)
		}
	}
	for _, f := range ownForms {
		check(f.name, f.new, 1)
	}
	for _, f := range ownStatic {
		check(f.name, f.new, 0)
	}

	ignored := readOwnIgnored()
	ownOnStack()
	if got := readOwnIgnored(); got.stack != ignored.stack+1 {
		ownFail("releasing a string on the stack: ignored releases %+v, then %+v", ignored, got)
	}

	ownRecords()
	for _, rounds := range []int{10, 100} {
		objects0, bytes0 := ownlive()
		for range rounds {
			for _, f := range ownForms {
				p := f.new()
				if f.name == skip {
					skip = ""
					continue
				}
				ownrelease(p)
			}
			for _, f := range ownStatic {
				ownrelease(f.new())
			}
			ownOnStack()
			ownRecords()
		}
		objects1, bytes1 := ownlive()
		if objects1 != objects0 || bytes1 != bytes0 {
			ownFail("%d rounds: %d objects with %d bytes were not released", rounds, objects1-objects0, bytes1-bytes0)
		}
	}
	if got := readOwnIgnored(); got.kept != 0 || got.heap != 0 {
		ownFail("ignored releases: %+v", got)
	}
	fmt.Println("OK")
}

// ownInitial is allocated before main starts, by an initializer.
var ownInitial = func() []*ownNode {
	var nodes []*ownNode
	for i := range 100 {
		nodes = append(nodes, &ownNode{v: [3]int{i}})
	}
	return nodes
}()

const ownInitialDefers = 2000

var ownInitialExit, ownInitialDone chan bool

// Have an initializer leave records of the runtime behind that are in use when
// main starts, and are freed later. Those for defers have the size of ownNode.
func init() {
	if unsafe.Sizeof(ownNode{}) != 48 {
		panic("ownNode has another size than runtime._defer")
	}
	if len(os.Args) != 2 || os.Args[1] != "OwnHeapKept" {
		return
	}
	ownInitialExit, ownInitialDone = make(chan bool), make(chan bool)
	go func() {
		defer func() { ownInitialDone <- true }() // runs last
		for range ownInitialDefers {
			defer func() {}()
		}
		ownInitialDone <- true
		<-ownInitialExit
	}()
	<-ownInitialDone
}

// OwnHeapKept checks that objects from package initialization stay when they
// are released, and that all other memory is used again.
func OwnHeapKept() {
	ownLimitTime()
	close(ownInitialExit)
	<-ownInitialDone
	runtime.GC() // frees most of the records

	kept, keptBytes := ownkept()
	fmt.Printf("%d permanent objects with %d bytes\n", kept, keptBytes)
	if kept < int64(len(ownInitial)) || keptBytes < 48*int64(len(ownInitial)) {
		ownFail("some objects are missing")
	}

	ignored := readOwnIgnored()
	objects0, bytes0 := ownlive()
	for range 2 {
		for _, n := range ownInitial {
			ownrelease(unsafe.Pointer(n))
			ownrelease(unsafe.Pointer(&n.v[2]))
		}
	}
	for range 10 {
		var objects []*ownNode
		for range 2 * ownInitialDefers {
			n := ownNew[ownNode]()
			n.v[0] = -1
			objects = append(objects, n)
		}
		for _, n := range objects {
			ownrelease(unsafe.Pointer(n))
		}
	}
	for i, n := range ownInitial {
		if n.v[0] != i {
			ownFail("object %d has changed: %+v", i, *n)
		}
	}
	got := readOwnIgnored()
	if n := got.kept - ignored.kept; n != uint64(4*len(ownInitial)) {
		ownFail("ignored releases %+v, then %+v", ignored, got)
	}

	// Growing objects has left some behind.
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	for range 100000 {
		ownrelease(unsafe.Pointer(ownNew[ownNode]()))
	}
	runtime.ReadMemStats(&m2)
	if m2.HeapInuse > m1.HeapInuse+1<<20 {
		ownFail("the heap grows from %d to %d bytes", m1.HeapInuse, m2.HeapInuse)
	}
	if objects1, bytes1 := ownlive(); objects1 < objects0 || bytes1 < bytes0 {
		ownFail("%d live objects with %d bytes, then %d with %d", objects0, bytes0, objects1, bytes1)
	}
	fmt.Println("OK")
}

// OwnHeapExchange has threads release the objects of each other.
func OwnHeapExchange() {
	ownLimitTime()
	const threads, slots = 4, 256
	n := 200000
	if os.Getenv("RUNTIME_TEST_SHORT") != "" {
		n = 20000
	}
	var shared [slots]atomic.Pointer[ownPacket]
	var crossed atomic.Int64
	round := func() {
		var wg sync.WaitGroup
		for thread := range threads {
			wg.Go(func() {
				runtime.LockOSThread()
				r := rand.New(rand.NewPCG(1, uint64(thread)))
				count := 0
				for range n {
					p := newOwnPacket(thread, r)
					if p = shared[r.IntN(slots)].Swap(p); p != nil {
						if p.thread != thread {
							count++
						}
						p.release()
					}
				}
				crossed.Add(int64(count))
			})
		}
		wg.Wait()
		for i := range shared {
			if p := shared[i].Swap(nil); p != nil {
				p.release()
			}
		}
	}
	// The goroutines and the WaitGroup are not released.
	round()
	objects0, _ := ownlive()
	var stop atomic.Bool
	trimmed := make(chan bool)
	go func() {
		for !stop.Load() {
			runtime.GC()
		}
		close(trimmed)
	}()
	const rounds = 3
	for range rounds {
		round()
	}
	stop.Store(true)
	<-trimmed
	objects1, _ := ownlive()
	fmt.Printf("%d of %d objects released by another thread, %d objects left\n", crossed.Load(), (rounds+1)*threads*n, objects1-objects0)
	fmt.Printf("lock ranking: %v\n", goexperiment.StaticLockRanking)
	if crossed.Load() < threads*int64(n)/4 {
		ownFail("too few objects released by another thread")
	}
	if objects1-objects0 > 200 {
		ownFail("objects were not released")
	}
	fmt.Println("OK")
}

// An ownPacket is the start of an object of any size.
type ownPacket struct {
	thread int
	size   int
	last   *byte // the last byte of the object
}

func newOwnPacket(thread int, r *rand.Rand) *ownPacket {
	size := int(unsafe.Sizeof(ownPacket{})) + r.IntN(1<<r.IntN(12)) + 1
	if r.IntN(1000) == 0 {
		size += 40000
	}
	b := make([]byte, size)
	for i, v := range b {
		if v != 0 {
			ownFail("new object of size %d: byte %d is %#x", size, i, v)
		}
	}
	p := (*ownPacket)(unsafe.Pointer(&b[0]))
	p.thread, p.size, p.last = thread, size, &b[size-1]
	*p.last = byte(size)
	return p
}

func (p *ownPacket) release() {
	if *p.last != byte(p.size) {
		ownFail("object of size %d has changed", p.size)
	}
	ownrelease(unsafe.Pointer(p.last))
}

// OwnHeapLookup checks the parts of the runtime that look up an object by its
// address.
func OwnHeapLookup() {
	ownLimitTime()
	objects0, _ := ownlive()
	expect := func(what string, want int64) {
		if objects, _ := ownlive(); objects-objects0 != want {
			ownFail("%s: %d live objects, want %d", what, objects-objects0, want)
		}
	}

	// After an association with the runtime ends, an object can be released.
	p := ownNew[ownNode]()
	runtime.SetFinalizer(p, func(*ownNode) { panic("finalizer called") })
	runtime.SetFinalizer(p, nil)
	ownrelease(unsafe.Pointer(p))
	expect("finalizer", 0)

	p = ownNew[ownNode]()
	c := runtime.AddCleanup(p, func(int) { panic("cleanup called") }, 1)
	c.Stop()
	ownrelease(unsafe.Pointer(p))
	// AddCleanup leaves a copy of its argument and a closure.
	expect("cleanup", 2)
	objects0 += 2

	var pinner runtime.Pinner
	pinner.Pin(ownBase) // allocates the Pinner
	expect("Pinner", 1)
	objects0++
	p = ownNew[ownNode]()
	pinner.Pin(p)
	pinner.Pin(p)
	pinner.Unpin()
	ownrelease(unsafe.Pointer(p))
	expect("pinned object", 0)

	p = ownNew[ownNode]()
	if w := weak.Make(p); w.Value() != p || weak.Make(p) != w {
		ownFail("wrong weak pointer")
	}
	expect("weak pointer", 2) // with a handle
	objects0 += 2

	// An association with a bubble ends with the object.
	synctest.Run(func() {
		for range 100 {
			p := ownNew[ownNode]()
			if a := synctest.Associate(p); a != synctest.CurrentBubble {
				ownFail("synctest.Associate: %v", a)
			}
			if !synctest.IsInBubble() || synctest.Associate(p) != synctest.CurrentBubble {
				ownFail("synctest does not find the object")
			}
			ownrelease(unsafe.Pointer(p))
			// This has the same address, usually.
			q := ownNew[ownNode]()
			if synctest.IsAssociated(q) {
				ownFail("a new object is in a bubble")
			}
			ownrelease(unsafe.Pointer(q))
		}
	})

	// Code that makes heavy use of maps, reflection and interfaces.
	m := make(map[string][]any)
	for i := range 1000 {
		k := fmt.Sprint(i % 100)
		m[k] = append(m[k], i, k)
	}
	if s := fmt.Sprint(m["7"]); !strings.HasPrefix(s, "[7 7 107 7 207 7 ") {
		ownFail("m[7] = %s", s)
	}
	t := reflect.StructOf([]reflect.StructField{{Name: "A", Type: reflect.TypeFor[*int]()}, {Name: "B", Type: reflect.TypeFor[string]()}})
	v := reflect.MakeSlice(reflect.SliceOf(t), 0, 0)
	for i := range 1000 {
		e := reflect.New(t).Elem()
		e.Field(0).Set(reflect.ValueOf(&i))
		e.Field(1).SetString(fmt.Sprint(i))
		v = reflect.Append(v, e)
	}
	for i := range v.Len() {
		if *v.Index(i).Field(0).Interface().(*int) != i || v.Index(i).Field(1).String() != fmt.Sprint(i) {
			ownFail("wrong element %d", i)
		}
	}

	func() {
		defer func() {
			if err := fmt.Sprint(recover()); !strings.Contains(err, "WriteHeapDump") {
				ownFail("WriteHeapDump: %s", err)
			}
		}()
		debug.WriteHeapDump(2)
	}()
	fmt.Println("OK")
}

// OwnHeapStats checks the statistics and the heap profile.
func OwnHeapStats() {
	ownLimitTime()
	runtime.MemProfileRate = 1
	samples := []metrics.Sample{{Name: "/gc/heap/allocs:objects"}, {Name: "/gc/heap/frees:objects"}, {Name: "/memory/classes/heap/unused:bytes"}}
	read := func() runtime.MemStats {
		runtime.ReadMemStats(&ownMemStats) // a global variable, not to allocate
		metrics.Read(samples)
		return ownMemStats
	}
	read()
	const n = 1000
	rounds := int64(0)
	check := func(size uint64) error {
		rounds++
		m0 := read()
		allocs, frees := samples[0].Value.Uint64(), samples[1].Value.Uint64()
		var first *byte
		for i := range n {
			p := ownNewBytes(int(size))
			if i == 0 {
				first = p
			} else {
				ownrelease(unsafe.Pointer(p))
			}
		}
		m1 := read()
		ownrelease(unsafe.Pointer(first))
		m2 := read()
		ok := m1.Mallocs-m0.Mallocs == n && m1.Frees-m0.Frees == n-1 && m1.TotalAlloc-m0.TotalAlloc == n*size &&
			m1.HeapObjects-m0.HeapObjects == 1 && m1.HeapAlloc-m0.HeapAlloc == size &&
			m2.Mallocs == m1.Mallocs && m2.Frees-m1.Frees == 1 && m2.HeapAlloc == m0.HeapAlloc &&
			m0.HeapInuse >= m0.HeapAlloc && m1.HeapInuse >= m1.HeapAlloc && m1.HeapSys >= m1.HeapInuse &&
			samples[0].Value.Uint64()-allocs == n && samples[1].Value.Uint64()-frees == n &&
			samples[2].Value.Uint64() < 1<<30
		if ok {
			return nil
		}
		return fmt.Errorf("size %d: wrong statistics\n%+v\n%+v\n%+v\n%+v", size, m0, m1, m2, samples)
	}
	for _, size := range []uint64{8, 48, 1024, 106496} {
		// The runtime may allocate at the same time, to start a thread. That
		// does not go on for long.
		err := check(size)
		for range 10 {
			if err != nil {
				err = check(size)
			}
		}
		if err != nil {
			ownFail("%v", err)
		}
	}

	records := make([]runtime.MemProfileRecord, 10000)
	nrecords, ok := runtime.MemProfile(records, true)
	if !ok {
		panic("too many records")
	}
	var allocs, frees int64
	for _, r := range records[:nrecords] {
		for _, pc := range r.Stack() {
			if runtime.FuncForPC(pc-1).Name() == "main.ownNewBytes" {
				allocs += r.AllocObjects
				frees += r.FreeObjects
			}
		}
	}
	if allocs != rounds*n || frees != rounds*n {
		ownFail("heap profile has %d allocations and %d releases, want %d", allocs, frees, rounds*n)
	}
	ownCrossStats()
	fmt.Println("OK")
}

var ownMemStats runtime.MemStats

//go:noinline
func ownNewBytes(n int) *byte { return &make([]byte, n)[0] }

// ownCrossStats has one thread release what another has allocated, and checks
// that there are never more releases than allocations.
func ownCrossStats() {
	samples := []metrics.Sample{{Name: "/gc/heap/allocs-by-size:bytes"}, {Name: "/gc/heap/frees-by-size:bytes"}}
	// Neither thread may give up its P, since the objects would then be
	// released by the P that has allocated them. So they don't block.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	var objects atomic.Pointer[[]unsafe.Pointer]
	var stop atomic.Bool
	go func() {
		for !stop.Load() {
			if list := objects.Load(); list != nil {
				for _, p := range *list {
					ownrelease(p)
				}
				objects.Store(nil)
			}
		}
	}()
	for i := range 300 {
		var list []unsafe.Pointer
		for size := 4 << 10; size <= 32<<10; size += 2 << 10 {
			for range 1 + i%3 {
				list = append(list, unsafe.Pointer(ownNewBytes(size)))
			}
		}
		objects.Store(&list)
		for objects.Load() != nil {
		}
		metrics.Read(samples)
		allocs, frees := samples[0].Value.Float64Histogram(), samples[1].Value.Float64Histogram()
		for i, n := range allocs.Counts {
			if n < frees.Counts[i] {
				ownFail("size %v: %d allocations and %d releases", allocs.Buckets[i], n, frees.Counts[i])
			}
		}
	}
	stop.Store(true)
}

// OwnHeapCaps prints a hash of the capacities that append chooses. They must be
// those of an ordinary program.
func OwnHeapCaps() {
	ownLimitTime()
	fmt.Printf("%#x\n", ownHeapCaps())
}

// Keep in sync with the function in ownheap_test.go.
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

// OwnHeapSame compares pointers into the same object and into different ones.
func OwnHeapSame() {
	ownLimitTime()
	small := make([]*ownNode, 1000) // many of them are neighbors
	for i := range small {
		small[i] = ownNew[ownNode]()
	}
	large, other := ownNew[[100000]byte](), ownNew[[100000]byte]()
	check := func(name string, p, q unsafe.Pointer, want bool) {
		if ownsame(p, q) != want || ownsame(q, p) != want {
			ownFail("%s: ownsame(%p, %p) and with the operands exchanged is not %v", name, p, q, want)
		}
	}
	for i, n := range small {
		p, last := unsafe.Pointer(n), unsafe.Pointer(&n.v[2])
		check("object", p, p, true)
		check("interior", p, last, true)
		check("two interior", unsafe.Pointer(&n.name), last, true)
		check("nil", p, nil, false)
		check("global", p, unsafe.Pointer(&ownN), false)
		check("large", p, unsafe.Pointer(large), false)
		for _, m := range small[:i] {
			check("neighbor", last, unsafe.Pointer(m), false)
		}
	}
	check("two nil", nil, nil, false)
	check("large", unsafe.Pointer(large), unsafe.Pointer(&large[99999]), true)
	check("two large", unsafe.Pointer(&large[99999]), unsafe.Pointer(other), false)
	check("same global", unsafe.Pointer(&ownN), unsafe.Pointer(&ownN), true)
	check("two globals", unsafe.Pointer(&ownN), unsafe.Pointer(&ownOne), false)

	// Passing these to check would move the variable to the heap.
	var frame [2]int
	x, y, p := unsafe.Pointer(&frame), unsafe.Pointer(&frame[1]), unsafe.Pointer(small[0])
	if !ownsame(x, x) || ownsame(x, y) || ownsame(x, p) || ownsame(p, x) || ownsame(x, nil) {
		ownFail("wrong result for a pointer into the frame")
	}
	fmt.Println("OK")
}

// OwnHeapInvalid makes the invalid release that OWNHEAP_CASE names.
func OwnHeapInvalid() {
	ownLimitTime()
	f := ownInvalid[os.Getenv("OWNHEAP_CASE")]
	if f == nil {
		ownFail("no such case")
	}
	f()
	fmt.Println("no error")
}

var ownInvalid = map[string]func(){
	"Double": func() {
		p := unsafe.Pointer(ownNew[[6]int]())
		ownrelease(p)
		ownrelease(p)
	},
	"DoubleInterior": func() {
		p := ownNew[[6]int]()
		ownrelease(unsafe.Pointer(&p[1]))
		ownrelease(unsafe.Pointer(&p[5]))
	},
	"DoubleOtherThread": func() {
		p := unsafe.Pointer(ownNew[[6]int]())
		done := make(chan bool)
		for range 2 {
			go func() {
				runtime.LockOSThread()
				ownrelease(p)
				done <- true
			}()
			<-done
		}
	},
	"DoubleChannel": func() {
		c := make(chan int)
		ownReleaseChan(c)
		ownReleaseChan(c)
	},
	"DoubleTimer": func() {
		// It is active, so its memory is not free.
		t := time.AfterFunc(time.Hour, ownNop)
		ownrelease(unsafe.Pointer(t))
		runtime.GC()
		ownrelease(unsafe.Pointer(t))
	},
	"DoubleLarge": func() {
		p := unsafe.Pointer(ownNew[[100000]byte]())
		ownrelease(p)
		ownrelease(p)
	},
	"DoubleLargeInterior": func() {
		p := ownNew[[100000]byte]()
		ownrelease(unsafe.Pointer(&p[50000]))
		ownrelease(unsafe.Pointer(&p[99999]))
	},
	"DoubleSpanFreed": func() {
		// No other object has this size, so the trim frees the span.
		p := unsafe.Pointer(ownNew[[24000]byte]())
		ownrelease(p)
		runtime.GC()
		ownrelease(p)
	},
	"DoubleStack": func() {
		const size = 64 << 10
		// Grow stacks until one of them is where an object was. A pointer to the
		// object must not remain, because the runtime would change it when it
		// moves that stack.
		address := make(chan uintptr)
		for range 1000 {
			p := unsafe.Pointer(ownNew[[size]byte]())
			start := uintptr(p)
			ownrelease(p)
			go func() {
				useStack(size / 2)
				var x byte
				address <- uintptr(unsafe.Pointer(&x))
				select {}
			}()
			if x := <-address; x-start < size {
				ownrelease(unsafe.Pointer(x))
				return
			}
		}
		fmt.Println("no stack where the object was")
	},
	"DeadFrame": func() {
		useStack(16 << 10)
		var x byte
		ownrelease(unsafe.Pointer(uintptr(unsafe.Pointer(&x)) - 8<<10))
	},
	"SpanTail": func() {
		// A span of this class ends in a bitmap.
		p := uintptr(unsafe.Pointer(ownNew[uint64]()))
		ownrelease(unsafe.Pointer(p | 8191&^7))
	},
	"Finalizer": func() {
		p := ownNew[ownNode]()
		runtime.SetFinalizer(p, func(*ownNode) {})
		ownrelease(unsafe.Pointer(p))
	},
	"Cleanup": func() {
		p := ownNew[ownNode]()
		runtime.AddCleanup(&p.v[1], func(int) {}, 1)
		ownrelease(unsafe.Pointer(p))
	},
	"Weak": func() {
		p := ownNew[ownNode]()
		weak.Make(p)
		ownrelease(unsafe.Pointer(p))
	},
	"Pinned": func() {
		p := ownNew[ownNode]()
		ownPinner.Pin(p)
		ownrelease(unsafe.Pointer(p))
	},
	"Checkptr": func() {
		// Only if the program is built with checkptr.
		p := unsafe.Pointer(ownNew[[6]int]())
		ownSink = (*int)(unsafe.Pointer(uintptr(p) + uintptr(ownN+8)))
	},
}

var (
	ownPinner runtime.Pinner
	ownSink   *int
)
