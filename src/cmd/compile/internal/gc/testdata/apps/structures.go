// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"cmp"
	"container/heap"
	"container/list"
	"fmt"
	"io"
	"iter"
	"maps"
	"math"
	"slices"
	"strings"
)

// A cache keeps the values that were used last.
type cache struct {
	max     int
	order   *list.List // of *entry, the latest one first
	entries map[string]*list.Element
}

type entry struct {
	key   string
	value int
}

func newCache(max int) *cache {
	return &cache{max: max, order: list.New(), entries: make(map[string]*list.Element)}
}

func (c *cache) get(key string) (value int, ok bool) {
	e, ok := c.entries[key]
	if !ok {
		return 0, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*entry).value, true
}

func (c *cache) put(key string, value int) {
	if e, ok := c.entries[key]; ok {
		e.Value.(*entry).value = value
		c.order.MoveToFront(e)
		return
	}
	c.entries[key] = c.order.PushFront(&entry{key, value})
	if c.order.Len() > c.max {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.entries, last.Value.(*entry).key)
	}
}

func lru(w io.Writer, n int) error {
	c := newCache(4)
	hits := 0
	for i := range 20 {
		key := fmt.Sprint("key", (i*i+n)%7)
		if _, ok := c.get(key); ok {
			hits++
		} else {
			c.put(key, i)
		}
	}
	for e := c.order.Front(); e != nil; e = e.Next() {
		fmt.Fprint(w, e.Value.(*entry).key, " ")
	}
	_, err := fmt.Fprintln(w, hits, "hits")
	return err
}

// A node is the root of a binary search tree.
type node struct {
	key         int
	left, right *node
}

func (t *node) insert(key int) *node {
	switch {
	case t == nil:
		return &node{key: key}
	case key < t.key:
		t.left = t.left.insert(key)
	case key > t.key:
		t.right = t.right.insert(key)
	}
	return t
}

func (t *node) depth() int {
	if t == nil {
		return 0
	}
	return 1 + max(t.left.depth(), t.right.depth())
}

func (t *node) all(yield func(int) bool) bool {
	return t == nil || t.left.all(yield) && yield(t.key) && t.right.all(yield)
}

func tree(w io.Writer, n int) error {
	var root *node
	for i := range 20 {
		root = root.insert((i*37 + n) % 23)
	}
	sum := 0
	root.all(func(key int) bool { sum += key; return key < 20 })
	_, err := fmt.Fprintln(w, "depth", root.depth(), "sum", sum)
	return err
}

// A prefix is a node of a trie.
type prefix struct {
	next map[rune]*prefix
	word bool
}

func (p *prefix) add(word string) {
	for _, r := range word {
		if p.next == nil {
			p.next = make(map[rune]*prefix)
		}
		child := p.next[r]
		if child == nil {
			child = new(prefix)
			p.next[r] = child
		}
		p = child
	}
	p.word = true
}

func (p *prefix) collect(start string, words []string) []string {
	if p.word {
		words = append(words, start)
	}
	for _, r := range slices.Sorted(maps.Keys(p.next)) {
		words = p.next[r].collect(start+string(r), words)
	}
	return words
}

func trie(w io.Writer, n int) error {
	root := new(prefix)
	for _, word := range strings.Fields("car cart care dog do door über") {
		root.add(word)
	}
	root.add(fmt.Sprint("car", n))
	_, err := fmt.Fprintln(w, strings.Join(root.collect("", nil), " "))
	return err
}

type task struct {
	name     string
	priority int
}

// tasks implements heap.Interface.
type tasks []*task

func (t tasks) Len() int           { return len(t) }
func (t tasks) Less(i, j int) bool { return t[i].priority > t[j].priority }
func (t tasks) Swap(i, j int)      { t[i], t[j] = t[j], t[i] }
func (t *tasks) Push(x any)        { *t = append(*t, x.(*task)) }

func (t *tasks) Pop() any {
	old := *t
	last := old[len(old)-1]
	old[len(old)-1] = nil
	*t = old[:len(old)-1]
	return last
}

func queue(w io.Writer, n int) error {
	q := &tasks{{"write", 3}, {"test", 2}, {"rest", n % 10}}
	heap.Init(q)
	heap.Push(q, &task{"think", 11})
	for q.Len() > 0 {
		t := heap.Pop(q).(*task)
		if _, err := fmt.Fprintln(w, t.priority, t.name); err != nil {
			return err
		}
	}
	return nil
}

// A shape is behind an interface, as in most programs with several of a kind.
type shape interface {
	area() float64
	fmt.Stringer
}

type circle struct{ radius float64 }

type rectangle struct{ width, height float64 }

func (c circle) area() float64     { return math.Pi * c.radius * c.radius }
func (c circle) String() string    { return fmt.Sprintf("circle of %g", c.radius) }
func (r *rectangle) area() float64 { return r.width * r.height }
func (r *rectangle) String() string {
	return fmt.Sprintf("rectangle of %g by %g", r.width, r.height)
}

func shapes(w io.Writer, n int) error {
	list := []shape{circle{1}, &rectangle{2, float64(n)}, &rectangle{1, 1}}
	slices.SortFunc(list, func(a, b shape) int { return cmp.Compare(a.area(), b.area()) })
	for _, s := range list {
		if _, err := fmt.Fprintf(w, "%v has %.2f\n", s, s.area()); err != nil {
			return err
		}
	}
	return nil
}

func apply[T, U any](list []T, f func(T) U) []U {
	result := make([]U, 0, len(list))
	for _, x := range list {
		result = append(result, f(x))
	}
	return result
}

func filter[T any](list []T, keep func(T) bool) []T {
	var result []T
	for _, x := range list {
		if keep(x) {
			result = append(result, x)
		}
	}
	return result
}

type set[T comparable] map[T]struct{}

func setOf[T comparable](list ...T) set[T] {
	s := make(set[T])
	for _, x := range list {
		s[x] = struct{}{}
	}
	return s
}

func (s set[T]) union(other set[T]) set[T] {
	all := maps.Clone(s)
	maps.Copy(all, other)
	return all
}

func generics(w io.Writer, n int) error {
	names := []string{"Eve", "Bob", "Alice", "Mallory", "Trent"}
	long := filter(names, func(s string) bool { return len(s) > 3 })
	sizes := apply(long, func(s string) int { return len(s) + n })
	fmt.Fprintln(w, long, sizes)

	people := apply(names, func(s string) *person { return &person{Name: s, Age: len(s)} })
	slices.SortFunc(people, func(a, b *person) int {
		return cmp.Or(cmp.Compare(a.Age, b.Age), strings.Compare(a.Name, b.Name))
	})
	fmt.Fprintln(w, apply(people, func(p *person) string { return p.Name }))

	all := setOf(1, 2, 3).union(setOf(sizes...))
	_, err := fmt.Fprintln(w, len(all), slices.Sorted(maps.Keys(all)))
	return err
}

// fibonacci yields the numbers of the sequence without an end.
func fibonacci() iter.Seq[int] {
	return func(yield func(int) bool) {
		for a, b := 0, 1; yield(a); a, b = b, a+b {
		}
	}
}

func while[T any](seq iter.Seq[T], ok func(T) bool) iter.Seq[T] {
	return func(yield func(T) bool) {
		for x := range seq {
			if !ok(x) || !yield(x) {
				return
			}
		}
	}
}

func iterators(w io.Writer, n int) error {
	small := while(fibonacci(), func(x int) bool { return x < 50+n })
	fmt.Fprintln(w, slices.Collect(small))
	for i, line := range slices.Backward(strings.Split(strings.TrimSpace(article), "\n")) {
		if line == "" {
			break
		}
		fmt.Fprintln(w, i, len(line))
	}
	next, stop := iter.Pull(small)
	defer stop()
	for range 3 {
		x, ok := next()
		fmt.Fprint(w, x, ok, " ")
	}
	_, err := fmt.Fprintln(w)
	return err
}
