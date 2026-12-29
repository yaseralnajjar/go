// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_ftimer has objects with a timer whose function has the object, as an idle connection
// and a writer that flushes later have. It checks the counts, and that no kind leaves
// objects.
package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

// A conn closes itself if nobody uses it for some time.
type conn struct {
	idle *time.Timer
	done chan bool
	n    int
}

func (c *conn) expire() { c.n++; c.done <- true }

//go:noinline
func newConn(d time.Duration) *conn {
	c := &conn{done: make(chan bool, 1)}
	c.idle = time.AfterFunc(d, c.expire)
	return c
}

// A bare has no timer itself, so there is no ring.
type bare struct{ n int }

func (b *bare) expire() { b.n++ }

func measure(name string, n int, f func()) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(30 * time.Millisecond)
		return lk_graph.Live()
	}
	for range 20 {
		f()
	}
	before := settle()
	for range n {
		f()
	}
	left := settle() - before
	fmt.Printf("%-40s %6.2f objects for each round\n", name, float64(left)/float64(n))
	live.Check(left < int64(n)/2, name+": objects stay behind")
	if _, fault := check(); fault != "" {
		fmt.Printf("FAIL: %s: %s\n", name, fault)
		os.Exit(1)
	}
}

func main() {
	time.AfterFunc(time.Minute, func() { panic("hangs") })
	const n = 2000

	measure("no ring, stopped", n, func() {
		b := new(bare)
		live.Check(time.AfterFunc(time.Hour, b.expire).Stop(), "Stop")
	})
	measure("ring, stopped", n, func() {
		c := newConn(time.Hour)
		live.Check(c.idle.Stop() && c.n == 0, "Stop")
	})
	measure("ring, stopped, and cut by the program", n, func() {
		c := newConn(time.Hour)
		live.Check(c.idle.Stop() && c.n == 0, "Stop")
		c.idle = nil
	})
	measure("ring, expired", n, func() {
		c := newConn(time.Microsecond)
		<-c.done
		live.Check(c.n == 1, "expire")
	})
	measure("ring, stopped and started again", n, func() {
		c := newConn(time.Hour)
		c.idle.Stop()
		c.idle.Reset(time.Microsecond)
		<-c.done
		live.Check(c.n == 1, "expire")
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "text")
	}))
	for _, d := range []time.Duration{0, time.Hour} {
		client := &http.Client{Transport: &http.Transport{IdleConnTimeout: d}}
		measure(fmt.Sprint("connection, IdleConnTimeout ", d), 100, func() {
			resp, err := client.Get(server.URL)
			live.Check(err == nil, "Get")
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			live.Check(err == nil && string(b) == "text", "text")
			client.CloseIdleConnections()
		})
	}
	server.Close()
	fmt.Println("ok")
}
