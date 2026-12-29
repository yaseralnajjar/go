// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Syncmap checks sync.Map. The nodes of its tree refer to the node above them,
// so a map that is dropped leaves its tree behind unless these links do not
// count.
package main

import (
	"strconv"
	"sync"

	"progs/live"
)

type item struct{ v int }

func round(i int) {
	var m sync.Map
	var wg sync.WaitGroup
	for j := range 3 {
		wg.Go(func() {
			for k := range 40 {
				p, _ := m.LoadOrStore(strconv.Itoa(k), &item{k})
				live.Check(p.(*item).v == k, "LoadOrStore")
				if k%3 == j {
					m.Swap(strconv.Itoa(k), &item{k})
				}
			}
		})
	}
	wg.Wait()

	x, ok := m.LoadAndDelete("7")
	live.Churn()
	live.Check(ok && x.(*item).v == 7, "LoadAndDelete")
	_, ok = m.Load("7")
	live.Check(!ok, "deleted element")

	n := 0
	m.Range(func(k, v any) bool {
		m.Delete(k)
		live.Churn()
		n += v.(*item).v
		return true
	})
	live.Check(n == 40*39/2-7, "Range")

	m.Store("a", &item{i})
	x, _ = m.Load("a")
	m.Clear()
	live.Churn()
	live.Check(x.(*item).v == i, "element after Clear")
}

func main() {
	live.Open("syncmap", "links from the nodes of a tree to the node above", round)
}
