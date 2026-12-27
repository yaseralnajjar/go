// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unix && goownership.nogc && goownership.heap

package main

import (
	"fmt"
	"internal/race"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
)

func init() {
	register("OwnHeapSync", OwnHeapSync)
}

// An ownShared is an object that some workers use together. The one who finds
// out that all others are done releases it. The others may not have returned
// from their last operation then.
type ownShared struct {
	mu    sync.Mutex
	rw    sync.RWMutex
	cond  sync.Cond
	wg    sync.WaitGroup
	left  atomic.Int32
	n     int
	stage int
}

const ownSyncWorkers = 4

// ownCondMu is the lock for all conditions. It is not part of the objects, so
// that only the condition itself is tested.
var ownCondMu sync.Mutex

// ownSyncForms are ways to find out that all others are done.
var ownSyncForms = []struct {
	name string
	init func(o *ownShared)
	use  func(o *ownShared, worker int, r *rand.Rand) (last bool)
}{
	{"Mutex", // a count that is protected by the lock
		func(o *ownShared) { o.n = ownSyncWorkers },
		func(o *ownShared, worker int, r *rand.Rand) bool {
			ownDelay(r, 20000)
			o.mu.Lock()
			ownDelay(r, 10000)
			o.n--
			last := o.n == 0
			o.mu.Unlock()
			return last
		}},
	{"RWMutex", // the same, and the last one only reads it
		func(o *ownShared) { o.n = ownSyncWorkers },
		func(o *ownShared, worker int, r *rand.Rand) bool {
			if worker == 0 {
				for {
					o.rw.RLock()
					last := o.n == 1
					o.rw.RUnlock()
					if last {
						return true
					}
					if r.IntN(4) == 0 {
						runtime.Gosched()
					}
				}
			}
			for range r.IntN(3) {
				o.rw.RLock()
				ownDelay(r, 200)
				o.rw.RUnlock()
			}
			o.rw.Lock()
			ownDelay(r, 1000)
			o.n--
			o.rw.Unlock()
			return false
		}},
	{"RWMutexWriters",
		func(o *ownShared) { o.n = ownSyncWorkers },
		func(o *ownShared, worker int, r *rand.Rand) bool {
			if r.IntN(2) == 0 {
				o.rw.RLock()
				ownDelay(r, 200)
				o.rw.RUnlock()
			}
			ownDelay(r, 20000)
			o.rw.Lock()
			ownDelay(r, 10000)
			o.n--
			last := o.n == 0
			o.rw.Unlock()
			return last
		}},
	{"Cond",
		func(o *ownShared) {
			o.cond.L = &ownCondMu
			o.left.Store(ownSyncWorkers)
		},
		func(o *ownShared, worker int, r *rand.Rand) bool {
			const stages = 4
			if worker == 0 {
				for range stages {
					ownDelay(r, 1000)
					ownCondMu.Lock()
					o.stage++
					o.cond.Broadcast()
					ownCondMu.Unlock()
				}
			} else {
				ownCondMu.Lock()
				for o.stage < stages {
					o.cond.Wait()
				}
				ownCondMu.Unlock()
				o.cond.Signal()
			}
			return o.left.Add(-1) == 0
		}},
	{"WaitGroup",
		func(o *ownShared) {
			o.wg.Add(ownSyncWorkers - 2)
			o.left.Store(2)
		},
		func(o *ownShared, worker int, r *rand.Rand) bool {
			if worker < 2 {
				o.wg.Wait()
				return o.left.Add(-1) == 0
			}
			ownDelay(r, 2000)
			o.wg.Done()
			return false
		}},
}

// ownDelay takes a random time, up to about n times that of a load.
func ownDelay(r *rand.Rand, n int) {
	for range r.IntN(n) {
		ownSpin.Load()
	}
}

// OwnHeapSync releases objects as soon as one goroutine knows that all others
// are done with them, and checks that nobody writes to the memory after that.
func OwnHeapSync() {
	ownLimitTime()
	n := 50000
	if os.Getenv("RUNTIME_TEST_SHORT") != "" {
		n = 5000
	}
	runtime.GOMAXPROCS(max(4, runtime.GOMAXPROCS(0)))
	for _, form := range ownSyncForms {
		if only := os.Getenv("OWNSYNC_FORM"); only != "" && only != form.name {
			continue
		}
		var wg sync.WaitGroup
		for group := range 2 { // so that goroutines also wait for a P
			var (
				round atomic.Int64
				next  atomic.Pointer[ownShared]
			)
			start := func() {
				o := new(ownShared)
				form.init(o)
				next.Store(o)
				round.Add(1)
			}
			start()
			for worker := range ownSyncWorkers {
				wg.Go(func() {
					r := rand.New(rand.NewPCG(uint64(group), uint64(worker)))
					var reuse ownSharedReuse
					for i := range int64(n) {
						for round.Load() == i {
							runtime.Gosched()
						}
						o := next.Load()
						if form.use(o, worker, r) {
							ownrelease(unsafe.Pointer(o))
							reuse.run(form.name)
							start()
						}
					}
				})
			}
		}
		wg.Wait()
		fmt.Printf("%s: %d objects\n", form.name, 2*n)
	}
	if !race.Enabled {
		// With the race detector, the scheduler often does not run the
		// goroutine first that was woken last.
		ownWriterTurn()
	}
	fmt.Println("OK")
}

// ownWriterTurn checks that readers that lock an RWMutex again and again do not
// delay a writer that waited for another one. Unlock must wake the writer last,
// so that it runs first and stops the readers. Otherwise, with a single P, the
// first reader goes on until it is preempted.
func ownWriterTurn() {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	const rounds, limit = 9, 10000
	late := 0
	for range rounds {
		var (
			rw    sync.RWMutex
			wg    sync.WaitGroup
			done  atomic.Bool
			reads atomic.Int64
		)
		rw.Lock()
		wg.Go(func() {
			rw.Lock()
			done.Store(true)
			rw.Unlock()
		})
		for range 4 {
			wg.Go(func() {
				for !done.Load() {
					rw.RLock()
					reads.Add(1)
					rw.RUnlock()
				}
			})
		}
		for range 10 {
			runtime.Gosched() // all others start to wait
		}
		rw.Unlock()
		wg.Wait()
		if reads.Load() > limit {
			late++
		}
	}
	if late > rounds/2 {
		ownFail("a writer that waited had to let readers in more than %d times, in %d of %d rounds", limit, late, rounds)
	}
}

// An ownSharedReuse has the memory of the objects that one worker has released
// last.
type ownSharedReuse struct {
	used [8]*[unsafe.Sizeof(ownShared{}) / 8]uint64
	next int
}

// To the operations of an unlocked mutex, of either kind, this seems to have
// goroutines or threads that wait.
const ownSharedPattern = 0x4444444044444440

// run uses the memory of the ownShared that was just released, and checks that
// nobody else has written to that of earlier ones.
func (u *ownSharedReuse) run(name string) {
	x := (*[len(u.used[0])]uint64)(unsafe.Pointer(ownNewBytes(int(unsafe.Sizeof(ownShared{})))))
	for i := range x {
		x[i] = ownSharedPattern
	}
	p := &u.used[u.next%len(u.used)]
	u.next++
	if *p != nil {
		for i := range *p {
			if v := atomic.LoadUint64(&(*p)[i]); v != ownSharedPattern {
				ownFail("%s: word %d of an object has changed to %#x", name, i, v)
			}
		}
		ownrelease(unsafe.Pointer(*p))
	}
	*p = x
}
