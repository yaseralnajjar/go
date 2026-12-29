// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fselect publishes a new object with a path by a pointer that is chosen by a condition,
// for which the compiler makes a conditional move. Another goroutine changes the object
// while the first one is still in the function that has made it.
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
	next *T
	n    int
	ok   int
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

var (
	mu     sync.Mutex
	shared *T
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

//go:noinline
func add(i int, old, next *T, reuse bool) *T {
	t := &T{next: next, n: i}
	p := t
	if reuse {
		p = old
	}
	lock()
	shared = p
	unlock()
	work(i)
	return t
}

func change(rounds int, a, b *T, done chan bool) {
	for i := 1; i <= rounds; i++ {
		var t *T
		for t == nil {
			lock()
			t, shared = shared, nil
			unlock()
		}
		for k := range 40 {
			if k%2 == 0 {
				t.next = a
			} else {
				t.next = b
			}
		}
		live.Check(t.n == i, "number")
		t = nil
		seen.Store(int64(i))
	}
	done <- true
}

func main() {
	const rounds = 20000
	time.AfterFunc(30*time.Second, func() {
		fmt.Println("FAIL: hangs")
		os.Exit(1)
	})
	a, b := &T{ok: 77}, &T{ok: 77}
	done := make(chan bool)
	go change(rounds, a, b, done)
	for i := 1; i <= rounds; i++ {
		t := add(i, a, b, false)
		for seen.Load() != int64(i) {
		}
		if i%10 == 0 {
			if _, fault := check(); fault != "" {
				fmt.Printf("FAIL: round %d: %s\n", i, fault)
				os.Exit(1)
			}
		}
		if t.next != b || t.n != i || a.ok != 77 || b.ok != 77 {
			fmt.Printf("FAIL: round %d: wrong contents\n", i)
			os.Exit(1)
		}
	}
	<-done
	live.Churn()
	live.Check(a.ok == 77 && b.ok == 77, "contents")
	fmt.Println("ok")
}
