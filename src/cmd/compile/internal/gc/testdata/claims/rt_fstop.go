// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fstop overwrites an object by a copy of another one to which only the overwritten
// value refers, while another goroutine stops the world again and again. So the copying
// goroutine is often preempted by a signal, also during a copy if it takes long enough.
// No object is shared.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

type node struct {
	next *node
	a    [30]int
}

type large struct {
	next *large
	a    [32000]int
}

var wrong, rounds atomic.Int64

//go:noinline
func popNode(p *node) { *p = *p.next }

//go:noinline
func popLarge(p *large) { *p = *p.next }

func check(what string, a []int, v int) {
	for i, x := range a {
		if x != v {
			if wrong.Add(1) == 1 {
				fmt.Printf("FAIL: %s: a[%d] is %#x, want %#x\n", what, i, x, v)
			}
			return
		}
	}
}

func main() {
	var stop atomic.Bool
	var wg sync.WaitGroup
	for w := range 2 {
		wg.Go(func() {
			for i := w + 1; !stop.Load(); i += 2 {
				n, l := new(node), new(large)
				for j := range n.a {
					n.a[j] = i
				}
				for j := range l.a {
					l.a[j] = i
				}
				p, q := &node{next: n}, &large{next: l}
				n, l = nil, nil
				popNode(p)
				check("node", p.a[:], i)
				popLarge(q)
				check("large", q.a[:], i)
				rounds.Add(1)
			}
		})
	}
	var m runtime.MemStats
	stops := 0
	for start := time.Now(); time.Since(start) < 8*time.Second; stops++ {
		runtime.ReadMemStats(&m)
	}
	stop.Store(true)
	wg.Wait()
	fmt.Printf("%d rounds, %d stops, %d wrong\n", rounds.Load(), stops, wrong.Load())
	if wrong.Load() != 0 {
		os.Exit(1)
	}
	fmt.Println("ok")
}
