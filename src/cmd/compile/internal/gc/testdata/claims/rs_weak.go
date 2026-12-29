// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_weak has weak pointers to the parts of a session, as a cache has them. The session ends
// while its server gets another job. A strong pointer from a weak one must lead to a session
// that is complete.
package main

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname
	"weak"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type engine struct {
	last *server
	name string
}

type server struct {
	eng *engine
	job *job
	hot *conn
}

type job struct {
	s *server
	n int
}

type conn struct {
	srv    *server
	expire func()
	list   *part
	n      int
}

type part struct {
	c     *conn
	next  *part
	id    int
	check int
}

func (c *conn) end() { c.n++ }

//go:noinline
func (s *server) start(j *job) { s.job = j }

//go:noinline
func (s *server) move(e *engine) { s.eng = e }

func newPart(c *conn, next *part, id int) *part {
	return &part{c: c, next: next, id: id, check: ^id}
}

//go:noinline
func newConn(s *server, n int, cache []weak.Pointer[part]) *conn {
	c := &conn{srv: s}
	c.expire = c.end
	for i := range n {
		c.list = newPart(c, c.list, i)
		cache[i] = weak.Make(c.list)
	}
	return c
}

func main() {
	time.AfterFunc(3*time.Minute, func() { panic("hangs") })
	// The server moves from one engine to the other one, so it and all its sessions change
	// their family, also when one of them has just ended.
	var engines [2]*engine
	for i := range engines {
		engines[i] = &engine{name: "engine"}
	}
	s := &server{eng: engines[0]}
	engines[0].last, engines[1].last = s, s
	const n = 3000
	var stop atomic.Bool
	var jobs, found, again, wrong atomic.Int64
	done := make(chan bool)
	go func() {
		for !stop.Load() {
			s.start(&job{n: 1})
			s.start(nil)
			if n := jobs.Add(1); n%8 == 0 {
				s.move(engines[n/8%2])
				time.Sleep(20 * time.Microsecond)
			}
		}
		done <- true
	}()

	type cache [n]weak.Pointer[part]
	caches := make(chan *cache, 1)
	go func() {
		for c := range caches {
			dead := false
			for round := range 20 {
				for i := len(c) - 1; i >= 0; i-- {
					p := c[i].Value()
					if p == nil {
						dead = true
						continue
					}
					found.Add(1)
					if dead {
						again.Add(1)
					}
					// All that p leads to must be there.
					want := i
					for q := p; q != nil && want > i-20; q = q.next {
						if q.id != want || q.check != ^want || q.c == nil || q.c.srv != s {
							if wrong.Add(1) <= 5 {
								fmt.Printf("round %d: part %d has id %d, check %d; reached from part %d\n", round, want, q.id, q.check, i)
							}
							break
						}
						want--
					}
				}
			}
		}
		done <- true
	}()

	start := time.Now()
	rounds := 0
	for ; time.Since(start) < 20*time.Second && wrong.Load() < 20; rounds++ {
		w := new(cache)
		c := newConn(s, n, w[:])
		caches <- w
		for range rounds % 50 * 20 { // so that it ends at different times
			c.n++
		}
	}
	stop.Store(true)
	<-done
	close(caches)
	<-done
	_, fault := check()
	fmt.Printf("%d rounds, %d jobs, %d strong pointers, %d after a dead one, %d wrong; check: %q\n",
		rounds, jobs.Load(), found.Load(), again.Load(), wrong.Load(), fault)
	if wrong.Load() != 0 || fault != "" {
		os.Exit(1)
	}
	fmt.Println("ok")
}
