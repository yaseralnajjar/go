// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_lists has long lists with links in both directions, as caches and queues have them, and
// trees that change all the time. It prints what each operation costs, and what stays.
package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type node struct {
	key, value int
	prev, next *node
}

// A cache is the one that everybody writes: a map, and a list between two nodes.
type cache struct {
	max        int
	m          map[int]*node
	head, tail *node
}

func newCache(max int) *cache {
	c := &cache{max: max, m: map[int]*node{}, head: &node{}, tail: &node{}}
	c.head.next, c.tail.prev = c.tail, c.head
	return c
}

func (c *cache) remove(n *node) { n.prev.next, n.next.prev = n.next, n.prev }

func (c *cache) insert(n *node) {
	n.next, n.prev = c.head.next, c.head
	c.head.next.prev = n
	c.head.next = n
}

func (c *cache) get(key int) int {
	n := c.m[key]
	if n == nil {
		return -1
	}
	c.remove(n)
	c.insert(n)
	return n.value
}

func (c *cache) put(key, value int) {
	if n := c.m[key]; n != nil {
		n.value = value
		c.remove(n)
		c.insert(n)
		return
	}
	if len(c.m) == c.max {
		last := c.tail.prev
		c.remove(last)
		delete(c.m, last.key)
	}
	n := &node{key: key, value: value}
	c.m[key] = n
	c.insert(n)
}

func (c *cache) verify() {
	n, prev := 0, c.head
	for x := c.head.next; x != c.tail; x = x.next {
		live.Check(x.prev == prev && c.m[x.key] == x && x.value == x.key*3, "node of the cache")
		prev = x
		n++
	}
	live.Check(n == len(c.m) && c.tail.prev == prev, "length")
}

// A queue has nothing but the nodes.
type queue struct {
	first, last *node
	n           int
}

func (q *queue) push(key int) {
	n := &node{key: key, value: key * 3, prev: q.last}
	if q.last == nil {
		q.first = n
	} else {
		q.last.next = n
	}
	q.last = n
	q.n++
}

func (q *queue) pop() int {
	n := q.first
	q.first = n.next
	if q.first == nil {
		q.last = nil
	} else {
		q.first.prev = nil
	}
	q.n--
	return n.key
}

func (q *queue) popLast() int {
	n := q.last
	q.last = n.prev
	if q.last == nil {
		q.first = nil
	} else {
		q.last.next = nil
	}
	q.n--
	return n.key
}

// cut takes a node out of the middle.
func (q *queue) cut(n *node) {
	if n.prev == nil {
		q.first = n.next
	} else {
		n.prev.next = n.next
	}
	if n.next == nil {
		q.last = n.prev
	} else {
		n.next.prev = n.prev
	}
	n.prev, n.next = nil, nil
	q.n--
}

// A treap is a search tree with parents.
type leaf struct {
	key, prio       int
	left, right, up *leaf
}

type treap struct{ root *leaf }

func (t *treap) replace(old, new *leaf) {
	switch p := old.up; {
	case p == nil:
		t.root = new
	case p.left == old:
		p.left = new
	default:
		p.right = new
	}
	if new != nil {
		new.up = old.up
	}
}

func (t *treap) lift(x *leaf) {
	p := x.up
	t.replace(p, x)
	if p.left == x {
		p.left, x.right = x.right, p
		if p.left != nil {
			p.left.up = p
		}
	} else {
		p.right, x.left = x.left, p
		if p.right != nil {
			p.right.up = p
		}
	}
	p.up = x
}

func (t *treap) insert(r *rand.Rand, key int) {
	x := &leaf{key: key, prio: r.Int()}
	if t.root == nil {
		t.root = x
		return
	}
	for p := t.root; ; {
		next := &p.left
		if key >= p.key {
			next = &p.right
		}
		if *next == nil {
			*next, x.up = x, p
			break
		}
		p = *next
	}
	for x.up != nil && x.prio > x.up.prio {
		t.lift(x)
	}
}

func (t *treap) remove(x *leaf) {
	for x.left != nil || x.right != nil {
		switch {
		case x.left == nil:
			t.lift(x.right)
		case x.right == nil || x.left.prio > x.right.prio:
			t.lift(x.left)
		default:
			t.lift(x.right)
		}
	}
	t.replace(x, nil)
	x.up = nil
}

func (x *leaf) verify(up *leaf) int {
	if x == nil {
		return 0
	}
	live.Check(x.up == up, "parent")
	return 1 + x.left.verify(x) + x.right.verify(x)
}

func (t *treap) any(r *rand.Rand) *leaf {
	x := t.root
	for range r.IntN(20) {
		y := x.left
		if r.IntN(2) == 0 {
			y = x.right
		}
		if y == nil {
			break
		}
		x = y
	}
	return x
}

func measure(name string, sizes []int, ops func(size int) int, f func(size int)) {
	fmt.Printf("%-28s", name)
	for _, size := range sizes {
		settle := func() int64 {
			live.Churn()
			time.Sleep(20 * time.Millisecond)
			return lk_graph.Live()
		}
		f(10)
		before := settle()
		start := time.Now()
		f(size)
		took := time.Since(start)
		if _, fault := check(); fault != "" {
			fmt.Printf("\nFAIL: %s: %s\n", name, fault)
			os.Exit(1)
		}
		fmt.Printf("  %d: %d ns, %d stay", size, took.Nanoseconds()/int64(ops(size)), settle()-before)
		if took > 20*time.Second {
			break
		}
	}
	fmt.Println()
}

func limit() {
	var m runtime.MemStats
	for {
		time.Sleep(20 * time.Millisecond)
		if runtime.ReadMemStats(&m); m.Sys > 5<<29 {
			fmt.Println("FAIL: 2.5 GB")
			os.Exit(1)
		}
	}
}

func main() {
	go limit()
	time.AfterFunc(5*time.Minute, func() { panic("hangs") })
	sizes := []int{100, 1000, 10000}
	const ops = 20000
	fixed := func(size int) int { return ops + size }

	measure("cache, only new keys", sizes, fixed, func(size int) {
		c := newCache(size)
		for i := range ops + size {
			c.put(i, i*3)
		}
		c.verify()
	})
	measure("cache, random keys", sizes, fixed, func(size int) {
		r := rand.New(rand.NewPCG(1, 2))
		c := newCache(size)
		for i := range ops + size {
			if k := r.IntN(size + size/4); i%2 == 0 {
				c.put(k, k*3)
			} else if v := c.get(k); v != -1 {
				live.Check(v == k*3, "value")
			}
		}
		c.verify()
	})
	measure("queue", sizes, fixed, func(size int) {
		var q queue
		for i := range size {
			q.push(i)
		}
		for i := range ops {
			q.push(size + i)
			live.Check(q.pop() == i, "pop")
		}
	})
	measure("queue, emptied", sizes, fixed, func(size int) {
		var q queue
		for i := range ops {
			q.push(i)
			if q.n == size {
				for q.n > 0 {
					q.pop()
				}
			}
		}
	})
	measure("stack with links both ways", sizes, fixed, func(size int) {
		var q queue
		for i := range size {
			q.push(i)
		}
		for i := range ops {
			q.push(i)
			live.Check(q.popLast() == i, "popLast")
		}
	})
	measure("nodes cut out", sizes, fixed, func(size int) {
		r := rand.New(rand.NewPCG(3, 4))
		var q queue
		all := make([]*node, size)
		for i := range all {
			q.push(i)
			all[i] = q.last
		}
		for i := range ops {
			k := r.IntN(size)
			q.cut(all[k])
			q.push(i)
			all[k] = q.last
		}
	})
	measure("treap", sizes, fixed, func(size int) {
		r := rand.New(rand.NewPCG(5, 6))
		t := new(treap)
		for range size {
			t.insert(r, r.IntN(1000000))
		}
		for range ops {
			t.remove(t.any(r))
			t.insert(r, r.IntN(1000000))
		}
		live.Check(t.root.verify(nil) == size, "size")
	})
	fmt.Println("ok")
}
