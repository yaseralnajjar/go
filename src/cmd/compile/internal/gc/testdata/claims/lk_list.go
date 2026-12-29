// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_list shows what a list of package container/list leaves behind, and which
// of its references are in cycles.
package main

import (
	"container/list"
	"fmt"
	"reflect"

	"progs/live"
	"progs/lk_graph"
)

type entry struct {
	key   string
	value int
}

var last uintptr

//go:noinline
func fill(n int) {
	l := list.New()
	for i := range n {
		l.PushFront(&entry{fmt.Sprint("key", i), i})
	}
	l.Remove(l.Back())
	l.MoveToFront(l.Back())
	live.Check(l.Len() == n-1 && l.Front().Value.(*entry).value == 1, "list")
	last = reflect.ValueOf(l).Pointer()
}

func main() {
	fill(4)
	before := lk_graph.Live()
	for range 100 {
		fill(4)
	}
	fmt.Printf("%.2f objects for each list of 3 elements\n", float64(lk_graph.Live()-before)/100)
	for i, cut := range [][]string{
		{},
		{"list.Element.prev"},
		{"list.Element.list", "list.List.root.prev"},
		{"list.Element.prev", "list.List.root.prev"},
		{"list.Element.prev", "list.List.root.prev", "list.List.root.next"},
	} {
		fill(4)
		g := &lk_graph.Graph{}
		g.Add(last, reflect.TypeFor[list.List]())
		if i == 0 {
			g.Print()
			continue
		}
		slots := g.Slots(cut)
		g = nil
		fmt.Printf("  cut %v: %d fields, frees %d objects\n", cut, len(slots), lk_graph.Cut(slots))
	}
}
