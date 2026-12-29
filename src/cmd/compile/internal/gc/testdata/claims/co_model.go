// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_model has several goroutines that change random rooms, players, books and notes: they
// create them, move them between their parents, put them into collections of others, start
// their timers, and drop them. All that can be reached must have its contents, and the
// counts must agree with the slots.
package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname
	"weak"

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type stamp struct{ id, inv int }

var ids, fired, strong atomic.Int64

func newStamp() stamp {
	id := int(ids.Add(1))
	return stamp{id, ^id}
}

func (s *stamp) ok() { live.Check(s.inv == ^s.id, "object") }

type room struct {
	stamp
	set   map[*player]bool
	list  []*player
	fixed map[int]*player
	teams map[int][]*player
}

type player struct {
	stamp
	room *room
	idle *time.Timer
	card *card
	bag  map[int]*item
}

type card struct {
	stamp
	of *player
}

type item struct {
	stamp
	in *player
}

func (p *player) expire() {
	p.ok()
	fired.Add(1)
}

type world struct {
	mu    sync.Mutex
	rooms [6]*room
	held  [6]*player
	index map[int]*player // players of all rooms
	weaks [6]weak.Pointer[player]
	any   [4]any
	funcs [4]func() int
}

func newRoom() *room {
	return &room{stamp: newStamp(), set: map[*player]bool{}, fixed: map[int]*player{}, teams: map[int][]*player{}}
}

func (w *world) room(r *rand.Rand) *room {
	x := &w.rooms[r.IntN(len(w.rooms))]
	if *x == nil {
		*x = newRoom()
	}
	return *x
}

func (w *world) player(r *rand.Rand) *player {
	switch x := w.room(r); r.IntN(6) {
	case 0:
		return w.held[r.IntN(len(w.held))]
	case 1, 2:
		for p := range x.set {
			return p
		}
	case 3:
		if len(x.list) > 0 {
			return x.list[r.IntN(len(x.list))]
		}
	case 4:
		return x.fixed[r.IntN(2)]
	case 5:
		for _, p := range w.index {
			return p
		}
	}
	return nil
}

func (x *room) take(p *player, r *rand.Rand) {
	switch r.IntN(6) {
	case 0, 1:
		x.set[p] = true
	case 2:
		x.list = append(x.list, p)
	case 3:
		x.fixed[r.IntN(2)] = p
	case 4:
		k := r.IntN(20)
		x.teams[k] = append(x.teams[k], p)
	case 5:
		x.list = slices.Insert(x.list, 0, p)
	}
}

func (x *room) lose(p *player, r *rand.Rand) {
	delete(x.set, p)
	if i := slices.Index(x.list, p); i >= 0 {
		x.list = slices.Delete(x.list, i, i+1)
	}
	if r.IntN(4) != 0 {
		for i := range x.fixed {
			if x.fixed[i] == p {
				delete(x.fixed, i)
			}
		}
		for k, team := range x.teams {
			if slices.Contains(team, p) {
				delete(x.teams, k)
			}
		}
	}
}

func (w *world) step(r *rand.Rand) *player {
	w.mu.Lock()
	defer w.mu.Unlock()
	x, p := w.room(r), w.player(r)
	if p == nil {
		p = &player{stamp: newStamp()}
		if r.IntN(4) != 0 {
			p.room = x
		}
		x.take(p, r)
	}
	p.ok()
	switch k := r.IntN(30); k {
	case 0, 1, 2, 3:
		q := &player{stamp: newStamp(), room: x}
		x.take(q, r)
		p = q
	case 4, 5, 6:
		if p.room != nil {
			p.room.lose(p, r)
		}
	case 7, 8, 9: // moves, in one order or the other
		old := p.room
		if r.IntN(2) == 0 && old != nil {
			old.lose(p, r)
		}
		if r.IntN(2) == 0 {
			p.room = x
			x.take(p, r)
		} else {
			x.take(p, r)
			p.room = x
		}
		if old != nil && r.IntN(2) == 0 {
			old.lose(p, r)
		}
	case 10:
		x.take(p, r) // although it may be in another room
	case 11, 12:
		if p.idle != nil {
			p.idle.Stop()
		}
		p.idle = time.AfterFunc(time.Duration(r.IntN(5))*20*time.Microsecond, p.expire)
	case 13:
		if p.idle != nil {
			p.idle.Reset(time.Duration(r.IntN(50)) * time.Microsecond)
		}
	case 14:
		if p.idle != nil && p.idle.Stop() {
			p.idle = nil
		}
	case 15, 16:
		p.card = &card{stamp: newStamp(), of: p}
	case 17:
		p.card = nil
	case 18, 19:
		if p.bag == nil {
			p.bag = map[int]*item{}
		}
		p.bag[r.IntN(12)] = &item{stamp: newStamp(), in: p}
	case 20:
		for k, t := range p.bag {
			t.ok()
			delete(p.bag, k)
			if q := w.player(r); q != nil && q.bag != nil {
				t.in = q
				q.bag[k] = t
			}
			break
		}
	case 21:
		clear(p.bag)
	case 22:
		w.rooms[r.IntN(len(w.rooms))] = nil
	case 23:
		w.held[r.IntN(len(w.held))] = p
	case 24:
		w.held[r.IntN(len(w.held))] = nil
	case 25:
		if len(w.index) > 40 {
			w.index = nil
		}
		if w.index == nil {
			w.index = map[int]*player{}
		}
		w.index[p.id] = p
	case 26:
		w.weaks[r.IntN(len(w.weaks))] = weak.Make(p)
		if q := w.weaks[r.IntN(len(w.weaks))].Value(); q != nil {
			strong.Add(1)
			q.walk(40)
		}
	case 27:
		w.any[r.IntN(len(w.any))] = [...]any{x, p, x.list, x.set, nil}[r.IntN(5)]
	case 28:
		w.funcs[r.IntN(len(w.funcs))] = func() int { return x.id + p.id }
	case 29:
		switch r.IntN(4) {
		case 0:
			clear(x.list)
			x.list = x.list[:0]
		case 1:
			clear(x.set)
		case 2:
			p.room = nil
		case 3:
			x.list = slices.Clone(x.list)
		}
	}
	return p
}

// walk looks at what p leads to.
func (p *player) walk(limit int) {
	see := func(q *player) {
		if q != nil && limit > 0 {
			limit--
			q.ok()
			if q.card != nil {
				q.card.ok()
				live.Check(q.card.of == q, "card")
			}
			for _, t := range q.bag {
				t.ok()
				t.in.ok()
			}
			if q.room != nil {
				q.room.ok()
			}
		}
	}
	see(p)
	if x := p.room; x != nil {
		for q := range x.set {
			see(q)
		}
		for _, q := range x.list {
			see(q)
		}
		for _, team := range x.teams {
			for _, q := range team {
				see(q)
			}
		}
	}
}

func model(seed uint64, workers, steps int) (members int) {
	worlds := make([]world, workers+1)
	var wg sync.WaitGroup
	for id := range workers {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(id), seed))
			var held [8]*player
			for i := range steps {
				w := &worlds[r.IntN(len(worlds))]
				held[i%len(held)] = w.step(r)
				if p := held[r.IntN(len(held))]; p != nil {
					p.ok()
				}
				if i%100 == 0 {
					w.mu.Lock()
					for _, x := range w.rooms {
						if x != nil {
							x.ok()
							for p := range x.set {
								p.walk(30)
								break
							}
						}
					}
					w.mu.Unlock()
				}
				if i%50 == 0 {
					alive, fault := check()
					if fault != "" {
						fmt.Printf("FAIL: seed %d, worker %d, step %d: %s\n", seed, id, i, fault)
						os.Exit(1)
					}
					members = max(members, alive)
				}
			}
		})
	}
	wg.Wait()
	return members
}

func limit() {
	var m runtime.MemStats
	for {
		time.Sleep(20 * time.Millisecond)
		if runtime.ReadMemStats(&m); m.Sys > 5<<29 {
			fmt.Println("FAIL: 2.5 GB")
			os.Exit(1)
		}
	}
}

func main() {
	go limit()
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	start := time.Now()
	seed := uint64(start.UnixNano())
	for round := uint64(0); time.Since(start) < 20*time.Second; round++ {
		runtime.GOMAXPROCS(1 + int(round%4))
		objects := lk_graph.Live()
		before, _ := check()
		n := model(seed+round, 1+int(round%4), 6000)
		time.Sleep(5 * time.Millisecond)
		left := lk_graph.Live() - objects
		after, _ := check()
		fmt.Printf("seed %d: up to %d members, %d members and %d objects stay; %d calls of timers, %d strong pointers\n", seed+round, n, after-before, left, fired.Load(), strong.Load())
	}
	fmt.Println("ok")
}
