// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// This program tests the counts of claims in the runtime, without a compiler that
// uses them. So it takes and gives up all claims by hand. It must not use other
// packages for anything that writes pointers to the heap, since they do not. What
// they allocate during initialization is permanent.
package main

import (
	"os"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"
)

//go:linkname ownretain runtime.ownretain
//go:noescape
func ownretain(p unsafe.Pointer)

//go:linkname ownrelease runtime.ownrelease
//go:noescape
func ownrelease(p unsafe.Pointer)

//go:linkname ownstore runtime.ownstore
func ownstore(slot *unsafe.Pointer, p unsafe.Pointer)

//go:linkname ownmove runtime.ownmove
//go:noescape
func ownmove(typ, dst, src unsafe.Pointer)

//go:linkname owndropframe runtime.owndropframe
//go:noescape
func owndropframe(typ, p unsafe.Pointer)

//go:linkname ownclaimframe runtime.ownclaimframe
//go:noescape
func ownclaimframe(typ, p unsafe.Pointer)

//go:linkname ownclear runtime.ownclear
//go:noescape
func ownclear(typ, p unsafe.Pointer, n uintptr)

//go:linkname ownput runtime.ownput
func ownput(slot *unsafe.Pointer, p unsafe.Pointer)

//go:linkname ownloadptr runtime.ownloadptr
//go:noescape
func ownloadptr(slot *unsafe.Pointer) unsafe.Pointer

//go:linkname ownclaimcount runtime.ownclaimcount
func ownclaimcount(p unsafe.Pointer) int

//go:linkname ownclaimstats runtime.ownclaimstats
func ownclaimstats() (untyped, weak int64)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

type node struct {
	next, other *node
	val         int
}

var tests = map[string]func(){}

func register(name string, f func()) { tests[name] = f }

func main() {
	f := tests[os.Args[1]]
	if f == nil {
		println("unknown test", os.Args[1])
		return
	}
	f()
	println("OK")
}

func fail(msg string, got, want int) {
	println("FAIL:", msg, "got", got, "want", want)
	os.Exit(2)
}

func check(msg string, got, want int) {
	if got != want {
		fail(msg, got, want)
	}
}

// live returns the number of live objects.
func live() int {
	n, _ := ownlive()
	return int(n)
}

//go:noinline
func newnode() *node { return new(node) }

func ptr(n *node) unsafe.Pointer { return unsafe.Pointer(n) }

func count(n *node) int { return ownclaimcount(ptr(n)) }

// set stores p in *slot, which takes a claim of its own.
func set(slot **node, p *node) {
	ownstore((*unsafe.Pointer)(unsafe.Pointer(slot)), ptr(p))
	*slot = p
}

// give stores p in *slot, which takes over the claim of the caller.
func give(slot **node, p *node) {
	set(slot, p)
	ownrelease(ptr(p))
}

// typeOf returns the type of a value in an interface. The value should have no
// pointers, since the runtime takes claims for the copy in the interface.
func typeOf(x any) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&x)) }

var global *node

func init() {
	register("Basic", basic)
	register("Shapes", shapes)
	register("List", list)
	register("Goroutines", goroutines)
	register("Channels", channels)
	register("Atomics", atomics)
	register("Calls", calls)
	register("Finalizers", finalizers)
	register("Keepers", keepers)
	register("Preempt", preempt)
	register("Timers", timers)
	register("Invalid", invalid)
	register("Costs", costs)
}

func basic() {
	base := live()
	a := newnode()
	check("new object", count(a), 1)
	ownretain(ptr(a))
	ownretain(unsafe.Pointer(&a.val)) // interior
	check("two more claims", count(a), 3)
	ownrelease(unsafe.Pointer(&a.other))
	ownrelease(ptr(a))
	check("one left", count(a), 1)

	// Memory that has no claims.
	var frame node
	ownretain(nil)
	ownrelease(nil)
	ownretain(ptr(&frame))
	ownrelease(ptr(&frame))
	ownrelease(unsafe.Pointer(&global))
	ownretain(unsafe.Pointer(unsafe.StringData("static")))

	// A slot has a claim, unless it refers to its own object.
	b := newnode()
	set(&a.next, b)
	set(&a.other, a)
	check("in a slot", count(b), 2)
	check("own object", count(a), 1)
	ownrelease(ptr(b))
	set(&global, a)
	check("in a global", count(a), 2)
	ownrelease(ptr(a))
	check("objects", live()-base, 2)
	set(&global, nil)
	ownrelease(nil)
	check("objects after the drop", live()-base, 0)

	// The slot is in an object that lives only through the old value.
	parent, child := newnode(), newnode()
	set(&child.other, parent)
	give(&parent.next, child)
	ownrelease(ptr(parent)) // a cycle; child.other has the only claim on it
	child = parent.next
	ownstore((*unsafe.Pointer)(unsafe.Pointer(&child.other.next)), nil)
	check("dead, but not free", count(child), 0)
	parent.next = nil
	ownrelease(nil)
	check("objects after the cycle was cut", live()-base, 0)

	// A copy whose source lives only through the old value of the destination.
	head, second, third := newnode(), newnode(), newnode()
	second.val = 42
	give(&second.next, third)
	give(&head.next, second)
	ownmove(typeOf(node{}), ptr(head), ptr(second))
	*head = *second
	check("copied", head.val, 42)
	check("claims of the copy", count(third), 2)
	ownrelease(nil)
	check("claims after the source is gone", count(third), 1)
	ownrelease(ptr(head))
	check("objects after the copy", live()-base, 0)

	// A variable in a frame that has claims.
	x, y := newnode(), newnode()
	src := node{next: x, other: y}
	var v node
	ownmove(typeOf(node{}), ptr(&v), ptr(&src))
	v = src
	check("claim of a frame variable", count(x), 2)
	owndropframe(typeOf(node{}), ptr(&v))
	check("claim after its end", count(x), 1)

	// The same for a parameter, whose words are loans, and for memory that is
	// cleared.
	ownclaimframe(typeOf(node{}), ptr(&v))
	check("claim of a parameter", count(x), 2)
	ownclear(typeOf(node{}), ptr(&v), unsafe.Sizeof(v))
	check("claim after the parameter was cleared", count(x), 1)
	if v != (node{}) {
		fail("cleared", 1, 0)
	}

	// ownput moves the claim of the caller to a slot, and ends that of the slot.
	ownput((*unsafe.Pointer)(unsafe.Pointer(&x.next)), ptr(y))
	x.next = y
	check("claim that was moved", count(y), 1)
	ownretain(ptr(x))
	ownput((*unsafe.Pointer)(unsafe.Pointer(&x.other)), ptr(x))
	x.other = x
	check("moved to its own object", count(x), 1)
	ownput((*unsafe.Pointer)(unsafe.Pointer(&x.next)), nil)
	x.next = nil
	check("claim of the old value", count(y), 0)
	ownrelease(ptr(x))
	check("objects at the end", live()-base, 0)

	// nosplit callers.
	z := newnode()
	nosplitRelease(ptr(z))
	check("objects after a nosplit caller", live()-base, 0)
	nosplitAll(newnode(), newnode())
	check("objects after other nosplit calls", live()-base, 0)
}

// nosplitAll calls each function that must be possible in a nosplit function, with
// a frame of some size. It gives up the claims on n and m. The linker checks that
// there is enough stack.
//
//go:nosplit
//go:noinline
func nosplitAll(n, m *node) {
	var frame [8]node
	ownretain(ptr(n))
	ownput((*unsafe.Pointer)(unsafe.Pointer(&m.next)), ptr(n))
	m.next = n
	frame[1].next = m
	typ := typeOf([8]node{})
	ownclaimframe(typ, unsafe.Pointer(&frame))
	ownstore((*unsafe.Pointer)(unsafe.Pointer(&m.next)), nil)
	m.next = nil
	ownmove(typ, unsafe.Pointer(&frame), nil)
	frame = [8]node{}
	owndropframe(typ, unsafe.Pointer(&frame))
	ownclear(typ, unsafe.Pointer(&frame), unsafe.Sizeof(frame))
	slot := ptr(m)
	ownrelease(ownloadptr(&slot))
	ownrelease(ptr(n))
	ownrelease(ptr(m))
}

//go:nosplit
//go:noinline
func nosplitRelease(p unsafe.Pointer) { ownrelease(p) }

type mixed struct {
	a int
	p *node
	b [2]int
	q *node
}

// shapes checks that the slots of objects of all sizes are found.
func shapes() {
	base := live()
	for _, n := range []int{1, 2, 3, 7, 8, 9, 15, 16, 17, 31, 32, 33, 63, 64, 65, 100, 1000, 4096, 5000, 100000} {
		s := make([]*node, n)
		for i := range s {
			give(&s[i], newnode())
		}
		check("slice", live()-base, n+1)
		ownrelease(unsafe.Pointer(&s[n/2]))
		check("slice after the drop", live()-base, 0)

		m := make([]mixed, n)
		for i := range m {
			m[i].a, m[i].b = -1, [2]int{-1, -1}
			give(&m[i].p, newnode())
			give(&m[i].q, newnode())
		}
		ownrelease(unsafe.Pointer(&m[n-1]))
		check("structs after the drop", live()-base, 0)

		b := make([]uintptr, n)
		x := newnode()
		for i := range b {
			b[i] = uintptr(ptr(x))
		}
		ownrelease(unsafe.Pointer(&b[0]))
		check("no pointers", count(x), 1)
		ownrelease(ptr(x))
	}
	check("objects", live()-base, 0)
}

// list checks that a long list is dropped without recursion.
func list() {
	const n = 1000000
	base := live()
	var head *node
	for range n {
		x := newnode()
		if head != nil {
			give(&x.next, head)
		}
		head = x
	}
	check("list", live()-base, n)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	nosplitRelease(ptr(head))
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	check("list after the drop", live()-base, 0)
	if after.StackInuse > before.StackInuse {
		fail("stacks have grown", int(after.StackInuse), int(before.StackInuse))
	}
	println("dropped", n, "objects at", int(elapsed)/n, "ns each")
	if elapsed > 5*time.Second {
		fail("slow drop in ms", int(elapsed.Milliseconds()), 5000)
	}
}

// goroutines checks that counts are right if many goroutines change them.
func goroutines() {
	base := live()
	const procs, rounds = 8, 200000
	shared := newnode()
	give(&shared.next, newnode())
	var done atomic.Int32
	for range procs {
		ownretain(ptr(shared))
		go func() {
			for range rounds {
				ownretain(ptr(shared))
				ownrelease(ptr(shared))
			}
			ownrelease(ptr(shared))
			done.Add(1)
		}()
	}
	for done.Load() != procs {
		time.Sleep(time.Millisecond)
	}
	check("shared object", count(shared), 1)
	ownrelease(ptr(shared))
	if n := live() - base; n > 3*procs {
		fail("objects", n, 3*procs) // closures and what the runtime has for goroutines
	}
}

func channels() {
	base := live()

	// Elements that remain in the buffer.
	c := make(chan *node, 4)
	x := newnode()
	c <- x
	c <- x
	check("in the buffer", count(x), 3)
	y := <-c
	check("received", count(x), 3)
	ownrelease(ptr(y))
	check("released", count(x), 2)
	ownrelease(*(*unsafe.Pointer)(unsafe.Pointer(&c)))
	check("the channel is gone", count(x), 1)
	ownrelease(ptr(x))

	// From one goroutine to another, in both orders.
	c = make(chan *node)
	done := make(chan bool)
	go func() {
		for range 1000 {
			n := newnode()
			c <- n
			ownrelease(ptr(n))
		}
		close(c)
		done <- true
	}()
	for i := range 1000 {
		if i%3 == 0 {
			runtime.Gosched()
		}
		select {
		case n := <-c:
			if n == nil {
				fail("closed early", i, 1000)
			}
			ownrelease(ptr(n))
		}
	}
	if n, ok := <-c; n != nil || ok {
		fail("closed channel", 1, 0)
	}
	<-done
	if n := live() - base; n > 6 {
		fail("objects", n, 6)
	}
}

// atomics checks that a reader can use what it has loaded while others replace
// it. An object that is freed too early is clobbered or used again.
func atomics() {
	base := live()
	var slot unsafe.Pointer
	first := newnode()
	first.val = 7
	atomic.StorePointer(&slot, ptr(first))
	ownrelease(ptr(first))
	var stop atomic.Bool
	var done atomic.Int32
	const readers, writes = 3, 200000
	for range readers {
		go func() {
			for !stop.Load() {
				for range 100 {
					p := (*node)(ownloadptr(&slot))
					if p.val != 7 {
						fail("value of a freed object", p.val, 7)
					}
					ownrelease(ptr(p))
				}
				// This loop is nearly always in a nosplit function of the
				// runtime, where a signal does not preempt it.
				runtime.Gosched()
			}
			done.Add(1)
		}()
	}
	start, waiting := time.Now(), 0
	for i := range writes {
		if i%5000 == 0 {
			waiting = max(waiting, live()-base)
		}
		n := newnode()
		n.val = 7
		switch i % 3 {
		case 0:
			atomic.StorePointer(&slot, ptr(n))
		case 1:
			old := atomic.SwapPointer(&slot, ptr(n))
			if (*node)(old).val != 7 {
				fail("swapped", (*node)(old).val, 7)
			}
			ownrelease(old)
		case 2:
			old := ownloadptr(&slot)
			if atomic.CompareAndSwapPointer(&slot, nil, ptr(n)) {
				fail("compare and swap", 1, 0)
			}
			check("claims after a failure", count(n), 1)
			if !atomic.CompareAndSwapPointer(&slot, old, ptr(n)) {
				fail("compare and swap", 0, 1)
			}
			ownrelease(old)
		}
		ownrelease(ptr(n))
	}
	println("replaced", writes, "pointers in", time.Since(start).Milliseconds(), "ms with at most", waiting, "objects")
	if waiting > 50000 {
		fail("waiting objects", waiting, 50000)
	}
	stop.Store(true)
	for done.Load() != readers {
		time.Sleep(time.Millisecond)
	}
	atomic.StorePointer(&slot, nil)
	for i := 0; ; i++ {
		runtime.GC() // a trim, which ends all grace periods
		n := live() - base
		if n <= 20 {
			break
		}
		if i == 100 { // The runtime may have begun to free the rest itself.
			fail("objects", n, 20)
		}
		time.Sleep(time.Millisecond)
	}
}

func funcPtr(f func()) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&f)) }

//go:noinline
func deferred(f func()) { defer f() }

//go:noinline
func deferredLoop(f func()) {
	for range 3 {
		defer f()
	}
}

func calls() {
	ran := make(chan int, 10)
	x := newnode()
	f := func() { ran <- x.val }
	c := func() int { return ownclaimcount(funcPtr(f)) }
	check("closure", c(), 1)
	deferred(f)
	deferredLoop(f)
	check("closure after defers", c(), 1)
	check("defers have run", len(ran), 4)
	go f()
	for len(ran) != 5 {
		time.Sleep(time.Millisecond)
	}
	for i := 0; c() != 1; i++ {
		if i == 1000 {
			fail("closure after a goroutine", c(), 1)
		}
		time.Sleep(time.Millisecond)
	}

	// The value of a panic. The panic gets the claim of its caller.
	v := newnode()
	func() {
		defer func() {
			r := recover()
			check("recovered", count(v), 3)
			ownrelease(ptr(r.(*node)))
		}()
		ownretain(ptr(v))
		panic(v)
	}()
	check("after the panic", count(v), 1)

	// A panic that replaces another one.
	w := newnode()
	func() {
		defer func() {
			ownrelease(ptr(recover().(*node)))
		}()
		defer func() {
			ownretain(ptr(w))
			panic(w)
		}()
		ownretain(ptr(v))
		panic(v)
	}()
	check("first of two panics", count(v), 1)
	check("second of two panics", count(w), 1)

	// Goexit ends a panic.
	done := make(chan bool)
	go func() {
		defer close(done)
		defer runtime.Goexit()
		ownretain(ptr(v))
		panic(v)
	}()
	<-done
	for i := 0; count(v) != 1; i++ {
		if i == 1000 {
			fail("after Goexit", count(v), 1)
		}
		time.Sleep(time.Millisecond)
	}
}

func finalizers() {
	ran := make(chan int, 10)
	x := newnode()
	x.val = 5
	inner := newnode()
	set(&x.next, inner)
	runtime.SetFinalizer(x, func(n *node) { ran <- n.val })
	ownrelease(ptr(x))
	check("the finalizer has the object", <-ran, 5)
	for i := 0; count(inner) != 1; i++ {
		if i == 1000 {
			fail("object after its finalizer", count(inner), 1)
		}
		time.Sleep(time.Millisecond)
	}

	y := newnode()
	runtime.AddCleanup(y, func(n int) { ran <- n }, 6)
	ownrelease(ptr(y))
	check("cleanup", <-ran, 6)
	z := newnode()
	c := runtime.AddCleanup(z, func(n int) { ran <- n }, 7)
	c.Stop()
	ownrelease(ptr(z))
	time.Sleep(10 * time.Millisecond)
	check("stopped cleanup", len(ran), 0)
}

// keepers checks parts of the runtime that keep an object for the program.
func keepers() {
	base := live()

	var p runtime.Pinner
	x := newnode()
	for range 20 { // more than fit in the pinner itself
		n := newnode()
		p.Pin(n)
		ownrelease(ptr(n))
	}
	p.Pin(x)
	check("pinned", count(x), 2)
	p.Unpin()
	check("unpinned", count(x), 1)
	if n := live() - base; n > 3 { // x, and the pinner with its array
		fail("objects after Unpin", n, 3)
	}
	ownrelease(ptr(x))

	pcs := make([]uintptr, 32)
	pcs = pcs[:runtime.Callers(0, pcs)]
	frames := runtime.CallersFrames(pcs)
	check("program counters", ownclaimcount(unsafe.Pointer(&pcs[0])), 2)
	ownrelease(unsafe.Pointer(&pcs[0]))
	found := false
	for {
		frame, more := frames.Next()
		found = found || frame.Function == "main.keepers"
		if !more {
			break
		}
	}
	if !found {
		fail("frame of the caller", 0, 1)
	}
	base = live()
	ownrelease(unsafe.Pointer(frames))
	check("frames and program counters", live()-base, -2)

	// append copies the elements to a new array.
	s := make([]*node, 1)
	y := newnode()
	set(&s[0], y)
	old := &s[0]
	s = append(s, nil)
	check("in both arrays", count(y), 3)
	ownrelease(unsafe.Pointer(old))
	check("in the new array", count(y), 2)
	ownrelease(unsafe.Pointer(&s[0]))
	check("without arrays", count(y), 1)

	// A finalizer that stores its argument somewhere.
	ran := make(chan bool)
	runtime.SetFinalizer(y, func(n *node) {
		set(&global, n)
		ran <- true
	})
	ownrelease(ptr(y))
	<-ran
	for i := 0; count(global) != 1; i++ {
		if i == 1000 {
			fail("object kept by its finalizer", count(global), 1)
		}
		time.Sleep(time.Millisecond)
	}
	base = live()
	set(&global, nil)
	check("the finalizer does not run again", live()-base, -1)
}

// preempt checks that others can run while a goroutine drops a long list.
func preempt() {
	runtime.GOMAXPROCS(1)
	const n = 1000000
	var head *node
	for range n {
		x := newnode()
		if head != nil {
			give(&x.next, head)
		}
		head = x
	}
	var stop atomic.Bool
	turns := 0
	done := make(chan bool)
	go func() {
		for !stop.Load() {
			turns++
			runtime.Gosched()
		}
		done <- true
	}()
	runtime.Gosched()
	before := turns
	ownrelease(ptr(head))
	during := turns - before
	stop.Store(true)
	<-done
	println("others had", during, "turns")
	if during == 0 {
		fail("turns of another goroutine", 0, 1)
	}
}

func timers() {
	// AfterFunc: the timer keeps the function until it is idle.
	ran := make(chan int, 10)
	f := func() { ran <- 1 }
	t := time.AfterFunc(time.Millisecond, f)
	check("argument of a timer", ownclaimcount(funcPtr(f)), 2)
	ownrelease(unsafe.Pointer(t))
	check("the timer has fired", <-ran, 1)
	for i := 0; ownclaimcount(funcPtr(f)) != 1; i++ {
		if i == 1000 {
			fail("argument after the timer", ownclaimcount(funcPtr(f)), 1)
		}
		time.Sleep(time.Millisecond)
	}

	// NewTimer: package time does not count, so the claim of make in NewTimer is
	// the one of the field C.
	base := live()
	for range 100 {
		t := time.NewTimer(time.Hour)
		c := *(*unsafe.Pointer)(unsafe.Pointer(&t.C))
		check("channel of a timer", ownclaimcount(c), 2)
		ownretain(c)
		ownrelease(unsafe.Pointer(t))
		check("channel after its timer", ownclaimcount(c), 1)
		ownrelease(c)
	}
	check("timers", live()-base, 0)
}

func invalid() {
	a, b := newnode(), newnode()
	var keep [100]*node // so that the span stays
	for i := range keep {
		keep[i] = newnode()
	}
	switch os.Args[2] {
	case "Release":
		ownrelease(ptr(a))
		ownrelease(ptr(a))
	case "ReleaseLast":
		ownretain(ptr(a))
		ownrelease(ptr(a))
		ownrelease(ptr(a))
		ownrelease(unsafe.Pointer(&a.val))
	case "Retain":
		ownrelease(ptr(a))
		ownretain(ptr(a))
	case "Store":
		ownrelease(ptr(a))
		set(&b.next, a)
	case "Slot":
		b.next = a // without a claim
		ownrelease(ptr(a))
		ownrelease(ptr(b))
	case "Large":
		s := make([]*node, 10000)
		ownrelease(unsafe.Pointer(&s[0]))
		ownrelease(unsafe.Pointer(&s[0]))
	case "Pinned":
		var p runtime.Pinner
		p.Pin(a)
		ownrelease(ptr(a))
		ownrelease(ptr(a))
	}
	runtime.KeepAlive(keep)
	println("not detected")
}

// costs prints the time that operations take. It checks nothing.
func costs() {
	const n = 10000000
	a, b := newnode(), newnode()
	measure := func(name string, f func()) {
		start := time.Now()
		f()
		println(name, int(time.Since(start))*10/n, "tenths of a ns")
	}
	measure("retain and release", func() {
		for range n {
			ownretain(ptr(a))
			ownrelease(ptr(a))
		}
	})
	measure("store of another object", func() {
		for i := range n {
			if i%2 == 0 {
				set(&a.next, b)
			} else {
				set(&a.next, nil)
			}
		}
	})
	measure("new and release", func() {
		for range n {
			ownrelease(ptr(newnode()))
		}
	})
	slot := ptr(a)
	measure("ownloadptr and release", func() {
		for range n {
			ownrelease(ownloadptr(&slot))
		}
	})
}
