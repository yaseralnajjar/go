// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Panics checks panics, recover and runtime.Goexit. The design leaves the claims
// of the frames that a panic goes through open, so objects may stay behind. But
// nothing may be released twice.
package main

import (
	"errors"
	"fmt"
	"runtime"

	"progs/live"
)

type item struct{ v int }

type failure struct{ p *item }

func (f *failure) Error() string { return fmt.Sprint("failure ", f.p.v) }

//go:noinline
func newItem(v int) *item { return &item{v} }

//go:noinline
func stop(v int) bool { return v < 0 }

// again reaches its exit code after the panic, although it has given up p.
//
//go:noinline
func again(v int, shared *item) (r int) {
	p := shared
	q := newItem(v)
	defer func() { recover() }()
	if stop(v) {
		return p.v + q.v
	}
	r = p.v + q.v
	live.Churn()
	panic("stop")
}

// results are kept in memory because of the deferred function.
//
//go:noinline
func results(v int) (p *item, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = x.(error)
		}
	}()
	p = newItem(v)
	panic(&failure{newItem(v)})
}

//go:noinline
func nested(v int) (out string) {
	defer func() { out += fmt.Sprint(recover().(*item).v) }()
	defer func() {
		defer func() { panic(newItem(v + 1)) }()
		panic(newItem(v))
	}()
	panic("first")
}

// middle has claims but no deferred call.
//
//go:noinline
func middle(v int) int {
	p, s := newItem(v), []*item{newItem(v)}
	n := index(s, v+1)
	return n.v + p.v
}

//go:noinline
func index(s []*item, i int) *item { return s[i] }

//go:noinline
func bounds(v int) (err error) {
	defer func() { err = recover().(runtime.Error) }()
	middle(v)
	return nil
}

// repeat recovers again and again, so a release too many adds up.
//
//go:noinline
func repeat(p *item, n int) {
	for i := range n {
		func() {
			q := p
			defer func() {
				recover()
				live.Check(q.v == p.v, "captured by a deferred function")
			}()
			if i%2 == 0 {
				panic(q)
			}
		}()
	}
}

func round(i int) {
	shared := newItem(i)
	for range 3 {
		live.Check(again(i, shared) == 2*i, "result after recover")
	}
	repeat(shared, 6)
	live.Churn()
	live.Check(shared.v == i, "object after a panic")

	p, err := results(i)
	live.Churn()
	var f *failure
	live.Check(p.v == i && errors.As(err, &f) && f.p.v == i, "results after recover")
	live.Check(nested(i) == fmt.Sprint(i+1), "nested panics")

	err = bounds(i)
	live.Churn()
	live.Check(err.Error() == fmt.Sprintf("runtime error: index out of range [%d] with length 1", i+1), "index out of range")

	done := make(chan *item)
	go func() {
		p := newItem(i)
		defer func() { done <- p }()
		runtime.Goexit()
	}()
	p = <-done
	live.Churn()
	live.Check(p.v == i, "Goexit")
}

func main() { live.Open("panics", "claims of frames that a panic unwinds", round) }
