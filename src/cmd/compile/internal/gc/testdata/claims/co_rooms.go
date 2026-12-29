// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_rooms has objects with a collection of others, which refer back to them: rooms with
// players in maps, slices, arrays and channels. The room is dropped with its players, or
// players come and go while the room stays. It checks the counts, and that no objects stay
// behind, except where the names in known say that this is not possible yet.
package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

// known has the starts of the names of what leaves objects behind.
var known = []string{
	// The runtime does not know the types of the elements of a channel.
	"room drops, channel",
	"player moves, the new room drops, channel",
	// The array has more than 4096 pointers, so it is no member of a family.
	"room with 10000 drops, slice",
	// By its type, a guest with a function or a context could be in more than two families.
	"hall drops, guests",
	// Three levels with rings of their own.
	"building drops, floors, people with timers",
	"book comes and goes with its notes",
}

var failed bool

func measure(name string, n int, f func(i int)) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(10 * time.Millisecond)
		return lk_graph.Live()
	}
	for i := range min(n, 20) {
		f(i)
	}
	before := settle()
	start := time.Now()
	for i := range n {
		f(i)
	}
	took := time.Since(start) / time.Duration(n)
	left := settle() - before
	mark := ""
	// A few objects can be those of the runtime, whatever n is.
	if left > 10 && 2*left >= int64(n) {
		mark = "   known"
		if !slices.ContainsFunc(known, func(s string) bool { return strings.HasPrefix(name, s) }) {
			mark = "   FAIL"
			failed = true
		}
	}
	fmt.Printf("%-48s %7.2f objects for each round, %v%s\n", name, float64(left)/float64(n), took, mark)
	if _, fault := check(); fault != "" {
		fmt.Printf("FAIL: %s: %s\n", name, fault)
		os.Exit(1)
	}
}

// A room has its players in every kind of collection.
type room struct {
	mu     sync.Mutex
	name   string
	byName map[string]*player
	set    map[*player]bool
	list   []*player
	bySeat map[int]seat
	teams  map[string][]*player
	seats  []seat
	queue  chan *player
}

type seat struct {
	n int
	p *player
}

type player struct {
	id, inv int
	room    *room
	idle    *time.Timer
	timeout bool
}

func newRoom(name string) *room {
	return &room{name: name, byName: map[string]*player{}, set: map[*player]bool{}, bySeat: map[int]seat{}, teams: map[string][]*player{}, queue: make(chan *player, 8)}
}

//go:noinline
func newPlayer(r *room, id int, timer bool) *player {
	p := &player{id: id, inv: ^id, room: r}
	if timer {
		p.idle = time.AfterFunc(time.Hour, p.expire)
	}
	return p
}

func (p *player) expire() { p.timeout = true }

func (p *player) stop() {
	if p.idle != nil {
		p.idle.Stop()
	}
}

func (p *player) check(r *room) { live.Check(p.inv == ^p.id && p.room == r, "player") }

var collections = []string{"map by name", "map of players", "slice", "map of structures", "map of slices", "slice of structures", "channel"}

func (r *room) add(p *player, how int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprint(p.id)
	switch how {
	case 0:
		r.byName[key] = p
	case 1:
		r.set[p] = true
	case 2:
		r.list = append(r.list, p)
	case 3:
		r.bySeat[p.id] = seat{p.id, p}
	case 4:
		r.teams[key[:1]] = append(r.teams[key[:1]], p)
	case 5:
		r.seats = append(r.seats, seat{p.id, p})
	case 6:
		r.queue <- p
	}
}

func (r *room) remove(p *player, how int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprint(p.id)
	without := func(list []*player) []*player {
		for i, q := range list {
			if q == p {
				list[i] = list[len(list)-1]
				list[len(list)-1] = nil
				return list[:len(list)-1]
			}
		}
		return list
	}
	switch how {
	case 0:
		delete(r.byName, key)
	case 1:
		delete(r.set, p)
	case 2:
		r.list = without(r.list)
	case 3:
		delete(r.bySeat, p.id)
	case 4:
		if r.teams[key[:1]] = without(r.teams[key[:1]]); len(r.teams[key[:1]]) == 0 {
			delete(r.teams, key[:1])
		}
	case 5:
		for i := range r.seats {
			if r.seats[i].p == p {
				last := len(r.seats) - 1
				r.seats[i] = r.seats[last]
				r.seats[last] = seat{}
				r.seats = r.seats[:last]
				break
			}
		}
	case 6:
		for q := range r.queue {
			if q == p {
				break
			}
			r.queue <- q
		}
	}
}

// Members have a part of their own that refers back to them, but no function.
type club struct{ members map[int]*member }

type member struct {
	club *club
	card *card
	n    int
}

type card struct {
	of *member
	n  int
}

func (c *club) join(id int) *member {
	m := &member{club: c, n: id}
	m.card = &card{of: m, n: ^id}
	c.members[id] = m
	return m
}

// A table has room for a few, and one of them is the host.
type table struct {
	chairs [4]*sitter
	host   *sitter
}

type sitter struct {
	at   *table
	idle *time.Timer
	n    int
}

func (s *sitter) expire() { s.n++ }

func (t *table) sit(i int) *sitter {
	s := &sitter{at: t, n: i}
	s.idle = time.AfterFunc(time.Hour, s.expire)
	s.idle.Stop()
	t.chairs[i] = s
	if t.host == nil {
		t.host = s
	}
	return s
}

// Guests have more than a timer. By their types they are like the connections of a server.
type hall struct {
	guests map[int]*guest
	last   int
}

type guest struct {
	hall  *hall
	leave func()
	ctx   context.Context
	stop  context.CancelFunc
	n     int
}

type key struct{}

func (h *hall) enter(id int, closure, ctx bool) *guest {
	g := &guest{hall: h, n: id}
	if closure {
		g.leave = func() { delete(g.hall.guests, g.n) }
	}
	if ctx {
		c, stop := context.WithCancel(context.WithValue(context.Background(), key{}, g))
		g.ctx, g.stop = c, stop
	}
	h.guests[id] = g
	return g
}

// A building has rooms, which have players with timers: three levels.
type building struct{ floors map[int]*floor }

type floor struct {
	in     *building
	people map[int]*person
	n      int
}

type person struct {
	at    *floor
	timer *time.Timer
	n     int
}

func (p *person) call() { p.n++ }

// Authors have books, and books have notes: three levels without timers.
type author struct {
	name  string
	books []*book
	next  int
}

type book struct {
	of    *author
	notes map[string]*note
}

type note struct {
	of   *book
	text string
}

func (a *author) write(notes int) *book {
	b := &book{of: a, notes: map[string]*note{}}
	for i := range notes {
		t := fmt.Sprint(i)
		b.notes[t] = &note{of: b, text: t}
	}
	a.books = append(a.books, b)
	return b
}

func (b *book) check(a *author, notes int) {
	live.Check(b.of == a && len(b.notes) == notes, "book")
	for t, n := range b.notes {
		live.Check(n.of == b && n.text == t, "note")
	}
}

func main() {
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	const n = 60
	for _, timer := range []bool{false, true} {
		with := ""
		if timer {
			with = ", timers"
		}
		for how, collection := range collections {
			measure("room drops, "+collection+with, n, func(i int) {
				r := newRoom("r")
				for k := range 4 {
					r.add(newPlayer(r, k, timer), how)
				}
				var kept *player
				r.each(func(p *player) {
					p.check(r)
					p.stop()
					kept = p
				})
				r = nil
				live.Churn()
				if kept != nil {
					kept.check(kept.room)
					live.Check(kept.room.name == "r", "room")
				}
			})
			lobby := newRoom("lobby")
			lobby.add(newPlayer(lobby, 1000, timer), how)
			measure("player comes and goes, "+collection+with, n, func(i int) {
				p := newPlayer(lobby, i%100, timer)
				lobby.add(p, how)
				p.stop()
				lobby.remove(p, how)
				p.check(lobby)
			})
			empty := newRoom("empty")
			measure("the only player comes and goes, "+collection+with, n, func(i int) {
				p := newPlayer(empty, i%100, timer)
				empty.add(p, how)
				p.stop()
				empty.remove(p, how)
			})
			hall := newRoom("hall")
			measure("player moves and leaves, "+collection+with, n, func(i int) {
				p := newPlayer(lobby, i%100, timer)
				lobby.add(p, how)
				lobby.remove(p, how)
				p.room = hall
				hall.add(p, how)
				p.check(hall)
				p.stop()
				hall.remove(p, how)
			})
			measure("player moves, the new room drops, "+collection+with, n, func(i int) {
				p := newPlayer(lobby, i%100, timer)
				lobby.add(p, how)
				lobby.remove(p, how)
				r := newRoom("r")
				r.add(p, how)
				p.room = r
				p.stop()
			})
		}
	}
	for _, size := range []int{100, 1000, 3000, 10000} {
		for how, collection := range collections[:3] {
			measure(fmt.Sprintf("room with %d drops, %s, timers", size, collection), 2, func(i int) {
				r := newRoom("r")
				for k := range size {
					p := newPlayer(r, k, true)
					r.add(p, how)
					p.stop()
				}
			})
		}
	}

	measure("club drops", n, func(i int) {
		c := &club{members: map[int]*member{}}
		for k := range 3 {
			c.join(k)
		}
	})
	stays := &club{members: map[int]*member{}}
	stays.join(-1)
	measure("member comes and goes", n, func(i int) {
		m := stays.join(i)
		delete(stays.members, i)
		live.Check(m.card.n == ^i && m.card.of == m, "card")
	})
	var out *member
	measure("one member outlives its club", n, func(i int) {
		c := &club{members: map[int]*member{}}
		c.join(1)
		out = c.join(2)
		c.join(3)
		delete(c.members, 2)
		c = nil
		live.Churn()
		live.Check(out.club.members[1].n == 1 && out.club.members[3].card.n == ^3, "members")
	})
	out = nil

	measure("table drops, array", n, func(i int) {
		t := new(table)
		for k := range t.chairs {
			t.sit(k)
		}
	})
	round := new(table)
	round.sit(0)
	measure("sitter comes and goes, array", n, func(i int) {
		round.sit(1 + i%3)
		round.chairs[1+i%3] = nil
	})

	for k, what := range []string{"", " with a function", " with a context", " with both"} {
		closure, ctx := k&1 != 0, k&2 != 0
		measure("hall drops, guests"+what, n, func(i int) {
			h := &hall{guests: map[int]*guest{}}
			for id := range 3 {
				if g := h.enter(id, closure, ctx); ctx {
					g.stop()
				}
			}
		})
		h := &hall{guests: map[int]*guest{}}
		h.enter(-1, closure, ctx)
		measure("guest comes and goes"+what, n, func(i int) {
			g := h.enter(i, closure, ctx)
			if ctx {
				g.stop()
			}
			if closure {
				g.leave()
			} else {
				delete(h.guests, i)
			}
		})
	}

	open := func(b *building, people int) *floor {
		f := &floor{in: b, people: map[int]*person{}, n: people}
		b.floors[len(b.floors)] = f
		for k := range people {
			p := &person{at: f, n: k}
			p.timer = time.AfterFunc(time.Hour, p.call)
			p.timer.Stop()
			f.people[k] = p
		}
		return f
	}
	measure("building drops, floors, people with timers", n, func(i int) {
		b := &building{floors: map[int]*floor{}}
		open(b, 2)
		open(b, 1)
	})
	b := &building{floors: map[int]*floor{}}
	kept := open(b, 2)
	measure("floor closes with its people", n, func(i int) {
		f := open(b, 2)
		delete(b.floors, len(b.floors)-1)
		live.Check(f.people[1].n == 1, "person")
	})
	measure("person comes and goes", n, func(i int) {
		p := &person{at: kept, n: i}
		p.timer = time.AfterFunc(time.Hour, p.call)
		kept.people[i+10] = p
		p.timer.Stop()
		delete(kept.people, i+10)
	})

	measure("author drops with books and notes", n, func(i int) {
		a := &author{name: "a"}
		a.write(2)
		a.write(0)
		a.write(20).check(a, 20)
	})
	a := &author{name: "a"}
	a.write(3)
	measure("book comes and goes with its notes", n, func(i int) {
		w := a.write(3)
		a.books[1] = nil
		a.books = a.books[:1]
		w.check(a, 3)
	})
	measure("note comes and goes", n, func(i int) {
		w := a.books[0]
		w.notes["x"] = &note{of: w, text: "x"}
		delete(w.notes, "x")
	})
	measure("book gets another author", n, func(i int) {
		w := a.write(3)
		a.books[1] = nil
		a.books = a.books[:1]
		a2 := &author{name: "b"}
		w.of = a2
		a2.books = append(a2.books, w)
		w.check(a2, 3)
	})
	if failed {
		fmt.Println("FAIL: objects stay behind")
		os.Exit(1)
	}
	fmt.Println("ok")
}

func (r *room) each(f func(p *player)) {
	for _, p := range r.byName {
		f(p)
	}
	for p := range r.set {
		f(p)
	}
	for _, p := range r.list {
		f(p)
	}
	for _, s := range r.bySeat {
		f(s.p)
	}
	for _, team := range r.teams {
		for _, p := range team {
			f(p)
		}
	}
	for _, s := range r.seats {
		f(s.p)
	}
	for range len(r.queue) {
		p := <-r.queue
		f(p)
		r.queue <- p
	}
}
