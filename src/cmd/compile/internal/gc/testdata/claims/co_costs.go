// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_costs prints how long it takes to add an object to a collection of its parent and to
// remove it, if there are few or many others. The time should not depend on their number.
package main

import (
	"fmt"
	"os"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type room struct {
	set  map[*player]bool
	byID map[int]*player
	list []*player
}

type player struct {
	room *room
	idle *time.Timer
	id   int
	at   int // in the list
}

func (p *player) expire() { p.id = -1 }

//go:noinline
func newPlayer(r *room, id int, timer bool) *player {
	p := &player{room: r, id: id}
	if timer {
		p.idle = time.AfterFunc(time.Hour, p.expire)
		p.idle.Stop()
	}
	return p
}

type kind struct {
	name        string
	add, remove func(r *room, p *player)
}

func push(r *room, p *player) {
	p.at = len(r.list)
	r.list = append(r.list, p)
}

var kinds = []kind{
	{"none", func(*room, *player) {}, func(*room, *player) {}},
	{"map of players", func(r *room, p *player) { r.set[p] = true }, func(r *room, p *player) { delete(r.set, p) }},
	{"map by number", func(r *room, p *player) { r.byID[p.id] = p }, func(r *room, p *player) { delete(r.byID, p.id) }},
	{"slice, last one", push, func(r *room, p *player) {
		r.list[p.at] = nil
		r.list = r.list[:p.at]
	}},
	{"slice, first one replaced", func(r *room, p *player) {
		if len(r.list) == 0 {
			r.list = append(r.list, nil)
		}
		r.list[0] = p
	}, func(r *room, p *player) { r.list[0] = nil }},
	{"slice as a queue", push, func(r *room, p *player) {
		r.list[0] = nil
		r.list = r.list[1:]
	}},
}

func main() {
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	// With an argument, there are many children too.
	sizes, rounds := []int{10, 1000}, 1000
	if len(os.Args) > 1 {
		sizes, rounds = []int{10, 1000, 4000, 100000}, 20000
	}
	for _, timer := range []bool{false, true} {
		for _, k := range kinds {
			fmt.Printf("%-28s timer %-5v", k.name, timer)
			for _, n := range sizes {
				r := &room{set: map[*player]bool{}, byID: map[int]*player{}}
				start := time.Now()
				for i := range n {
					k.add(r, newPlayer(r, i, timer))
				}
				fill := time.Since(start) / time.Duration(n)
				var longest time.Duration
				start = time.Now()
				last := start
				for i := range rounds {
					p := newPlayer(r, n+i, timer)
					k.add(r, p)
					k.remove(r, p)
					if i%16 == 0 {
						now := time.Now()
						longest = max(longest, now.Sub(last))
						last = now
					}
				}
				took := time.Since(start) / time.Duration(rounds)
				start = time.Now()
				r = nil
				live.Churn()
				fmt.Printf(" | %d: fill %v, in and out %v, 16 at most %v, drop %v", n, fill, took, longest.Round(time.Microsecond), time.Since(start).Round(time.Microsecond))
			}
			fmt.Println()
			if _, fault := check(); fault != "" {
				fmt.Println("FAIL:", fault)
				os.Exit(1)
			}
		}
	}
	// A slice with room for many, but only one in it.
	for _, size := range sizes {
		r := &room{list: make([]*player, 0, size)}
		start := time.Now()
		for i := range rounds {
			p := newPlayer(r, i, false)
			push(r, p)
			r.list[0] = nil
			r.list = r.list[:0]
		}
		fmt.Printf("the only one, room for %d: %v\n", size, time.Since(start)/time.Duration(rounds))
	}
	fmt.Println("ok")
}
