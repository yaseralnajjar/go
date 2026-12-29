// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Generics checks code that is shared by several types, and recursive types.
package main

import (
	"cmp"
	"slices"
	"strconv"

	"progs/live"
)

type list[T any] struct {
	head *element[T]
	n    int
}

type element[T any] struct {
	value T
	next  *element[T]
}

func (l *list[T]) push(v T) {
	l.head = &element[T]{v, l.head}
	l.n++
}

func (l *list[T]) pop() (v T, ok bool) {
	if l.head == nil {
		return v, false
	}
	v = l.head.value
	l.head = l.head.next
	l.n--
	live.Churn()
	return v, true
}

type tree[K cmp.Ordered, V any] struct {
	key         K
	value       V
	left, right *tree[K, V]
}

func (t *tree[K, V]) insert(k K, v V) *tree[K, V] {
	switch {
	case t == nil:
		return &tree[K, V]{key: k, value: v}
	case k < t.key:
		t.left = t.left.insert(k, v)
	case k > t.key:
		t.right = t.right.insert(k, v)
	default:
		t.value = v
	}
	return t
}

// removeMin returns the rest of the tree, so the node that it removes has only
// loans when it is read last.
func (t *tree[K, V]) removeMin() (min V, rest *tree[K, V]) {
	if t.left == nil {
		return t.value, t.right
	}
	min, t.left = t.left.removeMin()
	return min, t
}

// expression is a recursive type through interfaces and slices.
type expression interface{ eval() int }

type number int

type sum []expression

type product struct{ a, b expression }

func (n number) eval() int { return int(n) }

func (s sum) eval() (n int) {
	for i, e := range s {
		s[i] = nil
		n += e.eval()
	}
	return n
}

func (p *product) eval() int {
	a, b := p.a, p.b
	*p = product{}
	live.Churn()
	return a.eval() * b.eval()
}

//go:noinline
func transform[A, B any](s []A, f func(A) B) []B {
	var out []B
	for _, a := range s {
		out = append(out, f(a))
	}
	return out
}

type item struct{ v int }

func round(i int) {
	var a list[*item]
	var b list[[3]string]
	for j := range 10 {
		a.push(&item{j})
		b.push([3]string{2: strconv.Itoa(j + i)})
	}
	for j := 9; j >= 0; j-- {
		x, _ := a.pop()
		y, ok := b.pop()
		live.Check(ok && x.v == j && y[2] == strconv.Itoa(j+i), "list")
	}
	_, ok := a.pop()
	live.Check(!ok, "empty list")

	var t *tree[string, *item]
	for j := range 30 {
		k := j * 11 % 30
		t = t.insert(strconv.Itoa(100+k), &item{k})
	}
	t = t.insert("105", &item{5 + i})
	for j := range 20 {
		var x *item
		x, t = t.removeMin()
		live.Churn()
		live.Check(x.v == j || j == 5 && x.v == 5+i, "smallest element")
	}

	e := &product{sum{number(i), &product{number(2), number(3)}}, sum{number(1), number(1)}}
	live.Check(e.eval() == (i+6)*2, "expression")

	words := transform([]int{3, 1, 2}, func(n int) *item { return &item{n * 1000} })
	slices.SortFunc(words, func(a, b *item) int { return cmp.Compare(a.v, b.v) })
	names := transform(words, func(p *item) string { return strconv.Itoa(p.v) })
	words = nil
	live.Churn()
	live.Check(slices.Equal(names, []string{"1000", "2000", "3000"}), "transform and sort")
}

func main() { live.Main("generics", round) }
