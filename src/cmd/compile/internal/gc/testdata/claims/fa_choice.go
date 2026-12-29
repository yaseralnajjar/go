// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Cycles for which the runtime must choose between the paths of an object, or that only
// some of them close.
package main

import (
	"fmt"

	"progs/live"
)

type part interface{ name() string }

// A label is in no cycle.
type label struct{ s string }

func (l *label) name() string { return l.s }

// An owner can be in a cycle because of its function.
type owner struct {
	s     string
	f     *frame
	done  func()
	parts map[string]part
	list  []part
}

func (o *owner) name() string { return o.s }

// A frame has more paths than can count at the same time.
type frame struct {
	a, b, c, d, e, f part
}

func (f *frame) name() string { return "frame" }

func newLabel(i int) *label { return &label{fmt.Sprint("label", i)} }

func manyFields(i int) {
	o := &owner{s: "owner"}
	f := &frame{a: newLabel(1), b: newLabel(2), c: newLabel(3), d: newLabel(4), e: newLabel(5)}
	f.f = o
	o.f = f
	live.Check(o.f.f.name() == "owner" && o.f.e.name() == "label5", "many fields")
}

// others has fields that lead to other owners, which live on, before the one in the cycle.
func others(i int) {
	var list [5]*owner
	for k := range list {
		list[k] = &owner{s: fmt.Sprint("other", k)}
	}
	o := &owner{s: "owner"}
	f := &frame{list[0], list[1], list[2], list[3], list[4], nil}
	o.f = f
	f.f = o
	f.a, f.b, f.c, f.d = nil, nil, nil, nil
	f.b = o
	o = nil
	live.Churn()
	live.Check(f.b.name() == "owner" && f.e.name() == "other4" && list[3].name() == "other3", "others")
}

// moving changes which field closes the cycle.
func moving(i int) {
	o := &owner{s: "owner"}
	f := new(frame)
	o.f = f
	fields := []*part{&f.a, &f.b, &f.c, &f.d, &f.e, &f.f}
	for k := range 2*len(fields) + i%len(fields) {
		*fields[k%len(fields)] = o
		*fields[(k+3)%len(fields)] = newLabel(k)
		*fields[(k+5)%len(fields)] = nil
	}
	f = nil
	live.Churn()
	live.Check(o.f.name() == "frame", "moving")
}

// A handler refers to the owner that has it in a map or slice.
type handler struct {
	o *owner
	n int
}

func (h *handler) name() string { return fmt.Sprint(h.o.s, h.n) }

type config struct{ o *owner }

func (c config) name() string { return c.o.s }

func registry(i int) {
	o := &owner{s: "owner", parts: map[string]part{}}
	if i%3 == 0 {
		o.parts = make(map[string]part, i%50)
	}
	for k := range 1 + i%40 {
		o.parts[fmt.Sprint(k)] = &handler{o, k}
	}
	o.parts["config"] = config{o}
	live.Check(o.parts["0"].name() == "owner0" && o.parts["config"].name() == "owner", "registry")
}

// A subject has nothing but a slice that leads to its observers.
type subject struct {
	observers []observer
	n         int
}

type observer interface{ changed(n int) }

type counter struct {
	s   *subject
	sum int
}

func (c *counter) changed(n int) { c.sum += n * len(c.s.observers) }

func observers(i int) {
	s := new(subject)
	c := &counter{s: s}
	s.observers = append(s.observers, c, &counter{s: s})
	for range i % 9 {
		s.observers = append(s.observers, &counter{s: s})
	}
	s.n++
	for _, o := range s.observers {
		o.changed(s.n)
	}
	live.Check(c.sum == 2+i%9, "observers")
}

// A named one is a structure with an interface, in a slice.
type named struct {
	name string
	part part
}

type table struct{ entries []named }

type entry struct{ t *table }

func (e *entry) name() string { return fmt.Sprint(len(e.t.entries)) }

func entries(i int) {
	t := new(table)
	for k := range 1 + i%5 {
		t.entries = append(t.entries, named{fmt.Sprint(k), &entry{t}})
	}
	live.Check(t.entries[0].part.name() == fmt.Sprint(1+i%5), "entries")
}

// A transport and its pool refer to each other, and are a part of an owner.
type transport struct {
	conf part
	pool *pool
}

type pool struct{ t *transport }

func (t *transport) name() string { return t.pool.t.conf.name() }

type client struct {
	owner
	t *transport
}

type clientConfig struct{ c *client }

func (c clientConfig) name() string { return c.c.s }

type tripper struct{ t *transport }

func (t tripper) name() string { return t.t.name() }

func ringBesideRing(i int) {
	c := &client{owner: owner{s: "client", parts: map[string]part{}}}
	p := new(pool)
	c.t = &transport{conf: clientConfig{c}, pool: p}
	p.t = c.t
	c.parts["https"] = tripper{c.t}
	t := c.t
	c = nil
	live.Churn()
	live.Check(t.name() == "client", "ring beside ring")
}

// These are like the objects for a request with a body that comes in chunks. The one with
// the chunks is between two members of the family, but nothing refers back to it.
type request struct {
	body part
	conn *conn
}

type body struct {
	src   part
	req   any
	r     *buffered
	onEnd func()
}

type chunked struct {
	r *buffered
	n int
}

type buffered struct {
	buf [8]byte
	in  part
}

type conn struct {
	s    string
	cond *cond
	err  error
}

type cond struct {
	l part
	n int
}

func (b *body) name() string     { return "body " + b.src.name() }
func (c *chunked) name() string  { return "chunked " + c.r.name() }
func (b *buffered) name() string { return "buffered " + b.in.name() }
func (c *conn) name() string     { return c.s }

func wrapped(i int) {
	c := &conn{s: "conn"}
	c.cond = &cond{l: c}
	r := &buffered{in: c}
	req := &request{}
	b := &body{src: &chunked{r: r}, req: req, r: r}
	req.body = b
	ended := c
	b.onEnd = func() { ended.cond.n++ }
	c, r = nil, nil
	live.Churn()
	req.body.(*body).onEnd()
	live.Check(b.name() == "body chunked buffered conn", "wrapped")
}

// A sticky one refers to a field of the connection, not to its start.
type sticky struct {
	err *error
	n   int
}

func (s sticky) name() string { return fmt.Sprint(*s.err) }

type sender struct {
	w    *buffered
	done func()
	err  error
}

func partOf(i int) {
	c := &sender{err: fmt.Errorf("error %d", i)}
	c.w = &buffered{in: sticky{&c.err, i}}
	w := c.w
	c = nil
	live.Churn()
	live.Check(w.in.name() == fmt.Sprint("error ", i), "part")
}

// Peers only know each other by interfaces.
type left struct{ r interface{ right() string } }

type right struct{ l interface{ left() string } }

func (l *left) left() string   { return "left" }
func (r *right) right() string { return "right" }

func peers(i int) {
	l := &left{}
	r := &right{l: l}
	l.r = r
	live.Check(l.r.right() == "right" && r.l.left() == "left", "peers")
}

// A chain of peers is a ring with an owner, which they find only when they are a ring of
// their own already.
type link struct {
	next, side part
	n          int
}

func (l *link) name() string { return fmt.Sprint("link", l.n) }

func peersOfOwner(i int) {
	links := make([]*link, 3+i%4)
	for k := range links {
		links[k] = &link{n: k}
		if k > 0 {
			links[k].next = links[k-1]
		}
	}
	links[0].next = links[len(links)-1]
	o := &owner{s: "owner", parts: map[string]part{"link": links[i%len(links)]}}
	links[(i/4)%len(links)].side = o
	if i%2 == 0 {
		links[0].next = nil // now o is in the only ring, if at all
	}
	live.Check(o.parts["link"].name() == links[i%len(links)].name(), "peers of an owner")
}

func main() {
	live.Main("many fields", manyFields)
	live.Main("others", others)
	live.Main("moving", moving)
	live.Main("registry", registry)
	live.Main("observers", observers)
	live.Main("entries", entries)
	live.Main("ring beside ring", ringBesideRing)
	live.Main("wrapped", wrapped)
	live.Main("part", partOf)
	live.Main("peers", peers)
	live.Main("peers of an owner", peersOfOwner)
}
