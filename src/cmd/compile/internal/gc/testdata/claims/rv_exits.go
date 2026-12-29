// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_exits recovers from panics and ends goroutines in the middle of deferred
// calls. No frame lies between the panic and the function that recovers.
package main

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"progs/live"
)

type item struct {
	v    int
	next *item
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func text(v int) string { return fmt.Sprint("text ", v) }

// escaped has a result on the heap that a deferred function changes.
//
//go:noinline
func escaped(v int) (p *item, err error, get func() *item) {
	get = func() *item { return p }
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("stopped: %w", x.(error))
			p = &item{v + 1, p}
		}
	}()
	p = newItem(v)
	panic(errors.New(text(v)))
}

//go:noinline
func exits(v int) int {
	var wg sync.WaitGroup
	c := make(chan [2]*item, 3)
	for i := range 3 {
		p := newItem(v + i)
		wg.Go(func() {
			q := newItem(v)
			defer func() { c <- [2]*item{p, q} }()
			defer func() {
				defer runtime.Goexit()
				recover()
			}()
			p.next = q
			panic(p)
		})
	}
	wg.Wait()
	close(c)
	sum := 0
	for x := range c {
		live.Churn()
		sum += x[0].v + x[1].v + x[0].next.v
	}
	return sum
}

func round(i int) {
	p, err, get := escaped(i)
	live.Churn()
	live.Check(p.v == i+1 && p.next.v == i && get() == p, "escaped result")
	live.Check(strings.HasSuffix(err.Error(), text(i)), "error")
	live.Check(exits(i) == 9*i+3, "exits")
}

func main() { live.Open("rv_exits", "claims of goroutines that Goexit ends", round) }
