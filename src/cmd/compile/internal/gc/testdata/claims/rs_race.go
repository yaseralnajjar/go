// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_race has one goroutine that goes along a chain, as rs_cursor does, and others that look
// at the same place. They are done with an object at about the time when it is left.
package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type scope struct {
	outer *scope
	id    int
	inv   int
}

type resolver struct {
	mu   sync.Mutex
	cur  *scope
	fail func(string)
	n    int
}

//go:noinline
func newScope(outer *scope, id int) *scope { return &scope{outer: outer, id: id, inv: ^id} }

func newResolver() *resolver {
	r := new(resolver)
	r.fail = func(string) { r.n++ }
	return r
}

func (r *resolver) look() *scope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

//go:noinline
func (r *resolver) leave() (left bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		r.cur = r.cur.outer
	}
	return r.cur != nil
}

func main() {
	time.AfterFunc(3*time.Minute, func() { panic("hangs") })
	const depth = 300
	var looked atomic.Int64
	start := time.Now()
	rounds := 0
	for ; time.Since(start) < 30*time.Second; rounds++ {
		r := newResolver()
		for i := range depth {
			r.cur = newScope(r.cur, i)
		}
		var wg sync.WaitGroup
		for k := range 2 {
			wg.Go(func() {
				sum := 0
				for {
					s := r.look()
					if s == nil {
						break
					}
					for range k * 5 {
						sum += s.id
					}
					live.Check(s.inv == ^s.id, "scope")
					looked.Add(1)
				}
				r.look()
				_ = sum
			})
		}
		n := 1
		for r.leave() {
			n++
		}
		live.Check(n == depth, "length of the chain")
		wg.Wait()
	}
	_, fault := check()
	live.Check(fault == "", fault)
	fmt.Println(rounds, "rounds,", looked.Load(), "times looked")
	fmt.Println("ok")
}
