// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fcopy overwrites an object by a copy of another one to which only the overwritten
// value and a second goroutine refer. The second goroutine gives that up meanwhile.
package main

import (
	"fmt"
	"os"
	"sync/atomic"
)

type node struct {
	next *node
	a    [30]int
}

type large struct {
	next *large
	a    [2000]int
}

var (
	turn       atomic.Int64
	done       atomic.Int64
	sinkNode   *node
	sinkLarge  *large
	sum        int
	wrong      [2]int
	firstWrong [2]string
)

//go:noinline
func popNode(p *node) { *p = *p.next }

//go:noinline
func popLarge(p *large) { *p = *p.next }

//go:noinline
func lookNode(p *node) int { return p.a[3] }

//go:noinline
func lookLarge(p *large) int { return p.a[3] }

func fill(a []int, v int) {
	for i := range a {
		a[i] = v
	}
}

func check(k int, a []int, v int) {
	for i, x := range a {
		if x != v {
			if wrong[k]++; wrong[k] == 1 {
				firstWrong[k] = fmt.Sprintf("round %d: a[%d] is %#x", v, i, x)
			}
			return
		}
	}
}

func other(nodes chan *node, larges chan *large) {
	for i := int64(1); ; i++ {
		n, l := <-nodes, <-larges
		if n == nil {
			return
		}
		for turn.Load() != 2*i {
		}
		for range i % 64 {
			sum++
		}
		sum += lookNode(n) // the last use
		b := new(node)
		fill(b.a[:], -1)
		sinkNode = b
		done.Store(2 * i)

		for turn.Load() != 2*i+1 {
		}
		for range i % 512 {
			sum++
		}
		sum += lookLarge(l) // the last use
		c := new(large)
		fill(c.a[:], -1)
		sinkLarge = c
		done.Store(2*i + 1)
	}
}

func main() {
	nodes, larges := make(chan *node), make(chan *large)
	go other(nodes, larges)
	for i := int64(1); i <= 100000; i++ {
		n, l := new(node), new(large)
		fill(n.a[:], int(i))
		fill(l.a[:], int(i))
		p, q := &node{next: n}, &large{next: l}
		nodes <- n
		larges <- l

		turn.Store(2 * i)
		popNode(p)
		for done.Load() != 2*i {
		}
		check(0, p.a[:], int(i))

		turn.Store(2*i + 1)
		popLarge(q)
		for done.Load() != 2*i+1 {
		}
		check(1, q.a[:], int(i))
	}
	nodes <- nil
	larges <- nil
	if wrong != [2]int{} {
		fmt.Println("FAIL: wrong copies:", wrong, firstWrong)
		os.Exit(1)
	}
	fmt.Println("ok")
}
