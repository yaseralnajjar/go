// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_model changes random graphs of servers, connections, requests and nodes of trees, with
// timers, functions, contexts and weak pointers, from several goroutines. All that can be
// reached must have its contents, and the counts must agree with the slots.
package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname
	"weak"

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type obj interface {
	ok() bool
	follow(k int) obj
	set(k int, a, b obj)
}

type stamp struct{ id, inv int }

var ids, fired, strong atomic.Int64

func newStamp() stamp {
	id := int(ids.Add(1))
	return stamp{id, ^id}
}

func (s *stamp) ok() bool { return s.inv == ^s.id }

type server struct {
	stamp
	last  *conn
	conns map[*conn]bool
	hook  func() obj
	conf  any
}

type conn struct {
	stamp
	srv  *server
	cur  *request
	idle *time.Timer
	end  func() obj
	ctx  any
	prev *conn
	next *conn
}

type request struct {
	stamp
	c    *conn
	body obj
	ctx  context.Context
	resp *response
	at   atomic.Pointer[node]
	kids []obj
}

type response struct {
	stamp
	c   *conn
	r   *request
	w   obj
	t   *time.Timer
	err *int
	n   int
}

type node struct {
	stamp
	left, right, up *node
	r               *request
	val             any
}

type key struct{}

func (x *server) follow(k int) obj {
	switch k % 4 {
	case 0:
		if x.last != nil {
			return x.last
		}
	case 1:
		for c := range x.conns {
			return c
		}
	case 2:
		if x.hook != nil {
			return x.hook()
		}
	case 3:
		o, _ := x.conf.(obj)
		return o
	}
	return nil
}

func (x *conn) follow(k int) obj {
	switch k % 6 {
	case 0:
		if x.srv != nil {
			return x.srv
		}
	case 1:
		if x.cur != nil {
			return x.cur
		}
	case 2:
		if x.end != nil {
			return x.end()
		}
	case 3:
		o, _ := x.ctx.(obj)
		return o
	case 4:
		if x.prev != nil {
			return x.prev
		}
	case 5:
		if x.next != nil {
			return x.next
		}
	}
	return nil
}

func (x *request) follow(k int) obj {
	switch k % 6 {
	case 0:
		if x.c != nil {
			return x.c
		}
	case 1:
		return x.body
	case 2:
		if x.ctx != nil {
			o, _ := x.ctx.Value(key{}).(obj)
			return o
		}
	case 3:
		if x.resp != nil {
			return x.resp
		}
	case 4:
		if n := x.at.Load(); n != nil {
			return n
		}
	case 5:
		if len(x.kids) > 0 {
			return x.kids[k%len(x.kids)]
		}
	}
	return nil
}

func (x *response) follow(k int) obj {
	switch k % 3 {
	case 0:
		if x.c != nil {
			return x.c
		}
	case 1:
		if x.r != nil {
			return x.r
		}
	case 2:
		return x.w
	}
	return nil
}

func (x *node) follow(k int) obj {
	var n *node
	switch k % 5 {
	case 0:
		n = x.left
	case 1:
		n = x.right
	case 2:
		n = x.up
	case 3:
		if x.r != nil {
			return x.r
		}
	case 4:
		o, _ := x.val.(obj)
		return o
	}
	if n != nil {
		return n
	}
	return nil
}

func (x *server) set(k int, a, b obj) {
	switch c, _ := a.(*conn); k % 6 {
	case 0:
		x.last = c
	case 1, 2:
		if c != nil {
			if x.conns == nil {
				x.conns = map[*conn]bool{}
			}
			x.conns[c] = true
			c.srv = x
		}
	case 3:
		delete(x.conns, c)
	case 4:
		x.hook = func() obj { return b }
	case 5:
		x.conf = a
	}
}

func (x *conn) set(k int, a, b obj) {
	switch k % 14 {
	case 0, 1:
		x.srv, _ = a.(*server)
	case 2, 3:
		x.cur, _ = a.(*request)
	case 4, 5:
		x.end = x.self
	case 6:
		x.end = func() obj { return a }
	case 7:
		x.ctx = a
	case 8, 9:
		if c, _ := a.(*conn); c != nil && c != x {
			x.next, c.prev = c, x
		}
	case 10, 11:
		x.newTimer(k)
	case 12:
		if x.idle != nil {
			x.idle.Reset(time.Duration(k) * time.Microsecond)
		}
	case 13:
		if x.idle != nil && x.idle.Stop() {
			x.idle = nil
		}
	}
	if k%97 == 0 {
		srv, stamp := x.srv, x.stamp
		x.stop()
		*x = conn{stamp: stamp, srv: srv}
	}
}

func (x *conn) self() obj { return x }

// Timers call their functions without the lock of the graph.
func (x *conn) newTimer(k int) {
	x.stop()
	x.idle = time.AfterFunc(time.Duration(k%5)*20*time.Microsecond, x.expire)
}

func (x *conn) stop() {
	if x.idle != nil {
		x.idle.Stop()
	}
}

func (x *conn) expire() {
	live.Check(x.ok(), "conn of a timer")
	fired.Add(1)
}

func (x *request) set(k int, a, b obj) {
	switch k % 11 {
	case 0, 1:
		x.c, _ = a.(*conn)
	case 2:
		x.body = a
	case 3, 4:
		x.ctx = context.WithValue(context.Background(), key{}, a)
	case 5:
		x.ctx = context.WithValue(context.Background(), key{}, x)
	case 6:
		x.resp = &response{stamp: newStamp(), c: x.c, r: x}
		x.resp.err = &x.resp.n
	case 7:
		n, _ := a.(*node)
		x.at.Store(n)
	case 8:
		x.kids = append(x.kids, a, b)
	case 9:
		x.kids = nil
	case 10:
		if x.resp != nil {
			x.resp.w = &response{stamp: newStamp(), w: x.resp, r: x}
		}
	}
	if k%97 == 0 {
		y := &request{stamp: newStamp(), c: x.c, body: x.body, ctx: x.ctx, resp: x.resp}
		if x.resp != nil {
			x.resp.r = y
		}
	}
}

func (x *response) set(k int, a, b obj) {
	switch k % 7 {
	case 0:
		x.c, _ = a.(*conn)
	case 1:
		x.r, _ = a.(*request)
	case 2, 3:
		x.w = a
	case 4:
		if y, _ := a.(*response); y != nil {
			x.err = &y.n
		}
	case 5:
		if x.t == nil {
			x.t = time.AfterFunc(time.Duration(k%7)*10*time.Microsecond, x.flush)
		} else {
			x.t.Reset(time.Duration(k%3) * time.Microsecond)
		}
	case 6:
		if x.t != nil {
			x.t.Stop()
		}
		x.t = nil
	}
}

func (x *response) flush() {
	live.Check(x.ok(), "response of a timer")
	fired.Add(1)
}

func (x *node) set(k int, a, b obj) {
	n, _ := a.(*node)
	switch k % 9 {
	case 0, 1:
		x.left = n
		if n != nil {
			n.up = x
		}
	case 2, 3:
		x.right = n
		if n != nil {
			n.up = x
		}
	case 4: // rotate
		if r := x.right; r != nil && r != x {
			x.right = r.left
			if x.right != nil {
				x.right.up = x
			}
			r.left, r.up, x.up = x, x.up, r
		}
	case 5:
		x.up = n
	case 6:
		x.r, _ = a.(*request)
	case 7:
		x.val = a
	case 8: // exchange subtrees
		if n != nil {
			x.left, n.left = n.left, x.left
			if x.left != nil {
				x.left.up = x
			}
			if n.left != nil {
				n.left.up = n
			}
		}
	}
}

type world struct {
	mu    sync.Mutex
	roots [10]obj
	weaks [16]func() obj
}

func weakly[T any, P interface {
	*T
	obj
}](x P) func() obj {
	w := weak.Make((*T)(x))
	return func() obj {
		if p := w.Value(); p != nil {
			return P(p)
		}
		return nil
	}
}

func (w *world) pick(r *rand.Rand) obj {
	x := w.roots[r.IntN(len(w.roots))]
	for range r.IntN(5) {
		if x == nil {
			return nil
		}
		y := x.follow(r.IntN(60))
		if y == nil {
			break
		}
		x = y
	}
	return x
}

func (w *world) create(r *rand.Rand) obj {
	a := w.pick(r)
	switch r.IntN(7) {
	case 0:
		return &server{stamp: newStamp(), conf: a}
	case 1, 2:
		s, _ := a.(*server)
		c := &conn{stamp: newStamp(), srv: s}
		if s != nil {
			s.last = c
		}
		return c
	case 3, 4:
		c, _ := a.(*conn)
		q := &request{stamp: newStamp(), c: c}
		if c != nil {
			c.cur = q
		}
		return q
	default:
		n := &node{stamp: newStamp()}
		switch a := a.(type) {
		case *request:
			n.r = a
			a.at.Store(n)
		case *node:
			n.up = a
			if a.left == nil {
				a.left = n
			}
		}
		return n
	}
}

func (w *world) step(r *rand.Rand) obj {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch k := r.IntN(24); {
	case k < 6:
		x := w.create(r)
		w.roots[r.IntN(len(w.roots))] = x
		if k == 0 {
			var f func() obj
			switch x := x.(type) {
			case *server:
				f = weakly(x)
			case *conn:
				f = weakly(x)
			case *request:
				f = weakly(x)
			case *node:
				f = weakly(x)
			}
			w.weaks[r.IntN(len(w.weaks))] = f
		}
		return x
	case k < 20:
		if x := w.pick(r); x != nil {
			x.set(r.IntN(100000), w.pick(r), w.pick(r))
			return x
		}
	case k < 22:
		w.roots[r.IntN(len(w.roots))] = nil
	default:
		if f := w.weaks[r.IntN(len(w.weaks))]; f != nil {
			if x := f(); x != nil {
				strong.Add(1)
				walk(x, map[obj]bool{}, 60)
				return x
			}
		}
	}
	return w.pick(r)
}

func walk(x obj, seen map[obj]bool, limit int) {
	if x == nil || seen[x] || len(seen) >= limit {
		return
	}
	live.Check(x.ok(), "object")
	seen[x] = true
	for k := range 12 {
		walk(x.follow(k), seen, limit)
	}
}

func model(seed uint64, workers, steps int) (members int) {
	worlds := make([]world, workers+1)
	var wg sync.WaitGroup
	for id := range workers {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(id), seed))
			var held [8]obj
			for i := range steps {
				w := &worlds[r.IntN(len(worlds))]
				held[i%len(held)] = w.step(r)
				if x := held[r.IntN(len(held))]; x != nil {
					live.Check(x.ok(), "object without the lock")
				}
				if i%300 == 0 {
					w.mu.Lock()
					for _, x := range w.roots {
						walk(x, map[obj]bool{}, 300)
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
				if i%400 == 0 {
					w.mu.Lock()
					clear(w.roots[:])
					w.mu.Unlock()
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
	time.AfterFunc(8*time.Minute, func() { panic("hangs") })
	start := time.Now()
	seed := uint64(start.UnixNano())
	for round := uint64(0); time.Since(start) < 40*time.Second; round++ {
		runtime.GOMAXPROCS(1 + int(round%4))
		before, _ := check()
		n := model(seed+round, 1+int(round%4), 12000)
		after, _ := check()
		fmt.Printf("seed %d: up to %d members, %d stay; %d calls of timers, %d strong pointers\n", seed+round, n, after-before, fired.Load(), strong.Load())
	}
	fmt.Println("ok")
}
