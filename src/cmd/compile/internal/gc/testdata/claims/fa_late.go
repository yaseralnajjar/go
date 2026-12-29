// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Fa_late is fa_model with objects that only know each other by interfaces, functions,
// slices and maps, so that no type says that there can be cycles. The runtime finds that
// out when a store closes one.
package main

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	_ "unsafe" // for linkname

	"progs/live"
)

// A peer is an object of a graph.
type peer interface {
	link(k int) peer
	set(k int, p, q peer)
	ok() bool
}

type stamp struct{ id, check int }

var ids atomic.Int64

func newStamp() stamp {
	id := int(ids.Add(1))
	return stamp{id, ^id}
}

func (s *stamp) ok() bool { return s.check == ^s.id }

type pair struct {
	stamp
	a, b peer
}

func (x *pair) link(k int) peer {
	if k%2 == 0 {
		return x.a
	}
	return x.b
}

func (x *pair) set(k int, p, q peer) {
	switch k % 4 {
	case 0:
		x.a = p
	case 1:
		x.b = p
	case 2:
		x.a, x.b = p, q
	case 3:
		x.a, x.b = x.b, x.a
	}
}

type group struct {
	stamp
	first peer
	list  []peer
	names map[int]peer
}

func (x *group) link(k int) peer {
	switch {
	case k%3 == 0:
		return x.first
	case k%3 == 1 && len(x.list) > 0:
		return x.list[k%len(x.list)]
	}
	return x.names[k%4]
}

func (x *group) set(k int, p, q peer) {
	switch k % 8 {
	case 0:
		x.first = p
	case 1, 2:
		x.list = append(x.list, p, q)
	case 3:
		if len(x.list) > 3 {
			x.list = x.list[2:]
		}
	case 4:
		if len(x.list) > 0 {
			x.list[k%len(x.list)] = p
		}
	case 5, 6:
		if x.names == nil {
			x.names = map[int]peer{}
		}
		x.names[k%4] = p
	case 7:
		x.first, x.list, x.names = p, nil, nil
	}
}

type caller struct {
	stamp
	f    func() peer
	back peer
	many [6]peer
}

func (x *caller) link(k int) peer {
	switch {
	case k%3 == 0 && x.f != nil:
		return x.f()
	case k%3 == 1:
		return x.back
	}
	return x.many[k%len(x.many)]
}

func (x *caller) set(k int, p, q peer) {
	switch k % 7 {
	case 0:
		x.f = func() peer { return p }
	case 1:
		x.f = func() peer { return x.back }
	case 2:
		x.back = p
	case 3, 4:
		x.many[k%len(x.many)] = p
	case 5:
		copy(x.many[1:], x.many[:])
		x.many[0] = q
	case 6:
		x.f, x.back, x.many = nil, p, [6]peer{q}
	}
}

// A graph is protected by its lock, except for the stamps, which do not change.
type graph struct {
	mu    sync.Mutex
	roots [6]peer
}

func (g *graph) pick(r *rand.Rand) peer {
	p := g.roots[r.IntN(len(g.roots))]
	for range r.IntN(6) {
		if p == nil {
			return nil
		}
		q := p.link(r.IntN(24))
		if q == nil {
			break
		}
		p = q
	}
	return p
}

func (g *graph) step(r *rand.Rand) peer {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch k := r.IntN(20); {
	case k < 5:
		var p peer
		switch r.IntN(3) {
		case 0:
			p = &pair{stamp: newStamp(), a: g.pick(r)}
		case 1:
			p = &group{stamp: newStamp(), first: g.pick(r)}
		case 2:
			p = &caller{stamp: newStamp(), back: g.pick(r)}
		}
		if q := g.pick(r); q != nil {
			q.set(r.IntN(168), p, g.pick(r))
		}
		g.roots[r.IntN(len(g.roots))] = p
		return p
	case k < 18:
		if p := g.pick(r); p != nil {
			p.set(r.IntN(168), g.pick(r), g.pick(r))
			return p
		}
	default:
		g.roots[r.IntN(len(g.roots))] = nil
	}
	return g.pick(r)
}

// walk checks all objects that can be reached from p, up to a limit.
func walk(p peer, seen map[peer]bool) {
	if p == nil || seen[p] || len(seen) > 300 {
		return
	}
	live.Check(p.ok(), "object")
	seen[p] = true
	for k := range 24 {
		walk(p.link(k), seen)
	}
}

func model(workers, steps int) (checks, members int) {
	graphs := make([]graph, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 9))
			var held [8]peer // without the lock
			for i := range steps {
				g := &graphs[r.IntN(len(graphs))]
				held[i%len(held)] = g.step(r)
				if p := held[r.IntN(len(held))]; p != nil {
					live.Check(p.ok(), "object without the lock")
				}
				if i%500 == 0 {
					g.mu.Lock()
					for _, p := range g.roots {
						walk(p, map[peer]bool{})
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
				if i%200 == 0 { // start again, so that the graphs stay small
					g.mu.Lock()
					clear(g.roots[:])
					g.mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	return checks, members
}

func main() {
	checks, members := model(3, 60000)
	fmt.Printf("%d checks with up to %d members\n", checks, members)
	joined, refused, linked, partly, left, sealed, kept := stats()
	fmt.Printf("members %d, refused %d; paths %d, without effect %d, ended %d; families freed %d; %d kept\n",
		joined, refused, linked, partly, left, sealed, kept)
	// An object can be in more rings than it can have families, so some may stay behind.
	before, _ := check()
	model(1, 20000)
	after, fault := check()
	if fault != "" {
		panic(fault)
	}
	fmt.Printf("%d members stay behind\n", after-before)
	fmt.Println("ok")
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

//go:linkname stats runtime.ownfamilystats
func stats() (joined, refused, linked, partly, left, sealed, kept int64)
