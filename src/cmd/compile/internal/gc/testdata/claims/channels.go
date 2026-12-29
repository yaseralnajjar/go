// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Channels checks goroutines, channels and select.
package main

import (
	"sync"

	"progs/live"
)

type item struct {
	v    int
	name string
	next *item
}

type message struct {
	p    *item
	text []byte
	done chan struct{}
}

//go:noinline
func newItem(v int) *item { return &item{v: v, name: string([]byte{'a', byte('a' + v%26)})} }

// pipe moves items through goroutines and channels without and with a buffer.
func pipe(n int) (sum int) {
	in, out := make(chan *item), make(chan *item, 4)
	go func() {
		defer close(in)
		for i := range n {
			in <- newItem(i)
		}
	}()
	for range 2 {
		go func() {
			for p := range in {
				out <- &item{v: p.v * 2, next: p}
			}
			out <- nil
		}()
	}
	for end := 0; end < 2; {
		p := <-out
		if p == nil {
			end++
			continue
		}
		if p.v%8 == 0 {
			live.Churn()
		}
		live.Check(p.next.v*2 == p.v && len(p.next.name) == 2, "item from a channel")
		sum += p.v
	}
	return sum
}

// ask sends structs, which a receiver may get directly from the frame of the
// sender.
func ask(n int) (sum int) {
	c := make(chan message)
	var wg sync.WaitGroup
	wg.Go(func() {
		for m := range c {
			sum += m.p.v + len(m.text)
			close(m.done)
		}
	})
	for i := range n {
		m := message{newItem(i), make([]byte, i), make(chan struct{})}
		c <- m
		<-m.done
	}
	close(c)
	wg.Wait()
	return sum
}

// choose uses select with both directions and with a channel that is nil.
func choose(n int) (sum int) {
	a, b, stop := make(chan *item, 1), make(chan message), make(chan struct{})
	var none chan *item
	go func() {
		for i := range n {
			if i%2 == 0 {
				a <- newItem(i)
			} else {
				b <- message{p: newItem(i)}
			}
		}
		close(stop)
	}()
	for {
		select {
		case p := <-a:
			sum += p.v
		case m := <-b:
			sum += m.p.v
		case none <- newItem(1):
			live.Check(false, "send to a nil channel")
		case <-stop:
			select {
			case p, ok := <-a:
				live.Check(ok, "last item")
				sum += p.v
			default:
			}
			return sum
		}
	}
}

func round(i int) {
	n := 10 + i%5
	live.Check(pipe(n) == n*(n-1), "pipe")
	live.Check(ask(n) == n*(n-1), "ask")
	live.Check(choose(n) == n*(n-1)/2, "choose")

	// Items that nobody receives.
	c := make(chan *item, 8)
	for j := range 5 {
		c <- newItem(j)
	}
	live.Churn()
	live.Check((<-c).v == 0, "first of the waiting items")
	close(c)
	p, ok := <-c
	live.Check(ok && p.v == 1 && len(c) == 3, "item in a closed channel")

	d := make(chan any, 1)
	d <- newItem(i)
	select {
	case d <- newItem(1):
		live.Check(false, "send to a full channel")
	default:
	}
	live.Churn()
	live.Check((<-d).(*item).v == i, "interface in a channel")

	// The argument of a goroutine ends with it.
	var wg sync.WaitGroup
	var mu sync.Mutex
	shared := []*item{}
	for j := range 4 {
		wg.Add(1)
		go func(p *item) {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			shared = append(shared, p, newItem(p.v))
		}(newItem(j))
	}
	wg.Wait()
	live.Churn()
	sum := 0
	for _, p := range shared {
		sum += p.v
	}
	live.Check(sum == 12, "items of several goroutines")
}

func main() { live.Main("channels", round) }
