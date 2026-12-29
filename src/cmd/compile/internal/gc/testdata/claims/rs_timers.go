// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_timers stops, resets, drops and runs timers with functions from several goroutines at the
// same time, also in bubbles of package synctest, and with finalizers and weak pointers.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	_ "unsafe" // for linkname
	"weak"

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

var calls, stopped, finalized atomic.Int64

type thing struct {
	id    int
	timer *time.Timer
	peer  *thing
	data  []*int
	again atomic.Int32
	inv   int
}

func (x *thing) expire() {
	live.Check(x.inv == ^x.id && x.timer != nil && len(x.data) == 3, "thing")
	for _, p := range x.data {
		live.Check(*p == x.id, "data")
	}
	calls.Add(1)
	if x.again.Add(-1) >= 0 {
		x.timer.Reset(time.Duration(x.id%3) * time.Microsecond)
	}
}

func newThing(id int, d time.Duration, again int32) *thing {
	x := &thing{id: id, inv: ^id}
	for range 3 {
		n := id
		x.data = append(x.data, &n)
	}
	x.again.Store(again)
	x.timer = time.AfterFunc(time.Hour, x.expire)
	x.timer.Reset(d)
	return x
}

// storm lets others stop and reset the timer of a thing that everybody forgets then.
func storm(i int) {
	x := newThing(i, time.Duration(i%4)*5*time.Microsecond, int32(i%3))
	x.peer = newThing(i, time.Hour, 0)
	x.peer.peer = x
	x.peer.timer.Stop()
	var wg sync.WaitGroup
	for k := range 3 {
		t := x.timer
		wg.Go(func() {
			for j := range 6 {
				switch (i + j*k) % 5 {
				case 0, 1:
					if t.Stop() {
						stopped.Add(1)
					}
				case 2:
					t.Reset(time.Duration(j) * time.Microsecond)
				case 3:
					t.Reset(time.Hour)
				case 4:
					runtime.Gosched()
				}
			}
			if k == 0 {
				t.Reset(time.Microsecond) // and nobody waits for it
			}
		})
	}
	if i%2 == 0 {
		x = nil
	}
	wg.Wait()
	if x != nil {
		x.timer.Reset(time.Microsecond)
	}
}

// zombies stops many timers that stay in the heap, and starts some of them again.
func zombies(i int) {
	var all [40]*thing
	for k := range all {
		all[k] = newThing(k, time.Hour, 0)
	}
	for k, x := range all {
		x.timer.Stop()
		if k%3 == 0 {
			all[k] = nil
		}
	}
	for k, x := range all {
		if x != nil && k%2 == 0 {
			x.timer.Reset(time.Hour)
		}
	}
	for _, x := range all {
		if x != nil {
			x.timer.Stop()
		}
	}
}

// watched has a weak pointer to the timer and to the thing.
func watched(i int) {
	x := newThing(i, time.Hour, 0)
	w, v := weak.Make(x), weak.Make(x.timer)
	live.Check(w.Value() == x && v.Value() == x.timer, "Value")
	done := make(chan bool)
	go func() {
		for {
			t := v.Value()
			if t == nil {
				break
			}
			t.Reset(time.Hour)
			t.Stop()
			if y := w.Value(); y != nil {
				live.Check(y.inv == ^y.id && y.timer != nil, "thing from a weak pointer")
			}
		}
		live.Check(v.Value() == nil, "Value after nil")
		done <- true
	}()
	x.timer.Stop()
	x = nil
	runtime.Gosched()
	<-done
}

func finalizer(i int) {
	x := newThing(i, time.Hour, 0)
	t := x.timer
	x.timer = nil
	runtime.SetFinalizer(t, func(t *time.Timer) { finalized.Add(1); t.Stop() })
	if i%2 == 0 {
		t.Stop()
		t.Reset(time.Hour)
	}
	t.Stop()
}

func bubble(t *testing.T, i int) {
	synctest.Test(t, func(t *testing.T) {
		x := newThing(i, 0, 2)
		y := newThing(i, time.Second, 1)
		y.peer, x.peer = x, y
		z := newThing(i, time.Hour, 0)
		z.timer.Stop()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		live.Check(x.again.Load() < 0 && y.again.Load() < 0, "calls in the bubble")
		x.timer.Reset(0)
		x.again.Store(0)
		var wg sync.WaitGroup
		for k := range 3 {
			wg.Go(func() {
				for j := range 4 {
					y.timer.Reset(time.Duration(j*k) * time.Millisecond)
					time.Sleep(time.Millisecond)
					y.timer.Stop()
				}
			})
		}
		wg.Wait()
	})
}

func pending(t *testing.T, i int) {
	synctest.Test(t, func(t *testing.T) {
		newThing(i, time.Hour, 0) // still there when the bubble ends
	})
}

func measure(name string, n int, f func(i int)) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(30 * time.Millisecond)
		return lk_graph.Live()
	}
	for i := range 20 {
		f(i)
	}
	before, had := settle(), calls.Load()
	for i := range n {
		f(i)
	}
	left := settle() - before
	fmt.Printf("%-40s %6.2f objects for each round, %d calls\n", name, float64(left)/float64(n), calls.Load()-had)
	if _, fault := check(); fault != "" {
		fmt.Printf("FAIL: %s: %s\n", name, fault)
		os.Exit(1)
	}
}

func test(t *testing.T) {
	for round := range 3 {
		runtime.GOMAXPROCS([]int{2, 4, 1}[round])
		stop := make(chan bool)
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
					if _, fault := check(); fault != "" {
						fmt.Println("FAIL:", fault)
						os.Exit(1)
					}
					time.Sleep(200 * time.Microsecond)
				}
			}
		}()
		var wg sync.WaitGroup
		for k := range 3 {
			wg.Go(func() {
				for i := range 4000 {
					storm(i + k)
				}
			})
		}
		wg.Wait()
		close(stop)
	}
	measure("storm", 3000, storm)
	measure("zombies", 200, zombies)
	measure("weak pointers", 2000, watched)
	measure("finalizers", 2000, finalizer)
	measure("bubble", 300, func(i int) { bubble(t, i) })
	measure("pending when the bubble ends", 300, func(i int) { pending(t, i) })
	fmt.Println(calls.Load(), "calls,", stopped.Load(), "stopped,", finalized.Load(), "finalized")
	fmt.Println("ok")
}

func main() {
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	testing.Init()
	testing.Main(func(string, string) (bool, error) { return true, nil }, []testing.InternalTest{{Name: "Timers", F: test}}, nil, nil)
}
