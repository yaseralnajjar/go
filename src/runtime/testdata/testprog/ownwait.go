// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unix && goownership.nogc && goownership.heap

package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

func init() {
	register("OwnHeapChannels", OwnHeapChannels)
	register("OwnHeapTimers", OwnHeapTimers)
	register("OwnHeapWaiting", OwnHeapWaiting)
	register("OwnHeapPinned", OwnHeapPinned)
}

//go:linkname ownwaiting runtime.ownwaiting
func ownwaiting() (objects, bytes int64)

// ownReleaseChan releases c.
func ownReleaseChan[C any](c C) { ownrelease(*(*unsafe.Pointer)(unsafe.Pointer(&c))) }

// ownReleaseTimer releases t and its channel, in either order.
func ownReleaseTimer(t *time.Timer, first bool) {
	c := t.C
	if first {
		ownReleaseChan(c)
	}
	ownrelease(unsafe.Pointer(t))
	if !first {
		ownReleaseChan(c)
	}
}

// ownReuse allocates objects with the size of a channel and a timer, so that
// memory that was released too early is soon in use, and finds out whether
// anything else writes to them.
type ownReuse struct {
	used [32][]byte
	next int
}

// A runtime.mutex that consists of these bytes seems to have a waiter, so an M
// that wants to wake it crashes.
const ownPattern = 0x44

// newOwnReuse returns an ownReuse that has all its objects. So their number does
// not depend on how often it runs.
func newOwnReuse() *ownReuse {
	u := new(ownReuse)
	for u.next < len(u.used) {
		u.run()
	}
	return u
}

func (u *ownReuse) run() {
	for range 8 {
		p := &u.used[u.next%len(u.used)]
		size := 128 + u.next%2*16 // the channel of a timer has 136 bytes
		u.next++
		// Allocate first, or the new object is always the old one.
		b := unsafe.Slice(ownNewBytes(size), size)
		for i := range b {
			b[i] = ownPattern
		}
		for _, x := range *p {
			if x != ownPattern {
				ownFail("an object has changed: %x", *p)
			}
		}
		ownrelease(unsafe.Pointer(unsafe.SliceData(*p)))
		*p = b
	}
}

// An ownPair is a goroutine that uses channels and timers together with a peer,
// and releases them as soon as both are done with them. For some of them it has
// more than one peer.
type ownPair struct {
	r     *rand.Rand
	reuse *ownReuse
	tasks chan ownTask // for a peer
	ack   chan bool    // from a peer
	call  func()       // sends to ack

	runs chan int // numbers of rounds
	done chan bool
}

// An ownTask is something that the peer does.
type ownTask struct {
	do   ownOp
	c, d chan int8
	t    <-chan time.Time
	n    int  // for ownSend and ownRecv: how many times more
	deep bool // use much stack before
	ack  bool // send to ownPair.ack at the end
}

type ownOp int

const (
	ownSend ownOp = iota
	ownRecv
	ownRecvRelease
	ownSelectSend
	ownSelectRecv
	ownSelectTwice
	ownSelectTimer
)

// ownPeers is the number of peers of an ownPair.
const ownPeers = 3

func newOwnPair(seed uint64) *ownPair {
	w := &ownPair{
		r:     rand.New(rand.NewPCG(seed, 0)),
		reuse: newOwnReuse(),
		tasks: make(chan ownTask),
		ack:   make(chan bool, 1),
		runs:  make(chan int),
		done:  make(chan bool),
	}
	w.call = func() { w.ack <- true }
	return w
}

func (w *ownPair) peer(reuse *ownReuse) {
	for t := range w.tasks {
		if t.deep {
			useStack(8 << 10)
		}
		switch t.do {
		case ownSend:
			for range 1 + t.n {
				t.c <- 1
			}
		case ownRecv:
			for range 1 + t.n {
				<-t.c
			}
		case ownRecvRelease:
			<-t.c
			ownReleaseChan(t.c)
			reuse.run()
		case ownSelectSend:
			select {
			case t.c <- 1:
			case <-t.d:
			}
		case ownSelectRecv:
			select {
			case <-t.c:
			case <-t.d:
			}
		case ownSelectTwice:
			select {
			case <-t.c:
			case t.d <- 1:
			case <-t.c:
			}
		case ownSelectTimer:
			select {
			case <-t.c:
			case <-t.t:
			}
		}
		if t.ack {
			w.ack <- true
		}
	}
}

// start has the peer do something, and usually waits until it is blocked.
func (w *ownPair) start(t ownTask) {
	t.deep = w.r.IntN(4) == 0
	w.tasks <- t
	for range w.r.IntN(2000) {
		ownSpin.Load()
	}
}

var ownSpin atomic.Int32

// wait waits until all peers are done with their tasks.
func (w *ownPair) wait() {
	c := make(chan int8)
	for range ownPeers { // a peer that has received one waits for the others
		w.tasks <- ownTask{do: ownRecv, c: c, ack: true}
	}
	close(c)
	for range ownPeers {
		<-w.ack
	}
	ownReleaseChan(c)
}

// ownChanForms are ways to use channels that end with their release.
var ownChanForms = []func(w *ownPair){
	func(w *ownPair) { // the receiver releases it
		c := make(chan int8)
		w.start(ownTask{do: ownSend, c: c})
		<-c
		ownReleaseChan(c)
	},
	func(w *ownPair) { // the sender releases it
		c := make(chan int8)
		w.start(ownTask{do: ownRecv, c: c})
		c <- 1
		ownReleaseChan(c)
	},
	func(w *ownPair) { // with a buffer
		c := make(chan int8, 1)
		w.start(ownTask{do: ownSend, c: c})
		<-c
		ownReleaseChan(c)
	},
	func(w *ownPair) { // several senders, who compete for its lock
		const n = 5
		c := make(chan int8, ownPeers*n) // the object has less than 128 bytes
		for range ownPeers {
			w.tasks <- ownTask{do: ownSend, c: c, n: n - 1}
		}
		// Do not block, since a sender that wakes this goroutine does so after
		// unlocking c.
		for len(c) < cap(c) {
			runtime.Gosched()
		}
		for range cap(c) {
			<-c
		}
		ownReleaseChan(c)
	},
	func(w *ownPair) { // several receivers
		c := make(chan int8, 1)
		for range ownPeers {
			w.start(ownTask{do: ownRecv, c: c, n: 1, ack: true})
		}
		for range ownPeers * 2 {
			c <- 1
		}
		for range ownPeers {
			<-w.ack
		}
		ownReleaseChan(c)
	},
	func(w *ownPair) { // the peer releases it
		c := make(chan int8, w.r.IntN(2))
		w.start(ownTask{do: ownRecvRelease, c: c})
		c <- 1
	},
	func(w *ownPair) { // a select sends to it
		c, d := make(chan int8), make(chan int8)
		w.start(ownTask{do: ownSelectSend, c: c, d: d})
		<-c
		ownReleaseChan(c)
		ownReleaseChan(d)
	},
	func(w *ownPair) { // a select receives from it
		c, d := make(chan int8), make(chan int8)
		w.start(ownTask{do: ownSelectRecv, c: c, d: d})
		d <- 1
		ownReleaseChan(c)
		ownReleaseChan(d)
	},
	func(w *ownPair) { // a select has it twice
		c, d := make(chan int8), make(chan int8)
		w.start(ownTask{do: ownSelectTwice, c: c, d: d})
		c <- 1
		ownReleaseChan(d)
		ownReleaseChan(c)
	},
	func(w *ownPair) { // a select that is done is still in its queue
		c, d := make(chan int8), make(chan int8)
		w.start(ownTask{do: ownSelectRecv, c: c, d: d})
		c <- 1
		select {
		case d <- 1:
			ownFail("a select has received twice")
		default:
		}
		ownReleaseChan(d)
		ownReleaseChan(c)
	},
	func(w *ownPair) { // closed
		c, d := make(chan int8), make(chan int8)
		w.start(ownTask{do: ownSelectRecv, c: c, d: d, ack: true})
		close(d)
		<-w.ack
		ownReleaseChan(c)
		ownReleaseChan(d)
	},
	func(w *ownPair) { // its elements have pointers
		c := make(chan *int, 3)
		c <- &ownN
		if <-c != &ownN {
			ownFail("wrong element")
		}
		ownReleaseChan(c)
	},
}

// ownTimerForms are ways to use timers that end with their release.
var ownTimerForms = []func(w *ownPair){
	func(w *ownPair) { // stopped
		t := time.NewTimer(time.Hour)
		if !t.Stop() {
			ownFail("the timer is not active")
		}
		ownReleaseTimer(t, w.r.IntN(2) == 0)
	},
	func(w *ownPair) { // has sent the time
		t := time.NewTimer(time.Microsecond)
		<-t.C
		ownReleaseTimer(t, w.r.IntN(2) == 0)
	},
	func(w *ownPair) { // still active
		ownReleaseTimer(time.NewTimer(w.micros()), w.r.IntN(2) == 0)
	},
	func(w *ownPair) { // reset
		t := time.NewTimer(time.Hour)
		t.Reset(time.Microsecond)
		<-t.C
		t.Reset(w.micros())
		ownReleaseTimer(t, w.r.IntN(2) == 0)
	},
	func(w *ownPair) { // released before its channel, as by After
		t := time.NewTimer(time.Microsecond)
		c := t.C
		ownrelease(unsafe.Pointer(t))
		select {
		case <-c:
		case <-w.ack:
		}
		ownReleaseChan(c)
	},
	func(w *ownPair) { // released after its channel
		t := time.NewTimer(time.Microsecond)
		<-t.C
		ownReleaseChan(t.C)
		t.Reset(time.Hour)
		t.Stop()
		ownrelease(unsafe.Pointer(t))
	},
	func(w *ownPair) { // not chosen by a select
		t := time.NewTimer(time.Duration(w.r.IntN(2))*time.Hour + w.micros())
		c := make(chan int8)
		w.start(ownTask{do: ownSelectTimer, c: c, t: t.C, ack: true})
		select {
		case c <- 1: // the peer may still have to leave the queue of t.C
			t.Stop()
			ownReleaseTimer(t, w.r.IntN(2) == 0)
			ownReleaseChan(c)
			w.reuse.run()
			<-w.ack
		case <-w.ack:
			ownReleaseTimer(t, w.r.IntN(2) == 0)
			ownReleaseChan(c)
		}
	},
	func(w *ownPair) { // periodic
		t := time.NewTicker(time.Microsecond)
		<-t.C
		if w.r.IntN(2) == 0 {
			t.Stop()
		}
		ownReleaseTimer((*time.Timer)(unsafe.Pointer(t)), w.r.IntN(2) == 0)
	},
	func(w *ownPair) { // a function that is not called
		t := time.AfterFunc(time.Hour, w.call)
		if !t.Stop() {
			ownFail("the timer is not active")
		}
		ownrelease(unsafe.Pointer(t))
	},
	func(w *ownPair) { // a function that was called
		t := time.AfterFunc(time.Microsecond, w.call)
		<-w.ack
		ownrelease(unsafe.Pointer(t))
	},
	func(w *ownPair) { // a function that is called after the release
		ownrelease(unsafe.Pointer(time.AfterFunc(w.micros(), w.call)))
		<-w.ack
	},
}

func (w *ownPair) micros() time.Duration { return time.Duration(w.r.IntN(20)) * time.Microsecond }

// OwnHeapChannels releases channels, and OwnHeapTimers timers, as soon as the
// program is done with them, while the runtime may not be. They check that the
// runtime does not touch them when their memory is in use again, and that
// neither objects nor memory remain after many rounds.
func OwnHeapChannels() { ownPairs(ownChanForms) }
func OwnHeapTimers() {
	ownBlocked()
	ownPairs(ownTimerForms)
}

// ownBlocked releases a timer while a goroutine that was blocked on its channel
// has been woken by another channel, but cannot run yet.
func ownBlocked() {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	reuse := newOwnReuse()
	done := make(chan bool)
	for range 100 {
		t := time.NewTimer(time.Hour)
		c := make(chan int8)
		go func() {
			select {
			case <-c:
			case <-t.C:
			}
			done <- true
		}()
		time.Sleep(10 * time.Microsecond)
		c <- 1
		t.Stop()
		ownReleaseTimer(t, false)
		ownReleaseChan(c)
		runtime.GC() // drops the timer from the heap
		reuse.run()
		<-done
	}
}

func ownPairs(forms []func(w *ownPair)) {
	ownLimitTime()
	n := 2000
	if os.Getenv("RUNTIME_TEST_SHORT") != "" {
		n = 200
	}
	// There are more goroutines than Ps, so one that was woken has to wait. There
	// are enough Ps for some to be late.
	runtime.GOMAXPROCS(max(4, runtime.GOMAXPROCS(0)))
	var pairs []*ownPair
	for i := range 3 * runtime.GOMAXPROCS(0) {
		w := newOwnPair(uint64(i))
		pairs = append(pairs, w)
		for range ownPeers {
			go w.peer(newOwnReuse())
		}
		go func() {
			for n := range w.runs {
				for i := range n * len(forms) {
					forms[i%len(forms)](w)
					w.reuse.run()
				}
				w.wait()
				w.done <- true
			}
		}()
	}
	var trims atomic.Int64
	go func() { // for the stacks of goroutines that were woken
		for {
			runtime.GC()
			trims.Add(1)
			time.Sleep(100 * time.Microsecond)
		}
	}()
	run := func(n int) (objects, bytes int64, inuse uint64) {
		for _, w := range pairs {
			w.runs <- n
		}
		for _, w := range pairs {
			<-w.done
		}
		// Timers that are still in a heap and goroutines that are still in a
		// select can delay this.
		var waiting int64
		for range 1000 {
			runtime.GC()
			if waiting, _ = ownwaiting(); waiting == 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if waiting != 0 {
			ownFail("%d objects were released and do not become free", waiting)
		}
		runtime.ReadMemStats(&ownMemStats)
		objects, bytes = ownlive()
		return objects, bytes, ownMemStats.HeapInuse
	}
	run(n / 10)
	objects0, bytes0, inuse0 := run(n / 10)
	objects1, bytes1, inuse1 := run(n)
	fmt.Printf("%d rounds, %d trims: from %d objects with %d bytes to %d with %d, heap from %d to %d bytes\n",
		n*len(pairs), trims.Load(), objects0, bytes0, objects1, bytes1, inuse0, inuse1)
	if objects1 != objects0 || bytes1 != bytes0 {
		ownFail("some objects were not released")
	}
	if inuse1 > inuse0+1<<20 {
		ownFail("the heap grows")
	}
	fmt.Println("OK")
}

// OwnHeapWaiting releases channels and timers as fast as it can, and checks how
// much memory waits until the runtime is done with it.
func OwnHeapWaiting() {
	ownLimitTime()
	n := 1000000
	if os.Getenv("RUNTIME_TEST_SHORT") != "" {
		n = 50000
	}
	procs := max(4, runtime.GOMAXPROCS(0))
	runtime.GOMAXPROCS(procs)
	for _, tt := range []struct {
		name string
		size int // of what is released at a time
		run  func(i int)
	}{
		{"object of 128 bytes", 0, func(int) { ownrelease(unsafe.Pointer(ownNewBytes(128))) }},
		{"channel", 128, func(int) { ownReleaseChan(make(chan int)) }},
		{"channel of 8 KiB", 8 << 10, func(int) { ownReleaseChan(make(chan int, 1000)) }},
		{"timer", 256, func(int) {
			t := time.NewTimer(time.Hour)
			t.Stop()
			ownReleaseTimer(t, false)
		}},
		{"function", 128, func(i int) {
			t := time.AfterFunc(time.Hour+time.Duration(i*7919%1000)*time.Second, ownNop)
			t.Stop()
			ownrelease(unsafe.Pointer(t))
		}},
	} {
		// See ownWaiting in package runtime. A heap may have 64 stopped timers,
		// and some more before the goroutine that stopped them releases them.
		limit := int64(2<<20 + procs*(8<<10+tt.size+256*128))

		// This does not include the time for taking samples.
		const burst = 10000
		most, elapsed := int64(0), time.Duration(0)
		for range n / burst {
			start := time.Now()
			for i := range burst {
				tt.run(i)
			}
			elapsed += time.Since(start)
			_, bytes := ownwaiting()
			most = max(most, bytes)
		}
		fmt.Printf("%s: %d ns for each, at most %d bytes waiting after %d of them\n",
			tt.name, elapsed.Nanoseconds()/int64(n), most, burst)
		if most > limit {
			ownFail("more than %d bytes", limit)
		}

		for _, threads := range []int{1, procs} {
			var wg sync.WaitGroup
			var stop atomic.Bool
			start := time.Now()
			for range threads {
				wg.Go(func() {
					for i := range n {
						tt.run(i)
					}
				})
			}
			most := int64(0)
			sampled := make(chan int)
			go func() {
				samples := 0
				for ; !stop.Load(); samples++ {
					_, bytes := ownwaiting()
					most = max(most, bytes)
					time.Sleep(200 * time.Microsecond)
				}
				sampled <- samples
			}()
			wg.Wait()
			elapsed := time.Since(start)
			stop.Store(true)
			samples := <-sampled
			fmt.Printf("%s, %d threads: %d ns for each, at most %d bytes waiting in %d samples\n",
				tt.name, threads, elapsed.Nanoseconds()/int64(n), most, samples)
			if most > limit {
				ownFail("more than %d bytes", limit)
			}
		}
	}

	// Many timers that are in a heap at the same time. Since nothing is added to
	// the heap while they are stopped, only the releases take them out.
	timers := make([]*time.Timer, 30000)
	most := int64(0)
	for range 10 {
		for i := range timers {
			timers[i] = time.AfterFunc(time.Hour+time.Duration(i)*time.Second, ownNop)
		}
		for _, t := range timers {
			t.Stop()
			ownrelease(unsafe.Pointer(t))
		}
		_, bytes := ownwaiting()
		most = max(most, bytes)
	}
	fmt.Printf("%d functions at a time: at most %d bytes waiting\n", len(timers), most)
	if limit := int64(2<<20 + procs*(8<<10+128+256*128)); most > limit {
		ownFail("more than %d bytes", limit)
	}
	fmt.Println("OK")
}

// OwnHeapPinned releases channels where a goroutine must not block.
func OwnHeapPinned() {
	ownLimitTime()
	runtime.GOMAXPROCS(max(4, runtime.GOMAXPROCS(0)))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100000 {
				c := make(chan int)
				procPin()
				ownReleaseChan(c)
				procUnpin()
			}
		})
	}
	wg.Wait()
	runtime.GC()
	if objects, _ := ownwaiting(); objects != 0 {
		ownFail("%d objects do not become free", objects)
	}
	fmt.Println("OK")
}

//go:linkname procPin runtime.procPin
func procPin() int

//go:linkname procUnpin runtime.procUnpin
func procUnpin()

func ownNop() {}
