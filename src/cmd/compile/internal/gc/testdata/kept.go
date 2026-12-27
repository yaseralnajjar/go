// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program prints storage after the function that allocated it has
// returned. A release of it would be wrong.
package main

import "unsafe"

type point struct{ x, y int }

func newPoint(n int) *point { return &point{n, n + 1} }

var kept *point

func keep(p *point) { kept = p }

func ignore(p *point) {}

func choose(n int) func(*point) {
	if n > 0 {
		return keep
	}
	return ignore
}

func chosen(n int) {
	p := newPoint(n)
	choose(n)(p)
}

// The conversion makes a difference: the analysis of a function that uses
// package unsafe is less precise.
func chosenUnsafe(n int) uint64 {
	f := float64(n)
	p := newPoint(n)
	choose(n)(p)
	return *(*uint64)(unsafe.Pointer(&f))
}

func one(yield func(int) bool) { yield(1) }

func fail(p *point) {
	if p.x > 0 {
		panic("fail")
	}
}

// The function returns the first point, because a deferred call stops the
// panic. The defer statement is in the body of a range over a function.
func recovered(n int) (r *point) {
	for range one {
		defer func() { recover() }()
	}
	p := newPoint(n)
	r = p
	p.y++ // p is still the owner
	p = newPoint(n + 10)
	fail(p)
	r = p
	return r
}

var ints []int64

// The same, but what fails is an allocation of a constant size.
func tooLarge(n int) (r *point) {
	defer func() { recover() }()
	p := newPoint(n)
	r = p
	p.y++
	p = nil
	ints = make([]int64, 1<<60)
	r = nil
	return r
}

type counts map[int]int

func newCounts(n int) counts {
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	return m
}

func (m counts) print(name string) {
	total := 0
	for k, x := range m {
		total += k + 2*x
	}
	println(name, len(m), total)
}

var keptMap counts

func keepMap(m counts) { keptMap = m }

func chooseMap(n int) func(counts) {
	if n > 0 {
		return keepMap
	}
	return func(counts) {}
}

func mapInGlobal(n int) {
	m := newCounts(n)
	chooseMap(n)(m)
	m = make(counts)
	chooseMap(-n)(m)
}

// The function returns the map of an earlier iteration.
func lastMap(n int) (last counts) {
	for i := range n {
		m := newCounts(i * 3)
		if i == n/2 {
			last = m
		}
	}
	return last
}

func nextMap(m counts, n int) (counts, bool) {
	if n%2 == 0 {
		return m, true
	}
	return newCounts(n), false
}

func sameMap(n int) counts {
	m := newCounts(n)
	for i := range 4 {
		m, _ = nextMap(m, 2*i)
	}
	return m
}

// What a map has in it may be in use after the map is gone. Small and large
// elements are in different places.
func fromMap(n int) (*point, [40]int, string) {
	m := map[int]*point{}
	large := make(map[string][40]int)
	for i := range n {
		m[i] = newPoint(i)
		large[string(rune('a'+i))+" key of the map"] = [40]int{i, 39: i}
	}
	for k, x := range large {
		if x[39] == n-1 {
			return m[n-2], x, k
		}
	}
	return nil, [40]int{}, ""
}

func mapInMap(n int) map[string]counts {
	m := make(map[string]counts)
	for i := range n {
		m[string(rune('a'+i))] = newCounts(i)
	}
	return m
}

func mapInSlice(n int) (list []map[int]int) {
	for i := range n {
		m := map[int]int{i: n}
		list = append(list, m)
	}
	return list
}

func mapInClosure(n int) func() int {
	m := newCounts(n)
	return func() int { m[len(m)]++; return len(m) }
}

func mapInAny(n int) (x, y any) {
	m := newCounts(n)
	x = m
	y = struct{ m counts }{m}
	return x, y
}

func mapInGoroutine(n int) chan int {
	c := make(chan int)
	start := make(chan bool)
	m := make(map[int]int)
	go func() {
		<-start
		for i := range n {
			m[i]++
		}
		c <- len(m)
	}()
	m[-1]++
	start <- true
	return c
}

// The caller gets the map from a recovered function. The defer statement that
// releases the other maps comes first.
func recoveredMap(n int) (r counts) {
	defer func() { recover() }()
	other := make(counts, n)
	m := newCounts(n)
	r = m
	other[n] = n
	m = newCounts(n + 1)
	fail(newPoint(len(m)))
	return m
}

// An iterator that is in use when the map grows and is cleared.
func iterated(n int) (total int) {
	m := map[int]int{}
	for i := range n {
		m[i] = 1
	}
	for k := range m {
		if k < n {
			total++
		}
		if total == 1 {
			for i := range 30 * n {
				m[n+i] = 1
			}
		}
	}
	for range m {
		clear(m)
	}
	return total + len(m)
}

// Each map is in use until the next one is there, without a loop statement.
func previousMap(n int) (total int) {
	i := 0
	var last counts
again:
	m := counts{i: n}
	for j := range 10*i + 9 {
		m[j]++
	}
	total += last[i-1] + 100*len(last)
	last = m
	if i++; i < n {
		goto again
	}
	return total
}

func three(yield func(int) bool) {
	for i := range 3 {
		if !yield(i) {
			return
		}
	}
}

// The deferred calls are in the body of a range over a function, and use the
// maps when the statements of this function are done.
func mapInRangeDefer(n int) (total int) {
	m := make(map[int]int)
	for x := range three {
		o := map[int]int{x: n}
		defer func() {
			for i := range 100 * (x + 1) {
				m[i]++
				o[i]++
			}
			total += len(m) + o[x]
		}()
	}
	m[n] = n
	return len(m)
}

func deep(n int) (sum int) {
	var frame [128]int
	if n > 0 {
		sum = deep(n - 1)
	}
	return sum + frame[n&127]
}

// The slots of the map are in the frame, but not its large elements. The stack
// moves while the map is in use, and before the release.
func movedMap(n int) (total int) {
	for i := range n {
		m := make(map[int][40]int)
		for j := range i {
			m[j] = [40]int{39: j}
		}
		deep(100 << i)
		for _, x := range m {
			total += x[39]
		}
		delete(m, 1)
		m[50] = [40]int{}
	}
	return total
}

// A pointer to an element keeps the elements, but not the map.

//go:noescape
//go:linkname mapaccess2 runtime.mapaccess2
func mapaccess2(typ, m, key unsafe.Pointer) (elem unsafe.Pointer, ok bool)

func elemIn(m any, key int) *int {
	x := (*struct{ typ, data unsafe.Pointer })(unsafe.Pointer(&m))
	p, _ := mapaccess2(x.typ, x.data, unsafe.Pointer(&key))
	return (*int)(p)
}

func keepOther(n int) {
	keptMap = make(counts)
	for i := range n {
		keptMap[-1-i] = -1
	}
}

func insideMap(n int) int {
	m := newCounts(n)
	p := elemIn(m, n-1)
	keepOther(n)
	return *p
}

func returnInside(n int) *int {
	m := newCounts(n)
	return elemIn(m, n-1)
}

// The map is in the frame, its elements are not.
func returnInsideFrame(n int) *int {
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	return elemIn(m, n-1)
}

func insideFirst(n int) (total int) {
	var first *int
	for i := range 4 {
		m := make(counts)
		for j := range n {
			m[j] = i*n + j
		}
		if first == nil {
			first = elemIn(m, n-1)
		}
		total += *first
	}
	return total
}

// The start of a small map as package internal/runtime/maps has it, and its
// only group.
type mapHeader struct {
	used, seed uint64
	group      *mapGroup
}

type mapGroup struct {
	ctrl  uint64
	slots [8]struct{ key, elem int }
}

func (h *mapHeader) elem(i int) *int { return &h.group.slots[i].elem }

func headerOf(m any) *mapHeader {
	return (*struct {
		typ  unsafe.Pointer
		data *mapHeader
	})(unsafe.Pointer(&m)).data
}

func insideGroup(n int) int {
	m := newCounts(n)
	p := headerOf(m).elem(n - 1)
	keepOther(n)
	return *p
}

var keptElem *int

func keepElem(m any, i int) { keptElem = headerOf(m).elem(i) }

func insideGlobal(n int) {
	m := newCounts(n)
	keepElem(m, n-1)
}

func keepLarge(m any, key int) { keptElem = elemIn(m, key) }

func insideGlobalFrame(n int) {
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	keepLarge(m, n-1)
}

// Here the types do not say that x is a map.
func countsIn(n int) any { return newCounts(n) }

func insideAny(n int) {
	x := countsIn(n)
	keepElem(x, n-1)
}

func insideReturned(n int) any {
	x := countsIn(n)
	keepElem(x, n-1)
	return x
}

func insideMaps() {
	println("insideMap", insideMap(5), insideMap(50))
	p, q := returnInside(5), returnInside(50)
	keepOther(5)
	keepOther(50)
	println("returnInside", *p, *q)
	p = returnInsideFrame(50)
	keepOther(50)
	println("returnInsideFrame", *p)
	println("insideFirst", insideFirst(50))
	println("insideGroup", insideGroup(5))
	insideGlobal(6)
	keepOther(6)
	println("insideGlobal", *keptElem)
	insideAny(6)
	keepOther(6)
	println("insideAny", *keptElem)
	insideReturned(6)
	keepOther(6)
	println("insideReturned", *keptElem)
	insideGlobalFrame(50)
	keepOther(50)
	println("insideGlobalFrame", *keptElem)
}

func maps() {
	insideMaps()
	println("previousMap", previousMap(6))
	println("mapInRangeDefer", mapInRangeDefer(4))
	println("movedMap", movedMap(8))
	mapInGlobal(20)
	keptMap.print("mapInGlobal")
	lastMap(9).print("lastMap")
	sameMap(30).print("sameMap")
	p, large, key := fromMap(20)
	println("fromMap", p.x, p.y, large[0], large[39], key)
	m := mapInMap(12)
	m["l"].print("mapInMap")
	list := mapInSlice(10)
	println("mapInSlice", list[3][3], list[9][9], len(list[0]))
	f := mapInClosure(10)
	println("mapInClosure", f(), f())
	x, y := mapInAny(11)
	x.(counts).print("mapInAny")
	y.(struct{ m counts }).m.print("mapInAny")
	println("mapInGoroutine", <-mapInGoroutine(20))
	recoveredMap(13).print("recoveredMap")
	println("iterated", iterated(7), iterated(70))
}

func main() {
	maps()
	chosen(7)
	println("chosen", kept.x, kept.y)
	bits := chosenUnsafe(8)
	println("chosenUnsafe", kept.x, kept.y, bits)
	p := recovered(9)
	println("recovered", p.x, p.y)
	p = tooLarge(10)
	println("tooLarge", p.x, p.y)
}
