// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fa_timers has timers whose functions refer to what has the timer. All of it is freed when
// the timer is not pending any more, and never before.
package main

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

// A watcher calls its function if nobody has called touch for some time.
type watcher struct {
	mu    sync.Mutex
	timer *time.Timer
	name  *string
	fired chan string
}

func newWatcher(d time.Duration, i int) *watcher {
	name := fmt.Sprint("watcher ", i)
	w := &watcher{name: &name, fired: make(chan string, 4)}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.timer = time.AfterFunc(d, w.expire)
	return w
}

func (w *watcher) expire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fired <- *w.name
}

// A plain has nothing that says that it can be in a cycle, except for the timer.
type plain struct {
	t *time.Timer
	n int
}

func (p *plain) expire() { p.n++ }

// A lease is known to those that wait for its end, and to a table.
type lease struct {
	timer *time.Timer
	table *table
	key   int
	ends  []func(int)
}

type table struct {
	mu     sync.Mutex
	leases map[int]*lease
}

func (t *table) add(key int, d time.Duration, ends func(int)) *lease {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := &lease{table: t, key: key, ends: []func(int){ends}}
	l.timer = time.AfterFunc(d, func() { l.end() })
	t.leases[key] = l
	return l
}

func (l *lease) end() {
	l.table.mu.Lock()
	defer l.table.mu.Unlock()
	if l.table.leases[l.key] == l {
		delete(l.table.leases, l.key)
		for _, f := range l.ends {
			f(l.key)
		}
	}
}

func main() {
	time.AfterFunc(2*time.Minute, func() { panic("hangs") })
	const never = time.Hour

	live.Main("stopped", func(i int) {
		w := newWatcher(never, i)
		live.Check(w.timer.Stop(), "Stop")
		live.Check(!w.timer.Stop(), "second Stop")
	})
	live.Main("plain", func(i int) {
		p := new(plain)
		p.t = time.AfterFunc(never, p.expire)
		live.Check(p.t.Stop() && p.n == 0, "Stop")
	})
	live.Main("only the timer has it", func(i int) {
		fired := newWatcher(time.Microsecond, i).fired
		live.Churn()
		live.Check(<-fired == fmt.Sprint("watcher ", i), "name")
	})
	live.Main("reset", func(i int) {
		w := newWatcher(never, i)
		live.Check(w.timer.Reset(time.Microsecond), "Reset of a pending timer")
		<-w.fired
		live.Check(!w.timer.Reset(never), "Reset after the call")
		live.Check(w.timer.Stop(), "Stop")
		live.Check(!w.timer.Reset(0), "Reset after Stop")
		live.Check(<-w.fired == *w.name, "name")
	})
	live.Main("a function that starts its timer again", func(i int) {
		done, n := make(chan bool), 0
		var t *time.Timer
		var mu sync.Mutex
		mu.Lock()
		t = time.AfterFunc(0, func() {
			mu.Lock()
			defer mu.Unlock()
			if n++; n == 3 {
				close(done)
				return
			}
			t.Reset(0)
		})
		mu.Unlock()
		<-done
	})
	leases := func(stay bool) {
		t := &table{leases: map[int]*lease{}}
		ended := make(chan int, 4)
		t.add(1, 0, func(key int) { ended <- key })
		l := t.add(2, never, func(key int) { ended <- key })
		live.Check(<-ended == 1, "lease 1")
		l.timer.Reset(0)
		live.Check(<-ended == 2, "lease 2")
		if stay {
			live.Check(t.add(3, never, nil).timer.Stop(), "Stop")
		}
	}
	live.Main("leases", func(int) { leases(false) })
	live.Open("leases that stay in their table", "a table with pointers is no container", func(int) { leases(true) })
	live.Main("contexts", func(i int) {
		ctx, cancel := context.WithTimeout(context.Background(), never)
		inner, stop := context.WithTimeout(ctx, time.Microsecond)
		<-inner.Done()
		live.Check(inner.Err() == context.DeadlineExceeded && ctx.Err() == nil, "Err")
		cancel()
		stop()
	})

	// Others stop the timer or start it again while it calls its function.
	var calls atomic.Int64
	live.Main("many at once", func(i int) {
		p := new(plain)
		var mu sync.Mutex
		mu.Lock()
		p.t = time.AfterFunc(time.Duration(i%3), func() {
			mu.Lock()
			defer mu.Unlock()
			p.expire()
			calls.Add(1)
		})
		mu.Unlock()
		t := p.t
		var wg sync.WaitGroup
		for k := range 3 {
			wg.Go(func() {
				for j := range 10 {
					if (i+j+k)%2 == 0 {
						t.Stop()
					} else {
						t.Reset(time.Duration(j%2) * time.Microsecond)
					}
					if j == 5 {
						runtime.Gosched()
					}
				}
			})
		}
		wg.Wait()
		t.Stop()
	})
	live.Check(calls.Load() > 0, "calls")

	if _, fault := check(); fault != "" {
		panic(fault)
	}
	fmt.Println("ok")
}
