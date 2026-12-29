// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Fa_leave changes the family of an object while others use it: another goroutine sets a
// field of a neighbor, makes strong pointers from a weak one, or keeps something that was
// in the family.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"time"
	"weak"

	"progs/live"
	"progs/lk_graph"
)

// The shape of a hijacked connection: conn -> reader -> conn, conn -> buffer -> reader.

type conn struct {
	id  int
	r   *reader
	buf *buffer
}

type reader struct {
	id   int
	conn *conn
	cond *cond
}

type cond struct {
	id int
	r  *reader
}

type buffer struct {
	id   int
	src  *reader
	data []byte
}

//go:noinline
func newReader(c *conn, id int) *reader {
	r := &reader{id: id, conn: c}
	r.cond = &cond{id: id, r: r}
	return r
}

//go:noinline
func newConn(id int) (*conn, *reader, *buffer) {
	c := &conn{id: id}
	r := newReader(c, id)
	c.r = r
	b := &buffer{id: id, src: r, data: []byte{byte(id)}}
	c.buf = b
	return c, r, b
}

//go:noinline
func (r *reader) release() { r.conn = nil }

//go:noinline
func (b *buffer) reset(r *reader) { b.src = r }

func spin(n int) {
	for i := range n {
		sink.Store(int64(i))
	}
}

var sink atomic.Int64

type job struct {
	b     *buffer
	other *reader
	id, n int
}

// hijack cuts reader.conn, as the server does when the handler has returned. The new
// owner of the buffer gives it another source at the same time. The two write to
// different objects, so this is no data race.
func hijack() {
	jobs, done := make(chan job), make(chan bool)
	var ready, start atomic.Int64
	go func() {
		for j := range jobs {
			ready.Store(int64(j.id))
			for start.Load() != int64(j.id) {
			}
			spin(j.n)
			j.b.reset(j.other)
			live.Check(j.b.id == j.id && j.b.data[0] == byte(j.id) && j.b.src.id == -j.id, "buffer")
			j = job{}
			done <- true
		}
		close(done)
	}()
	for id := 1; id <= 20000; id++ {
		c, r, b := newConn(id)
		jobs <- job{b, newReader(nil, -id), id, id % 64}
		b = nil
		for ready.Load() != int64(id) {
		}
		start.Store(int64(id))
		spin(id / 64 % 64)
		r.release()
		live.Check(c.id == id && c.r == r && r.id == id && r.cond.r == r && c.buf.id == id, "conn")
		<-done
		live.Check(c.id == id && c.r.id == id && c.buf.id == id && c.buf.src.id == -id, "conn at the end")
	}
	close(jobs)
	<-done
}

// cut ends the paths of many readers and keeps something else of the family.
func cut() {
	for i := range 2000 {
		var conds [16]*cond
		var conns [16]*conn
		for j := range conds {
			c, r, _ := newConn(j)
			r.release()
			if j%2 == 0 {
				conds[j] = r.cond
			} else {
				conns[j] = c
			}
			if j%3 == 0 {
				r.conn = c
			}
			if j%5 == 0 {
				c.r = nil
			}
		}
		for j := range conds {
			if d := conds[j]; d != nil {
				live.Check(d.id == j && d.r.id == j && d.r.cond == d, "cond")
			}
			if c := conns[j]; c != nil {
				live.Check(c.id == j && c.buf.id == j && c.buf.src.id == j && c.buf.src.cond.id == j, "conn of the array")
			}
		}
		live.Check(i >= 0, "round")
	}
}

type item struct {
	id   int
	next *item
}

//go:noinline
func newItem(id int, next *item) *item { return &item{id: id, next: next} }

// weakPointers makes strong pointers from a weak one while the object changes its family.
// The program has the object all the time, so the weak pointer must never be nil.
func weakPointers() {
	var current atomic.Pointer[weak.Pointer[item]]
	var stop atomic.Bool
	var wrong, seen atomic.Int64
	done := make(chan bool)
	go func() {
		for !stop.Load() {
			w := current.Load()
			if w == nil {
				continue
			}
			p := w.Value()
			if p == nil && current.Load() == w {
				wrong.Add(1)
			}
			if p != nil {
				seen.Store(int64(p.id))
			}
		}
		done <- true
	}()
	for id := 1; id <= 30000; id++ {
		m := newItem(id, nil)
		w := weak.Make(m)
		current.Store(&w)
		for seen.Load() != int64(id) {
		}
		m.next = newItem(-id, m)
		live.Check(w.Value() == m, "weak pointer")
		current.Store(nil)
		m.next = nil
		runtime.KeepAlive(m)
	}
	stop.Store(true)
	<-done
	live.Check(wrong.Load() == 0, "weak pointer to a live object")
}

func main() {
	for _, test := range []struct {
		name string
		f    func()
	}{{"hijack", hijack}, {"cut", cut}, {"weak pointers", weakPointers}} {
		before := lk_graph.Live()
		test.f()
		time.Sleep(200 * time.Millisecond)
		left := lk_graph.Live() - before
		fmt.Printf("%s: %d objects left\n", test.name, left)
		if left > 200 {
			fmt.Println("FAIL")
			os.Exit(1)
		}
	}
}
