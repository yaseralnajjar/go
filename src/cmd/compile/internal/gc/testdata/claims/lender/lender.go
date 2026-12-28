// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package lender has functions whose results are loans, and some that look as if
// they were.
package lender

import (
	"runtime"
	"sync"
	"sync/atomic"
)

type Node struct {
	Next *Node
	Kids [2]*Node
	V    int
	Name string
	Any  any
	List []*Node

	mu     sync.Mutex
	atomic atomic.Pointer[Node]
}

var Top *Node

//go:noinline
func New(v int) *Node { return &Node{V: v} }

// Chain returns a list of n nodes.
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

//go:noinline
func Second(n *Node) *Node { return First(First(n)) }

//go:noinline
func Same(n *Node) *Node { return n }

//go:noinline
func Pick(left bool, m, n *Node) *Node {
	if left {
		return m.Next
	}
	return n
}

//go:noinline
func Global() *Node { return Top.Next }

// Fields returns what an interface, a string, and a slice refer to.
//
//go:noinline
func Fields(n *Node) (any, string, []*Node) { return n.Any, n.Name, n.List }

// Mixed returns a loan and a claim.
//
//go:noinline
func Mixed(n *Node) (lent, fresh *Node) { return n.Next, New(n.V + 1) }

// Take returns a node that n has given up.
//
//go:noinline
func Take(n *Node) *Node {
	p := n.Next
	n.Next = nil
	return p
}

// Locked returns a node that n can give up as soon as the mutex is free.
//
//go:noinline
func Locked(n *Node) *Node {
	n.mu.Lock()
	p := n.Next
	n.mu.Unlock()
	return p
}

//go:noinline
func Clear(n *Node) {
	n.mu.Lock()
	n.Next = nil
	n.mu.Unlock()
}

//go:noinline
func (n *Node) SetAtomic(p *Node) { n.atomic.Store(p) }

//go:noinline
func (n *Node) Atomic() *Node { return n.atomic.Load() }

// OwnTable returns a node from a table that is in its own frame if the caller has
// none, as reflect.Select does.
//
//go:noinline
func OwnTable(table []*Node, v int) *Node {
	if table == nil {
		table = make([]*Node, 1, 4)
	}
	table[0] = New(v)
	return table[0]
}

// Last does not know what it returns itself.
//
//go:noinline
func Last(n *Node) *Node {
	if n.Next == nil {
		return n
	}
	return Last(n.Next)
}

// Switch has a table of its own for the cases.
//
//go:noinline
func Switch(n *Node, i int) *Node {
	switch i {
	case 0:
		return n
	case 1:
		return n.Next
	case 2:
		return n.Next.Next
	case 3:
		return n.Kids[0]
	case 4:
		return n.Kids[1]
	case 5:
		return n.Next.Kids[0]
	case 6:
		return n.Next.Kids[1]
	case 7:
		return n.Next.Next.Next
	case 8:
		return Top
	case 9:
		return nil
	}
	panic("no such case")
}

type Box[T any] struct{ p *T }

func NewBox[T any](v T) *Box[T] { return &Box[T]{&v} }

//go:noinline
func (b *Box[T]) Get() *T { return b.p }

//go:noinline
func Apply[T any](b *Box[T], f func(*T) *T) *T { return f(b.Get()) }

type Getter interface{ Get() *Node }

//go:noinline
func (n *Node) Get() *Node { return n.Next }

// Caller returns the name of the function that calls it, and a loan.
//
//go:noinline
func Caller(n *Node, name *string) *Node {
	pc, _, _, _ := runtime.Caller(1)
	*name = runtime.FuncForPC(pc).Name()
	return n.Next
}

// Named returns a loan and its own name.
//
//go:noinline
func Named(n *Node, name *string) *Node { return Caller(n, name).Next }

// Sum ends no loans.
//
//go:noinline
func Sum(n *Node) (sum int) {
	for ; n != nil; n = n.Next {
		sum += n.V
	}
	return sum
}

// Rebuild ends no loans either, but makes objects that share others with n and
// gives them up.
//
//go:noinline
func Rebuild(n *Node) int {
	var first *Node
	for p := n; p != nil; p = p.Next {
		first = &Node{Next: first, Kids: [2]*Node{p, p.Next}, V: p.V}
	}
	return Sum(first)
}
