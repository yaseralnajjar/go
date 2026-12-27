// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program starts goroutines whose closures nothing else refers to, and
// others that leave storage in use when they end. It prints how many objects
// each function leaves behind.
package main

import (
	"runtime"
	_ "unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

// Sending does not wait, so that nothing but the closures is allocated.
var (
	done  = make(chan int, 1)
	refs  = make(chan *int, 1)
	total int

	arrays = make(chan [16]int)
	never  = make(chan int)
)

// The closure of the goroutine is the only storage of these functions.

func returns(n int) {
	go func() { done <- n }()
	total += <-done
}

func arguments(n int) {
	go send(n, 1)
	total += <-done
}

func send(n, m int) { done <- n + m }

type number int

func (n number) send()  { done <- int(n) }
func (n *number) read() { done <- int(*n) }

var seven number = 7

type sender interface{ send() }

func method(n int) {
	go number(n).send()
	total += <-done
	go (&seven).read()
	total += <-done
}

func dynamic(n int) {
	var s sender = number(5) // static data
	go s.send()
	total += <-done
}

func generic(n int) { start(n) }

//go:noinline
func start[T ~int](n T) {
	go func() { done <- int(n) }()
	total += <-done
}

func exits(n int) {
	go func() {
		// This runs while the goroutine ends.
		defer func() { done <- n }()
		runtime.Goexit()
	}()
	total += <-done
}

func deep(n int) {
	go func() {
		defer func() { done <- n }()
		func() {
			defer runtime.Gosched()
			runtime.Goexit()
		}()
	}()
	total += <-done
}

func panics(n int) {
	go func() {
		defer func() {
			if recover() != nil {
				done <- n
			}
		}()
		var p *int
		*p = n
	}()
	total += <-done
}

// large has a variable that is too large for registers, so that the goroutine
// reads it in the closure itself, until its last statement.
func large(n int) {
	a := [16]int{0: n, 15: n + 1}
	go func() {
		defer func() { done <- a[8+n%2] }()
		done <- a[n%2]
		runtime.Gosched()
		done <- a[15-n%2]
	}()
	total += <-done
	total += <-done
	total += <-done
}

// blocked sends a variable that is in the closure, and has to wait. So the
// receiver reads the closure.
func blocked(n int) {
	a := [16]int{0: n, 15: n + 1}
	go func() {
		if n%2 == 0 {
			arrays <- a
			return
		}
		select {
		case arrays <- a:
		case <-never:
		}
	}()
	settle()
	b := <-arrays
	settle()
	total += b[0] + b[15]
}

// locked ends the thread together with the goroutine.
func locked(n int) {
	go func() {
		runtime.LockOSThread()
		done <- n
	}()
	total += <-done
}

// again ends the goroutine while it panics, and panics while it ends.
func again(n int) {
	go func() {
		defer func() { done <- n }()
		defer func() { recover() }()
		defer func() { panic("again") }()
		defer runtime.Goexit()
		panic("once")
	}()
	total += <-done
}

func nested(n int) {
	go func() {
		go func() { done <- n }()
	}()
	total += <-done
}

func loop(n int) {
	for i := range 3 {
		go func() { done <- i * n }()
	}
	for range 3 {
		total += <-done
	}
}

// These functions use storage after a goroutine that refers to it has ended.

var kept func()

func twice(n int) {
	f := func() { done <- n }
	go f()
	total += <-done
	settle()
	go f()
	total += <-done
	settle()
	f()
	total += <-done
}

func stored(n int) {
	kept = func() { done <- n }
	go kept()
	total += <-done
	settle()
	kept()
	total += <-done
}

func itself(n int) {
	var f func(int)
	f = func(m int) {
		if m == 0 {
			done <- n
			return
		}
		go f(m - 1)
	}
	go f(3)
	total += <-done
	settle()
	f(0)
	total += <-done
}

func captured(n int) {
	x := n
	go func() {
		x++
		refs <- &x
	}()
	p := <-refs
	settle()
	total += *p + x
}

// literal has a closure for the literal and another one for the go statement,
// which refers to it.
func literal(n int) {
	go func(m int) { done <- n + m }(1)
	total += <-done
}

// settle lets the goroutines end that have nothing left to do.
func settle() {
	for range 10 {
		runtime.Gosched()
	}
}

func run(what, name string, f func(int)) {
	f(1)
	settle()
	before, _ := ownlive()
	for i := range 10 {
		f(i)
		settle()
	}
	after, _ := ownlive()
	println(what, name, "leaves", after-before)
}

func main() {
	// With one P, a goroutine that has sent its last value ends before settle
	// returns.
	runtime.GOMAXPROCS(1)

	run("released", "returns", returns)
	run("released", "arguments", arguments)
	run("released", "method", method)
	run("released", "dynamic", dynamic)
	run("released", "generic", generic)
	run("released", "exits", exits)
	run("released", "deep", deep)
	run("released", "panics", panics)
	run("released", "large", large)
	run("released", "blocked", blocked)
	run("released", "locked", locked)
	run("released", "again", again)
	run("released", "nested", nested)
	run("released", "loop", loop)

	run("kept", "twice", twice)
	run("kept", "stored", stored)
	run("kept", "itself", itself)
	run("kept", "captured", captured)
	run("kept", "literal", literal)

	println("total", total)
}
