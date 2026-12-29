// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ru_lib runs many small cases and prints how many objects each leaves behind
// in a round. Unlike live.Main it goes on after a case that fails.
package ru_lib

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"time"
)

// A Case returns whether the results of round v are right.
type Case struct {
	Name string
	F    func(v int) bool
}

func Live() int64 {
	for range 4 {
		runtime.Gosched()
		time.Sleep(time.Millisecond)
		debug.FreeOSMemory()
	}
	return count()
}

// Run runs the cases. The program fails if one has wrong results or leaves
// objects behind.
func Run(name string, cases []Case) {
	const n = 200
	bad := 0
	for _, c := range cases {
		ok := true
		for v := range 60 {
			ok = c.F(v) && ok
		}
		before := Live()
		for v := range n {
			ok = c.F(v) && ok
		}
		left := float64(Live()-before) / n
		if !ok {
			fmt.Printf("%s: WRONG RESULT\n", c.Name)
			bad++
		}
		if left > 0.1 || left < -0.1 {
			fmt.Printf("%s: %.2f objects a round\n", c.Name, left)
			bad++
		}
	}
	fmt.Printf("%s: %d cases, %d bad\n", name, len(cases), bad)
	if bad > 0 {
		os.Exit(1)
	}
}

type Item struct {
	V    int
	Next *Item
	pad  [3]int
}

//go:noinline
func New(v int) *Item { return &Item{V: v} }

//go:noinline
func Use(p *Item) int { return p.V }

// Fail panics unless v is negative.
//
//go:noinline
func Fail(v int) {
	if v >= 0 {
		panic("fail")
	}
}

// Caught calls f and returns the text of the panic, or "".
//
//go:noinline
func Caught(f func()) (text string) {
	defer func() {
		if r := recover(); r != nil {
			text = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

// Panics reports whether f panics.
//
//go:noinline
func Panics(f func()) (failed bool) {
	defer func() { failed = recover() != nil }()
	f()
	return false
}

// Go runs f in another goroutine and waits for its end, also if it calls Goexit.
func Go(f func()) {
	done := make(chan bool)
	go func() {
		defer close(done)
		f()
	}()
	<-done
}
