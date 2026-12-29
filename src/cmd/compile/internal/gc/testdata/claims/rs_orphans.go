// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_orphans has objects that lose their parent while others still depend on them. The runtime
// remembers those for a while. A part of a tree is cut off and gets new children, nodes are
// cleared at once, and several goroutines move parts of one tree.
package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

// A scope only knows its parent, and the last child that it got.
type scope struct {
	parent *scope
	last   *scope
	id     int
}

//go:noinline
func newScope(parent *scope, id int) *scope {
	s := &scope{parent: parent, id: id}
	if parent != nil {
		parent.last = s
	}
	return s
}

// cut takes a scope with n children out of its parent, and gives it another child.
func cut(n int) {
	r := newScope(nil, 0)
	y := newScope(r, 1)
	var all []*scope
	for i := range n {
		all = append(all, newScope(y, i))
	}
	x := newScope(nil, 2)
	y.last = nil
	r.last = nil
	y.parent = nil
	x.parent = y
	for i, c := range all {
		live.Check(c.parent == y && c.id == i, "child")
	}
	live.Check(x.parent == y && y.id == 1, "new child")
}

type node struct {
	parent      *node
	first, next *node
	id          int
}

func (p *node) add(n *node) {
	n.parent, n.next = p, p.first
	p.first = n
}

func (p *node) remove(n *node) {
	at := &p.first
	for *at != n {
		at = &(*at).next
	}
	*at = n.next
	n.parent, n.next = nil, nil
}

// clearAll clears n nodes that have children, without a stop between them.
func clearAll(n int) {
	r := &node{id: -1}
	var mids, leaves []*node
	for i := range n {
		m := &node{id: i}
		r.add(m)
		l := &node{id: i}
		m.add(l)
		mids, leaves = append(mids, m), append(leaves, l)
	}
	r.first = nil
	for _, m := range mids {
		*m = node{}
	}
	for i, l := range leaves {
		live.Check(l.id == i && l.parent == mids[i], "leaf")
	}
}

// moves has several goroutines that move parts of one tree. Each of them takes a node out in
// one critical section, and puts it in again in a later one.
func moves(workers, steps int, seed uint64) {
	var mu sync.Mutex
	root := &node{id: -1}
	const n = 40
	all := make([]*node, n)
	for i := range all {
		all[i] = &node{id: i}
		root.add(all[i])
	}
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			rnd := rand.New(rand.NewPCG(seed, uint64(w)))
			for range steps {
				mu.Lock()
				x := all[rnd.IntN(n)]
				if x.parent != nil {
					x.parent.remove(x)
				}
				kid := x.first
				if kid != nil && rnd.IntN(4) == 0 {
					x.remove(kid)
					root.add(kid)
				}
				if rnd.IntN(8) == 0 {
					i := rnd.IntN(n)
					old := all[i]
					if old.parent == nil && old.first == nil {
						all[i] = &node{id: i}
						root.add(all[i])
					}
				}
				mu.Unlock()
				if rnd.IntN(4) == 0 {
					runtime.Gosched()
				}
				mu.Lock()
				if x.parent == nil {
					to := all[rnd.IntN(n)]
					for up := to; up != nil; up = up.parent {
						if up == x {
							to = root
							break
						}
					}
					to.add(x)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for i, x := range all {
		live.Check(x.id == i, "node")
		if x.parent != nil {
			found := false
			for c := x.parent.first; c != nil; c = c.next {
				found = found || c == x
			}
			live.Check(found, "parent")
		}
	}
}

func measure(name string, rounds int, f func(i int)) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(20 * time.Millisecond)
		return lk_graph.Live()
	}
	f(0)
	base := settle()
	start := time.Now()
	for i := range rounds {
		f(i)
	}
	d := time.Since(start)
	stay := settle() - base
	_, fault := check()
	fmt.Printf("%-40s %8.2f objects stay per round, %v per round\n", name, float64(stay)/float64(rounds), (d / time.Duration(rounds)).Round(100*time.Nanosecond))
	if fault != "" {
		fmt.Printf("%s: check: %s\n", name, fault)
		os.Exit(1)
	}
}

func main() {
	time.AfterFunc(2*time.Minute, func() { panic("hangs") })
	measure("nodes cleared, 4", 200, func(int) { clearAll(4) })
	measure("nodes cleared, 30", 200, func(int) { clearAll(30) })
	seed := uint64(time.Now().UnixNano())
	fmt.Println("seed", seed)
	measure("moves, 1 goroutine", 10, func(i int) { moves(1, 3000, seed+uint64(i)) })
	measure("moves, 4 goroutines", 20, func(i int) { moves(4, 3000, seed+uint64(i)) })
	measure("cut off, 2 children", 1000, func(int) { cut(2) })
	measure("cut off, 100 children", 200, func(int) { cut(100) })
	fmt.Println("ok")
}
