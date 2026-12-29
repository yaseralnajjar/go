// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Sc_cleanup has objects whose last use is in the middle of a function that goes on,
// as in the test TestMultiReaderFreesExhaustedReaders of package io. Their cleanups
// must run before the function returns.
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"
)

type reader struct {
	n    int
	next *reader
}

func (r *reader) read() int { r.n--; return r.n }

type input interface{ read() int }

type none struct{}

func (none) read() int { return 0 }

type multi struct{ in []input }

func newMulti(in ...input) *multi {
	list := make([]input, len(in))
	copy(list, in)
	return &multi{list}
}

func (m *multi) read() int {
	n := m.in[0].read()
	if n == 0 {
		m.in[0] = none{}
		m.in = m.in[1:]
	}
	return n
}

var failed bool

// ran reports whether the cleanup runs.
func ran(closed chan struct{}) bool {
	select {
	case <-closed:
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}

func wait(what string, closed chan struct{}) {
	if ran(closed) {
		fmt.Println("ok:", what)
	} else {
		fmt.Printf("FAIL: %s: no cleanup\n", what)
		failed = true
	}
}

//go:noinline
func made(closed chan struct{}) *reader {
	r := &reader{n: 1}
	runtime.AddCleanup(r, func(ch chan struct{}) { close(ch) }, closed)
	return r
}

//go:noinline
func pointer() {
	closed := make(chan struct{})
	r := made(closed)
	r.read()
	wait("pointer", closed)
}

//go:noinline
func variadic() {
	closed := make(chan struct{})
	var m *multi
	func() {
		a, b := made(closed), &reader{n: 2}
		m = newMulti(a, b)
	}()
	m.read()
	wait("variadic call in an inlined closure", closed)
	m.read()
}

//go:noinline
func variadicCall() {
	closed := make(chan struct{})
	var m *multi
	func() {
		defer func() {}()
		a, b := made(closed), &reader{n: 2}
		m = newMulti(a, b)
	}()
	m.read()
	wait("variadic call in a closure that is not inlined", closed)
	m.read()
}

//go:noinline
func array() {
	closed := make(chan struct{})
	list := [2]input{made(closed), none{}}
	m := newMulti(list[:]...)
	m.read()
	wait("slice of an array in the frame", closed)
	m.read()
}

//go:noinline
func copied(in ...input) *multi { return newMulti(in...) }

//go:noinline
func called() {
	closed := make(chan struct{})
	list := [2]input{made(closed), none{}}
	m := copied(list[:]...)
	m.read()
	// The compiler does not know that copied copies the array, so it stays as long as m.
	// This is late, but safe.
	fmt.Println("known: slice of an array in the frame, call that is not inlined: cleanup", ran(closed))
	m.read()
}

//go:noinline
func appended() {
	closed := make(chan struct{})
	list := [2]input{made(closed), none{}}
	m := &multi{append([]input(nil), list[:]...)}
	m.read()
	wait("append of an array in the frame", closed)
	m.read()
}

//go:noinline
func readers() {
	var mr io.Reader
	closed := make(chan struct{})
	func() {
		buf1 := bytes.NewReader([]byte("foo"))
		buf2 := bytes.NewReader([]byte("bar"))
		mr = io.MultiReader(buf1, buf2)
		runtime.AddCleanup(buf1, func(ch chan struct{}) { close(ch) }, closed)
	}()
	buf := make([]byte, 4)
	if n, err := io.ReadFull(mr, buf); err != nil || string(buf) != "foob" {
		fmt.Println("FAIL: ReadFull", n, err)
		failed = true
	}
	wait("io.MultiReader", closed)
	io.ReadFull(mr, buf[:2])
}

//go:noinline
func main() {
	pointer()
	variadic()
	variadicCall()
	array()
	called()
	appended()
	readers()
	if failed {
		os.Exit(1)
	}
}
