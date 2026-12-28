// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Tables checks maps: growth, deletion, overwriting, and iteration that ends
// early or sees changes.
package main

import (
	"maps"
	"strconv"

	"progs/live"
)

type item struct{ v int }

type large struct {
	p    *item
	name string
	pad  [20]int // makes the map store a pointer to the element
}

type key struct {
	name string
	n    int
}

type holder struct{ m map[string]*item }

//go:noinline
func newItem(v int) *item { return &item{v} }

//go:noinline
func fill(n int) map[string]*item {
	m := make(map[string]*item)
	for i := range n {
		m[strconv.Itoa(i)] = newItem(i)
	}
	return m
}

func sum(m map[string]*item) (n int) {
	for _, p := range m {
		n += p.v
	}
	return n
}

// first leaves the iteration at once.
//
//go:noinline
func first(m map[string]*item) *item {
	for _, p := range m {
		return p
	}
	return nil
}

// replace gives up the map while it iterates over it.
//
//go:noinline
func (h *holder) replace() (n int) {
	for _, p := range h.m {
		h.m = nil
		live.Churn()
		n += p.v
	}
	return n
}

// grow adds elements while it iterates, so the tables change below the
// iterator.
//
//go:noinline
func grow(m map[string]*item) int {
	n, found := len(m), 0
	for k := range m {
		if len(k) < 4 {
			found++
			for j := range 4 {
				m["new"+k+strconv.Itoa(j)] = newItem(1)
			}
		}
	}
	live.Churn()
	live.Check(found == n, "old elements during growth")
	return sum(m)
}

func round(i int) {
	const total = 100 * 99 / 2
	m := fill(100)
	live.Churn()
	live.Check(len(m) == 100 && sum(m) == total, "growth")

	p := m["42"]
	for j := range 50 {
		delete(m, strconv.Itoa(j))
	}
	live.Churn()
	live.Check(p.v == 42 && len(m) == 50 && m["42"] == nil, "element after its deletion")

	for k := range m {
		m[k] = newItem(1)
	}
	live.Churn()
	live.Check(sum(m) == 50, "overwritten elements")

	q := first(m)
	m = nil
	live.Churn()
	live.Check(q.v == 1, "element after the map")

	small := fill(5)
	q = first(small)
	clear(small)
	live.Churn()
	live.Check(q.v < 5 && len(small) == 0, "clear")

	h := &holder{fill(3)}
	live.Check(h.replace() == 3, "map that goes away during iteration")
	h.m = fill(60)
	live.Check(h.replace() == 60*59/2, "large map that goes away during iteration")
	live.Check(grow(fill(7)) == 21+28, "growth during iteration")

	big := map[key]large{}
	for j := range 30 {
		big[key{strconv.Itoa(j), j}] = large{p: newItem(j), name: strconv.Itoa(j + 1000)}
	}
	l := big[key{"7", 7}]
	delete(big, key{"7", 7})
	big[key{"8", 8}] = large{}
	live.Churn()
	_, ok := big[key{"7", 7}]
	live.Check(l.p.v == 7 && l.name == "1007" && !ok && big[key{"9", 9}].p.v == 9, "large elements")

	groups := map[int][]*item{}
	for j := range 40 {
		groups[j%4] = append(groups[j%4], newItem(j))
	}
	nested := map[string]map[string]*item{"a": fill(3), "b": fill(20)}
	nested["a"]["x"] = groups[3][9]
	copied := maps.Clone(nested["b"])
	delete(nested, "b")
	groups = nil
	live.Churn()
	live.Check(nested["a"]["x"].v == 39 && sum(copied) == 190, "maps in maps")

	byPointer := map[*item]*item{}
	for j := range 20 {
		n := newItem(j)
		byPointer[n] = n
	}
	live.Churn()
	n := 0
	for k, v := range byPointer {
		n += k.v
		delete(byPointer, k)
		live.Check(k == v, "pointer as a key")
	}
	live.Check(n == 190 && len(byPointer) == 0, "delete during iteration")

	byAny := map[any]any{i: newItem(i), strconv.Itoa(i): "text", 1.5: nil}
	live.Churn()
	live.Check(byAny[i].(*item).v == i && byAny[strconv.Itoa(i)] == "text", "interfaces as keys")
}

func main() { live.Main("tables", round) }
