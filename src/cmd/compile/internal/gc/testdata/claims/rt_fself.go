// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fself publishes a new object by a pointer that the object has to itself, as an empty
// ring has. Another goroutine changes the object while the first one is still in the
// function that has made it.
package main

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
)

type T struct {
	next, self *T
	n          int
	ok         int
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

var (
	mu     sync.Mutex
	shared *T
	copied T
	seen   atomic.Int64
	sum    int
)

//go:noinline
func lock() { mu.Lock() }

//go:noinline
func unlock() { mu.Unlock() }

//go:noinline
func work(i int) {
	for range i % 400 {
		sum++
	}
}

// load stores the pointer that it finds in the object.
//
//go:noinline
func load(i int, next *T) *T {
	t := &T{next: next, n: i}
	t.self = t
	lock()
	shared = t.self
	unlock()
	work(i)
	return t
}

// move copies the contents of the object, with the pointer to it.
//
//go:noinline
func move(i int, next *T) *T {
	t := &T{next: next, n: i}
	t.self = t
	lock()
	copied = *t
	unlock()
	work(i)
	return t
}

func change(rounds int, a, b *T, done chan bool) {
	for i := 1; i <= rounds; i++ {
		var t *T
		for t == nil {
			lock()
			if t, shared = shared, nil; t == nil {
				t, copied = copied.self, T{}
			}
			unlock()
		}
		for k := range 40 {
			if k%2 == 0 {
				t.next = a
			} else {
				t.next = b
			}
		}
		t.self = nil
		live.Check(t.n == i, "number")
		t = nil
		seen.Store(int64(i))
	}
	done <- true
}

func main() {
	time.AfterFunc(40*time.Second, func() {
		fmt.Println("FAIL: hangs")
		os.Exit(1)
	})
	bad := 0
	for _, make := range []struct {
		name string
		f    func(int, *T) *T
	}{{"load", load}, {"move", move}} {
		const rounds = 20000
		seen.Store(0)
		a, b := &T{ok: 77}, &T{ok: 77}
		done := make_(rounds, a, b)
		fault := ""
		for i := 1; i <= rounds; i++ {
			t := make.f(i, a)
			for seen.Load() != int64(i) {
			}
			if i%10 == 0 && fault == "" {
				if _, fault = check(); fault != "" {
					fmt.Printf("FAIL: %s: round %d: %s\n", make.name, i, fault)
					bad++
				}
			}
			if t.next != b || t.n != i || a.ok != 77 || b.ok != 77 {
				fmt.Printf("FAIL: %s: round %d: wrong contents\n", make.name, i)
				os.Exit(1)
			}
		}
		<-done
		live.Churn()
		if a.ok != 77 || b.ok != 77 {
			fmt.Printf("FAIL: %s: a live object has been freed\n", make.name)
			os.Exit(1)
		}
	}
	if bad > 0 {
		os.Exit(1)
	}
	fmt.Println("ok")
}

func make_(rounds int, a, b *T) chan bool {
	done := make(chan bool)
	go change(rounds, a, b, done)
	return done
}
