// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ry_lib has functions for the programs ry_*.go.
package ry_lib

import (
	"runtime"
	"sync/atomic"
	"unsafe"
)

type Node struct {
	Next, Other *Node
	V           int
	Name        string
	Any         any
	List        []*Node
	Pair        [2]*Node
	F           func() *Node
	M           map[int]*Node
	One         One
	Flag        atomic.Int32
}

// One is a struct that is a pointer.
type One struct{ P *Node }

func (o One) Get() *Node { return o.P }

type Getter interface{ Get() *Node }

//go:noinline
func (n *Node) Get() *Node { return n.Next }

var Top *Node

//go:noinline
func New(v int) *Node { return &Node{V: v} }

func Chain(v, n int) *Node {
	var first *Node
	for i := range n {
		p := New(v + n - 1 - i)
		p.Next = first
		first = p
	}
	return first
}

//go:noinline
func First(n *Node) *Node { return n.Next }

// EndOf overwrites its parameter.
//
//go:noinline
func EndOf(n *Node) *Node {
	for n.Next != nil {
		n = n.Next
	}
	return n
}

//go:noinline
func Param(n *Node, k int) *Node {
	if k > 0 {
		n = n.Next
	}
	if k > 1 {
		n = n.Next
	}
	return n
}

// Many has more results than registers.
//
//go:noinline
func Many(n *Node) (a, b, c, d *Node, f float64, s string, l []*Node, e, g *Node) {
	return n, n.Next, n.Next.Next, n.Other, float64(n.V), n.Name, n.List, n.Pair[0], n.Pair[1]
}

// InMemory has one result in memory between those in registers.
//
//go:noinline
func InMemory(n *Node) (p *Node, arr [2]*Node, f float64, q *Node) {
	return n.Next, n.Pair, float64(n.V), n.Next.Next
}

//go:noinline
func Floats(x float64, n *Node, y float64, m *Node) (float64, *Node, float32, *Node) {
	return x + y, m.Next, float32(x), n.Next
}

//go:noinline
func AsNode(v any) *Node {
	switch x := v.(type) {
	case *Node:
		return x
	case One:
		return x.P
	case **Node:
		return *x
	case nil:
		return nil
	}
	return Top
}

//go:noinline
func Wrap(n *Node) any { return n }

//go:noinline
func WrapOne(n *Node) any { return One{n} }

//go:noinline
func AsGetter(n *Node) Getter { return n.One }

//go:noinline
func Tail(l []*Node) []*Node { return l[1:] }

//go:noinline
func Elem(l []*Node, i int) **Node { return &l[i] }

//go:noinline
func Slot(n *Node) **Node { return &n.Next }

//go:noinline
func Trim(s string) string {
	for len(s) > 0 && s[0] == ' ' {
		s = s[1:]
	}
	return s
}

//go:noinline
func Lookup(n *Node, k int) *Node { return n.M[k] }

//go:noinline
func LookupTwo(n *Node, k int) (*Node, bool) {
	p, ok := n.M[k]
	return p, ok
}

type Cur struct{ At, Before *Node }

//go:noinline
func (c Cur) Last() *Node { return c.Before }

//go:noinline
func (c *Cur) Now() *Node { return c.At }

// Large is a parameter in memory.
type Large struct{ A [3]*Node }

//go:noinline
func (l Large) At(i int) *Node { return l.A[i] }

// Set is loud, and Frame returns what is in its own frame.
//
//go:noinline
func Set(p **Node, n *Node) { *p = n }

//go:noinline
func Frame(n *Node) *Node {
	var t Cur
	Set(&t.At, n.Next)
	return t.At
}

//go:noinline
func Temp(n *Node) *Node {
	t := &Cur{At: n.Next}
	return t.Now()
}

// Mix returns one that it has made or a loan.
//
//go:noinline
func Mix(n *Node, own bool) *Node {
	if own {
		return New(n.V)
	}
	return n.Next
}

// Pick relies on one of three.
//
//go:noinline
func Pick(i int, a, b, c *Node) *Node {
	switch i {
	case 0:
		return a.Next
	case 1:
		return b.Next
	}
	return c
}

// Both calls lent functions that rely on two arguments.
//
//go:noinline
func Both(i int, a, b *Node) *Node { return First(Pick(i, a, b, b)) }

//go:noinline
func Even(n *Node, k int) *Node {
	if k == 0 {
		return n
	}
	return Odd(n.Next, k-1)
}

//go:noinline
func Odd(n *Node, k int) *Node {
	if k == 0 {
		return n
	}
	return Even(n.Next, k-1)
}

//go:noinline
func Cut(n *Node) { n.Next = nil }

//go:noinline
func CutAll(n *Node) {
	*n = Node{V: n.V}
}

// Quiet functions.

//go:noinline
func Sum(n *Node) (sum int) {
	for ; n != nil; n = n.Next {
		sum += n.V
	}
	return sum
}

//go:noinline
func Loaded(n *Node) int32 { return n.Flag.Load() }

// Functions that look quiet.

//go:noinline
func CopyInto(dst, src []*Node) int { return copy(dst, src) }

//go:noinline
func ClearList(l []*Node) { clear(l) }

//go:noinline
func AppendInPlace(l []*Node, n *Node) int { return len(append(l[:0], n)) }

//go:noinline
func Delete(m map[int]*Node, k int) { delete(m, k) }

//go:noinline
func Assign(dst, src *Node) { dst.Pair = src.Pair }

//go:noinline
func Either(l, r *Node, left bool) {
	p := &l.Next
	if !left {
		p = &r.Next
	}
	*p = nil
}

//go:noinline
func ThroughNew(n *Node) {
	t := new(struct{ p *Node })
	t.p = n
	t.p.Next = nil
}

//go:noinline
func Calls(f func()) { f() }

//go:noinline
func Unsafely(n *Node) {
	*(*unsafe.Pointer)(unsafe.Add(unsafe.Pointer(n), unsafe.Offsetof(n.Next))) = nil
}

//go:noinline
func Panics(n *Node, i int) int {
	if i > 0 {
		panic("quiet")
	}
	return n.V
}

// Generic functions.

type Box[T any] struct {
	P    *T
	Next *Box[T]
}

//go:noinline
func (b *Box[T]) Get() *T { return b.P }

//go:noinline
func Second[T any](b *Box[T]) *T { return b.Next.Get() }

//go:noinline
func Choose[T any](first bool, a, b T) T {
	if first {
		return a
	}
	return b
}

func Boxes[T any](a, b *T) *Box[T] { return &Box[T]{a, &Box[T]{b, nil}} }

// Used makes instances in this package.
func Used() int {
	x, y := 1, 2
	b := Boxes(&x, &y)
	n := Boxes(New(1), New(2))
	return *Second(b) + Second(n).V + Choose(true, New(3), New(4)).V + len(Choose(false, "a", "bc"))
}

// Embeds has a wrapper for Get.
type Embeds struct {
	pad int
	*Node
}

// Named returns the names of the callers.
//
//go:noinline
func Named(n *Node, names *[3]string) *Node {
	var pc [3]uintptr
	k := runtime.Callers(1, pc[:])
	frames := runtime.CallersFrames(pc[:k])
	for i := range k {
		f, _ := frames.Next()
		names[i] = f.Function
	}
	return n.Next
}

// inlined is a function that others inline.
func inlined(n *Node, names *[3]string) *Node { return Named(n, names).Next }

//go:noinline
func ViaInlined(n *Node, names *[3]string) *Node { return inlined(n, names) }
