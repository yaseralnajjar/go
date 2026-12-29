// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Stale uses weak pointers and cleanups of dead objects while the runtime reuses its
// records of their spans. Value and Stop lock such a record.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// A block has a span of its own.
type block [5000]int

//go:noinline
func newBlock(a int) *block {
	b := new(block)
	b[0], b[len(b)-1] = a, ^a
	return b
}

//go:noinline
func (b *block) check(a int) {
	if b[0] != a || b[len(b)-1] != ^a {
		fail("block %d has %d and %d", a, b[0], b[len(b)-1])
	}
}

func fail(format string, args ...any) {
	fmt.Printf("stale: FAIL: "+format+"\n", args...)
	os.Exit(1)
}

const users = 3

// round is the number of the current block, or -1 at the end. In each round, ready and
// done count the goroutines that have begun and ended to use it.
var round, ready, done atomic.Int64

// watch ends the program if there is no progress. A lock that has been lost lets
// everything wait forever.
func watch() {
	for last := int64(0); ; {
		time.Sleep(10 * time.Second)
		n := round.Load()
		if n == last {
			fail("no progress in round %d", n)
		}
		last = n
	}
}

// drop makes block n, and gives it up when all others are busy with it.
//
//go:noinline
func drop(n int, prepare func(*block)) {
	b := newBlock(n)
	prepare(b)
	ready.Store(0)
	done.Store(0)
	round.Store(int64(n))
	for ready.Load() < users {
		runtime.Gosched()
	}
	b.check(n)
}

// race calls use(n) in several goroutines while block n dies and others follow it.
func race(d time.Duration, prepare func(*block), use func(n int)) (rounds int) {
	round.Store(0)
	var wg sync.WaitGroup
	for range users {
		wg.Go(func() {
			for n := 1; ; n++ {
				for round.Load() != int64(n) {
					if round.Load() < 0 {
						return
					}
					runtime.Gosched()
				}
				ready.Add(1)
				use(n)
				done.Add(1)
			}
		})
	}
	n := 0
	for start := time.Now(); time.Since(start) < d; {
		n++
		drop(n, prepare)
		for i := range 20 {
			newBlock(i).check(i)
		}
		for done.Load() < users {
			runtime.Gosched()
		}
	}
	round.Store(-1)
	wg.Wait()
	return n
}

func main() {
	runtime.GOMAXPROCS(4)
	go watch()

	const d = 2 * time.Second
	var w weak.Pointer[block]
	values := race(d, func(b *block) { w = weak.Make(b) }, func(n int) {
		// Without claims, only a garbage collection would end this.
		for range 10000 {
			b := w.Value()
			if b == nil {
				break
			}
			b.check(n)
		}
	})
	var c runtime.Cleanup
	stops := race(d, func(b *block) { c = runtime.AddCleanup(b, func(int) {}, 0) }, func(int) {
		for range 100 {
			c.Stop()
		}
	})
	fmt.Printf("stale: %d rounds with Value, %d with Stop\n", values, stops)
}
