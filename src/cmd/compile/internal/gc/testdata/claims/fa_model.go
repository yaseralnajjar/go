// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Fa_model changes random graphs with cycles from several goroutines, and checks that
// each node that a goroutine can still reach has its contents. This must hold as well if
// the compiler puts the nodes into families by any of their fields (-d=ownpaths=all).
package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	_ "unsafe" // for linkname
	"weak"

	"progs/live"
)

type node struct {
	id     int
	up     *node
	next   *node
	inside part
	any    any
	call   func() *node
	kids   []*node
	row    [3]*node
	ptr    atomic.Pointer[node]
	other  *extra
	check  int
}

type part struct {
	n     int
	owner *node
}

// An extra is a member of other families than its node.
type extra struct {
	a, b  *node
	x     *extra
	check int
}

// A box is a value in an interface.
type box struct{ n *node }

// A graph is protected by its lock, except for id and check, which do not change.
type graph struct {
	mu    sync.Mutex
	roots [8]*node
	weak  [4]weak.Pointer[node]
	byID  map[int]*node
}

var ids, finalized atomic.Int64

func (n *node) ok() bool { return n.check == ^n.id }

// pick returns a node of g, or nil.
func (g *graph) pick(r *rand.Rand) *node {
	n := g.roots[r.IntN(len(g.roots))]
	for range r.IntN(6) {
		if n == nil {
			return nil
		}
		m := n.follow(r.IntN(10))
		if m == nil {
			break
		}
		n = m
	}
	return n
}

func (n *node) follow(k int) *node {
	switch k {
	case 0:
		return n.up
	case 1:
		return n.next
	case 2:
		return n.inside.owner
	case 3:
		switch x := n.any.(type) {
		case *node:
			return x
		case box:
			return x.n
		}
	case 4:
		if n.call != nil {
			return n.call()
		}
	case 5:
		if len(n.kids) > 0 {
			return n.kids[len(n.kids)/2]
		}
	case 6:
		return n.row[1]
	case 7:
		return n.ptr.Load()
	case 8:
		if n.other != nil {
			live.Check(n.other.check == 77, "extra")
			return n.other.a
		}
	case 9:
		if n.other != nil && n.other.x != nil {
			live.Check(n.other.x.check == 77, "extra of an extra")
			return n.other.x.b
		}
	}
	return nil
}

func newNode(up, next *node) *node {
	id := int(ids.Add(1))
	return &node{id: id, check: ^id, up: up, next: next}
}

// set changes one of the fields of n.
func (n *node) set(r *rand.Rand, m, o *node) {
	switch r.IntN(16) {
	case 0:
		n.up = m
	case 1:
		n.next = m
	case 2:
		n.inside = part{n.id, m}
	case 3:
		n.any = m
	case 4:
		n.any = box{m}
	case 5:
		n.call = func() *node { return m }
	case 6:
		n.kids = append(n.kids, m, o)
		if len(n.kids) > 12 {
			n.kids = n.kids[6:]
		}
	case 7:
		n.row = [3]*node{m, o, n}
	case 8:
		copy(n.row[1:], n.row[:])
		n.row[0] = o
	case 9:
		copy(n.row[:], n.row[1:])
	case 10:
		n.ptr.Store(m)
	case 11:
		n.ptr.CompareAndSwap(m, o)
	case 12:
		n.other = &extra{a: m, b: o, x: n.other, check: 77}
		if n.other.x != nil {
			n.other.x.x = nil
		}
	case 13:
		if n.other != nil {
			*n.other = extra{b: m, check: 77}
		}
	case 14:
		n.up, n.next, n.any, n.call, n.kids, n.other = nil, nil, nil, nil, nil, nil
		n.row = [3]*node{}
		n.ptr.Store(nil)
	case 15:
		if m != nil {
			n.up, m.up = m, n
		}
	}
}

// step does something with g, and returns a node of it.
func (g *graph) step(r *rand.Rand) *node {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch k := r.IntN(20); {
	case k < 6:
		n := newNode(g.pick(r), g.pick(r))
		if r.IntN(2) == 0 {
			n.set(r, g.pick(r), g.pick(r))
		}
		if r.IntN(200) == 0 {
			runtime.SetFinalizer(n, func(n *node) {
				live.Check(n.ok(), "finalized node")
				finalized.Add(1)
			})
		}
		g.roots[r.IntN(len(g.roots))] = n
		return n
	case k < 16:
		if n := g.pick(r); n != nil {
			n.set(r, g.pick(r), g.pick(r))
			return n
		}
	case k < 17:
		g.roots[r.IntN(len(g.roots))] = nil
	case k < 18:
		if n := g.pick(r); n != nil {
			g.weak[r.IntN(len(g.weak))] = weak.Make(n)
		}
	case k < 19:
		if n := g.weak[r.IntN(len(g.weak))].Value(); n != nil {
			live.Check(n.ok(), "node of a weak pointer")
			g.roots[r.IntN(len(g.roots))] = n
		}
	default:
		if g.byID == nil || r.IntN(10) == 0 {
			g.byID = map[int]*node{}
		}
		if n := g.pick(r); n != nil {
			g.byID[r.IntN(20)] = n
		}
		for _, n := range g.byID {
			live.Check(n.ok(), "node of a map")
		}
	}
	return g.pick(r)
}

// walk checks all nodes that can be reached from n, up to a limit.
func walk(n *node, seen map[*node]bool) {
	if n == nil || seen[n] || len(seen) > 300 {
		return
	}
	live.Check(n.ok(), "node")
	seen[n] = true
	for k := range 10 {
		walk(n.follow(k), seen)
	}
	for _, m := range n.kids {
		walk(m, seen)
	}
}

// alone changes graphs in a single goroutine, and checks the families now and then. All that
// it does follows from the seed, so a fault can be found again. With the seeds 23 and 120,
// members stayed in a spoke that had become the one of another member.
func alone(seed uint64) {
	r := rand.New(rand.NewPCG(seed, 7))
	graphs := make([]graph, 2)
	for i := range 1000 {
		graphs[r.IntN(len(graphs))].step(r)
		if i%200 != 199 {
			continue
		}
		if _, fault := check(); fault != "" {
			panic(fmt.Sprintf("seed %d, step %d: %s", seed, i, fault))
		}
	}
}

func main() {
	seeds := 125
	if len(os.Args) > 1 { // look for a rare case
		seeds, _ = strconv.Atoi(os.Args[1])
	}
	for seed := range seeds {
		alone(uint64(seed))
	}
	const workers, steps = 3, 60000
	graphs := make([]graph, 4)
	var wg sync.WaitGroup
	var checks, members int
	for w := range workers {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 5))
			var held [8]*node // without the lock
			for i := range steps {
				g := &graphs[r.IntN(len(graphs))]
				held[i%len(held)] = g.step(r)
				if n := held[r.IntN(len(held))]; n != nil {
					live.Check(n.ok(), "node without the lock")
				}
				if i%500 == 0 {
					g.mu.Lock()
					for _, n := range g.roots {
						walk(n, map[*node]bool{})
					}
					g.mu.Unlock()
				}
				if w == 0 && i%100 == 0 {
					alive, fault := check()
					if fault != "" {
						panic(fmt.Sprintf("step %d: %s", i, fault))
					}
					checks++
					members = max(members, alive)
				}
				if i%2000 == 0 { // start again, so that the graphs stay small
					g.mu.Lock()
					clear(g.roots[:])
					g.byID = nil
					g.mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	fmt.Printf("%d checks with up to %d members\n", checks, members)
	joined, refused, linked, partly, left, sealed, kept := stats()
	fmt.Printf("members %d, refused %d; paths %d, without effect %d, ended %d; families freed %d; %d kept, %d finalized\n",
		joined, refused, linked, partly, left, sealed, kept, finalized.Load())
	fmt.Println("ok")
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

//go:linkname stats runtime.ownfamilystats
func stats() (joined, refused, linked, partly, left, sealed, kept int64)
