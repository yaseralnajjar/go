// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_parents has parents with collections of children that are also in the families of others,
// and connections between a server and something younger. Most shapes come with a control that
// differs in one thing only. It checks that nothing stays behind but in the shapes that are known.
package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

//go:linkname stats runtime.ownfamilystats
func stats() (joined, refused, linked, partly, left, sealed, kept int64)

// A tree of sessions. With more than 64, its family cannot become a spoke.
type sess struct {
	up      *sess
	kids    []*sess
	onClose func()
}

func (s *sess) close() {
	if s.onClose != nil {
		s.onClose()
	}
}

type session interface{ close() }

//go:noinline
func newSessions(n int) *sess {
	root := new(sess)
	for range n {
		root.kids = append(root.kids, &sess{up: root})
	}
	return root
}

// 1. A child without dependents gets a path to a member of a large family.
type club struct{ guests map[*guest]bool }

type guest struct {
	club *club
	s    session
}

func (g *guest) leave() { delete(g.club.guests, g) }

//go:noinline
func newClub() *club { return &club{guests: map[*guest]bool{}} }

//go:noinline
func newGuest(c *club, s session) *guest {
	g := &guest{club: c, s: s}
	c.guests[g] = true
	return g
}

// The club, its guests and the sessions are dropped together.
//
//go:noinline
func clubEnds(n int) {
	c := newClub()
	root := newSessions(n)
	for i := range 3 {
		newGuest(c, root.kids[i])
	}
}

// The club and the sessions stay, a guest comes and leaves.
//
//go:noinline
func guestLeaves(c *club, root *sess) {
	s := &sess{up: root}
	root.kids = append(root.kids, s)
	g := newGuest(c, s)
	s.onClose = g.leave
	s.close()
	root.kids[len(root.kids)-1] = nil
	root.kids = root.kids[:len(root.kids)-1]
}

// 2. A room is dropped with its players, one of which has grown: a session has a function of it.
type room struct{ players map[*player]bool }

type player struct {
	room  *room
	timer *time.Timer
	hp    int
}

func (p *player) leave() { delete(p.room.players, p) }

//go:noinline
func newRoom() *room { return &room{players: map[*player]bool{}} }

//go:noinline
func newPlayer(r *room) *player {
	p := &player{room: r}
	r.players[p] = true
	return p
}

//go:noinline
func roomEnds(n int) {
	r := newRoom()
	root := newSessions(n)
	for i := range 3 {
		root.kids[i].onClose = newPlayer(r).leave
	}
}

// 3. The same types with and without a type parameter.
type vec struct{ x, y int }

type gRoom[T any] struct{ players map[int]*gPlayer[T] }

type gPlayer[T any] struct {
	room *gRoom[T]
	pos  *vec
	v    T
}

//go:noinline
func genericRoom[T any](v T) {
	r := &gRoom[T]{players: map[int]*gPlayer[T]{}}
	for i := range 3 {
		r.players[i] = &gPlayer[T]{room: r, pos: &vec{i, i}, v: v}
	}
}

type cRoom struct{ players map[int]*cPlayer }

type cPlayer struct {
	room *cRoom
	pos  *vec
	v    int
}

//go:noinline
func concreteRoom(v int) {
	r := &cRoom{players: map[int]*cPlayer{}}
	for i := range 3 {
		r.players[i] = &cPlayer{room: r, pos: &vec{i, i}, v: v}
	}
}

// 4. A connection x has a path to its server and one to its younger transport, and a handler h
// that refers to it. If the handler also has the server, the ring of x and h is torn (nearer).
type part interface{ m() }

type owner struct {
	f func()
	n int
}

type link struct {
	n    [2]int
	a, b part
	f    func()
}

type conn struct {
	srv, tls part
	n        [3]int
	h        part
	f        func()
}

type handler struct {
	n    [5]int
	srv  part
	conn part
	f    func()
}

func (*owner) m()   {}
func (*link) m()    {}
func (*conn) m()    {}
func (*handler) m() {}

//go:noinline
func newOwner() *owner { return new(owner) }

//go:noinline
func newLink(a, b part) *link { return &link{a: a, b: b} }

//go:noinline
func newConn(srv, tls part) *conn { return &conn{srv: srv, tls: tls} }

//go:noinline
func newHandler(srv, c part) *handler { return &handler{srv: srv, conn: c} }

//go:noinline
func torn(both bool) {
	top := newOwner()
	srv := newOwner()
	z1 := newLink(srv, top) // makes the family of srv a spoke of that of top
	tls := newOwner()
	z2 := newLink(tls, top)
	c := newConn(srv, tls)
	var h *handler
	if both {
		h = newHandler(srv, c)
	} else {
		h = newHandler(nil, c)
	}
	c.h = h
	runtime.KeepAlive(z1)
	runtime.KeepAlive(z2)
}

// 5. The same with a server that has a map with its connections, which are still there when it
// is dropped. The connection comes into the map before or after its handler is there.
type server struct {
	owner
	conns map[*conn]bool
}

//go:noinline
func newServer() *server { return &server{conns: map[*conn]bool{}} }

//go:noinline
func registered(late bool) {
	top := newOwner()
	srv := newServer()
	z1 := newLink(srv, top)
	tls := newOwner()
	z2 := newLink(tls, top)
	c := newConn(srv, tls)
	if !late {
		srv.conns[c] = true
	}
	c.h = newHandler(nil, c)
	if late {
		srv.conns[c] = true
	}
	runtime.KeepAlive(z1)
	runtime.KeepAlive(z2)
}

func main() {
	time.AfterFunc(50*time.Second, func() { panic("hangs") })
	settle := func() int64 {
		live.Churn()
		time.Sleep(10 * time.Millisecond)
		return lk_graph.Live()
	}
	const n = 40
	failed := false
	try := func(name string, f func()) {
		for range 10 {
			f()
		}
		before := settle()
		_, _, linked, partly, _, _, _ := stats()
		for range n {
			f()
		}
		_, _, linked2, partly2, _, _, _ := stats()
		left := settle() - before
		_, fault := check()
		switch known := strings.HasPrefix(name, "1b") || strings.HasPrefix(name, "5"); {
		case fault != "":
			fault = "   FAIL: " + fault
			failed = true
		case left >= n/2 && known:
			fault = "   known"
		case left >= n/2:
			fault = "   FAIL"
			failed = true
		}
		fmt.Printf("%7.2f objects left, %6.2f linked, %6.2f partly for each round: %s%s\n",
			float64(left)/n, float64(linked2-linked)/n, float64(partly2-partly)/n, name, fault)
	}

	try("1a club and guests end, 10 sessions (control)", func() { clubEnds(10) })
	try("1a club and guests end, 100 sessions", func() { clubEnds(100) })
	for _, size := range []int{10, 100} {
		c := newClub()
		root := newSessions(size)
		try(fmt.Sprintf("1b a guest leaves, %d sessions", size), func() { guestLeaves(c, root) })
		runtime.KeepAlive(c)
		runtime.KeepAlive(root)
	}
	try("2 room and players end, 10 sessions (control)", func() { roomEnds(10) })
	try("2 room and players end, 100 sessions", func() { roomEnds(100) })
	try("3 room without a type parameter (control)", func() { concreteRoom(1) })
	try("3 room with a type parameter", func() { genericRoom(1) })
	try("4 handler has the connection (control)", func() { torn(false) })
	try("4 handler has the connection and the server", func() { torn(true) })
	try("5 server with a map of connections, first the map", func() { registered(false) })
	try("5 server with a map of connections, first the ring", func() { registered(true) })
	if failed {
		os.Exit(1)
	}
	fmt.Println("ok")
}
