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

// The interface has a method, and the callee does not convert it.

type printer interface{ print(string) }

func printerElem(x printer, i int) *int {
	return (*[2]*mapHeader)(unsafe.Pointer(&x))[1].elem(i)
}

func insidePrinter(n int) int {
	m := newCounts(n)
	p := printerElem(m, n-1)
	keepOther(n)
	return *p
}

func insideClosure(n int) int {
	m := newCounts(n)
	f := func() *mapGroup { return headerOf(m).group }
	g := f()
	f = nil
	keepOther(n)
	return g.slots[n-1].elem
}

// The type of the function that runs does not say that its operand is a map.
func insideConverted(n int) int {
	f := (*mapHeader).elem
	elem := *(*func(counts, int) *int)(unsafe.Pointer(&f))
	p := elem(newCounts(n), n-1)
	keepOther(n)
	return *p
}

// The following maps are in the frame. They are too large for one group, so their
// tables are not.

type largeHeader struct {
	used, seed uint64
	tables     **mapTable
}

type mapTable struct {
	used, capacity, growthLeft uint16
	localDepth                 uint8
	index                      int
	group                      *mapGroup // the first one
}

func tableOf(m any) *mapTable {
	return *(*largeHeader)(unsafe.Pointer(headerOf(m))).tables
}

func (g *mapGroup) sum() (total int) {
	for _, x := range g.slots {
		total += x.elem
	}
	return total
}

// The function returns the pointer because a deferred call stops the panic.
func insideRecovered(n int) (g *mapGroup, sum int) {
	defer func() { recover() }()
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	g = tableOf(m).group
	sum = g.sum()
	fail(newPoint(len(m)))
	return nil, 0
}

func insideGoto(n int) bool {
	var last *mapGroup
	i, sum, ok := 0, 0, true
again:
	m := make(counts)
	for j := range n {
		m[j] = i*n + j
	}
	if last != nil {
		ok = ok && last.sum() == sum
	}
	last = tableOf(m).group
	sum = last.sum()
	if i++; i < 4 {
		goto again
	}
	return ok
}

func insideCaptured(n int) bool {
	var last *mapGroup
	sum, ok := 0, true
	for i := range 4 {
		m := make(counts)
		for j := range n {
			m[j] = i*n + j
		}
		f := func() {
			if last != nil {
				ok = ok && last.sum() == sum
			}
			last = tableOf(m).group
		}
		f()
		sum = last.sum()
	}
	return ok
}

// The pointer is in use when the statement that makes the map runs again.
func insideLiteral(n int) bool {
	var last *mapGroup
	sum, ok := 0, true
	for i := range 4 {
		g := tableOf(counts{n: i, n + 1: i, n + 2: i, n + 3: i, n + 4: i, n + 5: i, n + 6: i, n + 7: i, n + 8: i, n + 9: i}).group
		if last != nil {
			ok = ok && last.sum() == sum
		}
		last = g
		sum = g.sum()
	}
	return ok
}

// The type of the pointer that a callee returns does not show that it has used
// package unsafe.

func groupElem(m any, i int) *int { return headerOf(m).elem(i) }

func returnElem(n int) *int {
	m := newCounts(n)
	return groupElem(m, n-1)
}

func returnElemAny(n int) any {
	m := newCounts(n)
	return groupElem(m, n-1)
}

type mapBox struct{ m counts }

func boxElem(b *mapBox, i int) *int { return headerOf(b.m).elem(i) }

func returnBoxElem(n int) *int {
	b := mapBox{newCounts(n)}
	return boxElem(&b, n-1)
}

type anyBox struct{ x any }

func anyBoxElem(b *anyBox, i int) *int { return headerOf(b.x).elem(i) }

func returnAnyBoxElem(n int) *int {
	b := anyBox{countsIn(n)}
	return anyBoxElem(&b, n-1)
}

// The callee that finds the tables has only honest types, and so has the function
// that returns what it has found.

type headerBox struct{ h *mapHeader }

func (b *headerBox) set(m *mapBox) { b.h = headerOf(m.m) }

func (b *headerBox) elem(i int) *int { return &b.h.group.slots[i].elem }

func headerBoxElem(m *mapBox, i int) *int {
	var b headerBox
	b.set(m)
	return b.elem(i)
}

func returnHeaderBoxElem(n int) *int {
	m := mapBox{newCounts(n)}
	return headerBoxElem(&m, n-1)
}

// The callee stores the pointer.
func setElem(to **int, m any, i int) { *to = groupElem(m, i) }

func returnSetElem(n int) (p *int) {
	setElem(&p, newCounts(n), n-1)
	return p
}

func groupIn(m any) *mapGroup { return tableOf(m).group }

func returnGroupElem(n int) *int {
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	return &groupIn(m).slots[0].elem
}

func insideLast(n int) (ok bool) {
	var last *mapGroup
	sum := 0
	ok = true
	for i := range 4 {
		m := make(counts)
		for j := range n {
			m[j] = i*n + j
		}
		if last != nil {
			ok = ok && last.sum() == sum
		}
		last = groupIn(m)
		sum = last.sum()
	}
	return ok
}

func recoveredGroup(n int) (g *mapGroup, sum int) {
	defer func() { recover() }()
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	g = groupIn(m)
	sum = g.sum()
	fail(newPoint(len(m)))
	return nil, 0
}

// A slice refers to the map.

func sliceElem(h []mapHeader, i int) *int { return h[0].elem(i) }

func insideSlice(n int) int {
	m := newCounts(n)
	p := sliceElem(unsafe.Slice(headerOf(m), 1), n-1)
	keepOther(n)
	return *p
}

func insideSlices(n int) (total int) {
	var g *mapGroup
	for i := range 4 {
		m := newCounts(n + i)
		h := unsafe.Slice(headerOf(m), 1)
		if g == nil {
			g = h[0].group
		}
		total += g.slots[n-1].elem
	}
	return total
}

func insideCopy(n int) int {
	h := make([]mapHeader, 1)
	copy(h, unsafe.Slice(headerOf(newCounts(n)), 1))
	keepOther(n)
	return h[0].group.slots[n-1].elem
}

// The call that creates the map returns it as something else, and the caller of
// mapAndGroup gets it back as a map.

func newHeader(n int) *mapHeader { return headerOf(newCounts(n)) }

func mapOf(h *mapHeader) any { return *(*counts)(unsafe.Pointer(&h)) }

func mapAndGroup(n int) (any, *mapGroup) {
	h := newHeader(n)
	return mapOf(h), h.group
}

func insideResult(n int) int {
	_, g := mapAndGroup(n)
	keepOther(n)
	return g.slots[n-1].elem
}

func disguisedMaps() {
	p, x, q, r, s, t := returnElem(5), returnElemAny(5), returnBoxElem(5), returnAnyBoxElem(5), returnHeaderBoxElem(5), returnSetElem(5)
	keepOther(5)
	keepOther(5)
	println("returnElem", *p, *x.(*int))
	println("returnBoxElem", *q, *r, *s)
	println("returnSetElem", *t)
	p = returnGroupElem(50)
	want := *p
	keepOther(50)
	println("returnGroupElem", *p == want, 0 <= want && want < 50)
	println("insideLast", insideLast(50))
	g, sum := recoveredGroup(50)
	keepOther(50)
	println("recoveredGroup", g.sum() == sum)
	println("insideSlice", insideSlice(5), insideSlices(4))
	println("insideCopy", insideCopy(5))
	println("insideResult", insideResult(5))
}

func insideMaps() {
	disguisedMaps()
	println("insidePrinter", insidePrinter(5))
	println("insideClosure", insideClosure(5))
	println("insideConverted", insideConverted(5))
	g, sum := insideRecovered(50)
	keepOther(50)
	println("insideRecovered", g.sum() == sum)
	println("insideGoto", insideGoto(50))
	println("insideCaptured", insideCaptured(50))
	println("insideLiteral", insideLiteral(3))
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

// The following functions return new storage, or what kept refers to, and say which
// of them it is. What they say after one call does not hold after the next one.

func keptOr(n int) *point {
	if n%2 == 0 {
		return kept
	}
	return newPoint(n)
}

func relayed(n int) *point { return keptOr(n) }

// The deferred call returns something else than the function.
func relayedDeferred(n int, total *int) (p *point) {
	defer func() { *total += keptOr(n + 1).x }()
	return keptOr(n)
}

// The function returns after a panic if n is even.
func relayedRecovered(n int) (p *point) {
	defer func() { recover() }()
	p = keptOr(n)
	fail(newPoint(1 - n%2))
	return p
}

// The same, but nothing else says anything between two calls.
func recoveredOr(n int) (p *point) {
	defer func() { recover() }()
	if n%2 == 0 {
		p = kept
		fail(p)
	}
	return newPoint(n)
}

func olderAfterPanic(n int) (total int) {
	for i := range n {
		total += recoveredOr(i).x
	}
	return total
}

func twice(n int) (p, q *point) {
	p = keptOr(n)
	return p, p
}

func inner(n int) (*point, *int) {
	p := keptOr(n)
	return p, &p.y
}

func innerFirst(n int) (*int, *point) {
	p := keptOr(n)
	return &p.y, p
}

func ownOrKept(n int) (p, q *point) {
	if n%2 == 0 {
		return kept, newPoint(n)
	}
	return newPoint(n), kept
}

func olderResults(n int) (total int) {
	for i := range n {
		total += keptOr(i).x + relayed(i).x + relayedDeferred(i, &total).x + relayedRecovered(i).x
		p, q := ownOrKept(i)
		total += p.x + q.x
	}
	return total
}

// Only one of the results is in use when the other allocations take place.
func relatedResults(n int) (total int) {
	for i := range n {
		a, p := twice(i)
		b, y := inner(i)
		z, c := innerFirst(i)
		q, d := twice(i)
		total += a.x + b.x + c.x + d.x
		a, b, c, d = nil, nil, nil, nil
		keepOther(i)
		for j := range 10 {
			total += newPoint(-j).x
		}
		total += p.x + *y + *z + q.x
	}
	return total
}

// All calls are done before the function uses one of the results.
func resultsTogether(n int) (total int) {
	for i := range n {
		p, q, r := keptOr(i), keptOr(i+1), relayed(i+2)
		total += p.x + q.x*2 + r.x*3
	}
	return total
}

var keptAny any

// The caller gets a pointer into the tables, too.
func openedOr(n int) (x any, p *int) {
	if n == 0 {
		return keptAny, headerOf(keptAny).elem(6)
	}
	x = countsIn(n)
	return x, headerOf(x).elem(n - 1)
}

func insideOpenedOr(n int) int {
	x, p := openedOr(n)
	total := len(x.(counts))
	x = nil
	keepOther(6)
	return total*10 + *p
}

// Here only this function knows about the pointer. So it must not tell the caller
// that the map is new, because the caller would release the tables.
func insideReturnedOr(n int) any {
	if n == 0 {
		return keptAny
	}
	x := countsIn(n)
	keepElem(x, n-1)
	return x
}

func lenReturnedOr(n int) int { return len(insideReturnedOr(n).(counts)) }

// The first result is a pointer into the tables, so the caller takes it for the
// owner of the map.
func groupAndMap(n int) (*mapGroup, counts) {
	m := newCounts(n)
	return groupOf(m), m
}

func groupOf(m any) *mapGroup { return headerOf(m).group }

var keptCounts counts

func groupAndMapOr(n int) (*mapGroup, counts) {
	if n == 0 {
		return groupOf(keptCounts), keptCounts
	}
	return groupAndMap(n)
}

func returnGrouped(n int) counts {
	g, m := groupAndMapOr(n)
	if g.slots[0].elem != 0 {
		return nil
	}
	return m
}

// All of a map but its tables.
type fullHeader struct {
	mapHeader
	dirLen                    int
	depth, shift, writing, ts uint8
	clearSeq                  uint64
}

// The new map has the tables of m.
func cloneOr(m counts, n int) counts {
	if n == 0 {
		return keptCounts
	}
	h := new(fullHeader)
	*h = *(*fullHeader)(unsafe.Pointer(headerOf(m)))
	return *(*counts)(unsafe.Pointer(&h))
}

func returnCloned(n int) counts {
	m := newCounts(n)
	if len(cloneOr(m, n)) != n {
		return nil
	}
	return m
}

func countsOr(n int) counts {
	if n == 0 {
		return keptCounts
	}
	return newCounts(n)
}

// The interface has the same pointer, but the type of a header.
func headerIn(m any) any {
	var x any = mapHeader{}
	*(*unsafe.Pointer)(unsafe.Pointer(&m)) = *(*unsafe.Pointer)(unsafe.Pointer(&x))
	return m
}

// This function does not show in any way that it gets a pointer into the tables.
func insideAsserted(n int) *mapGroup { return headerIn(countsOr(n)).(mapHeader).group }

// Here the caller gives the new map the tables of another one.
func returnReplaced(n int) counts {
	m, x := newCounts(n), countsOr(1)
	*headerOf(x) = *headerOf(m)
	if len(x) != n {
		return nil
	}
	return m
}

// In the following functions there is only new storage.

func elemAndMap(n int) (*int, counts) {
	m := newCounts(n)
	return groupElem(m, n-1), m
}

func returnElemAndMap(n int) counts {
	p, m := elemAndMap(n)
	m[0] = *p - *p
	return m
}

func elemAnyAndMap(n int) (any, counts) {
	m := newCounts(n)
	return groupElem(m, n-1), m
}

func returnElemAnyAndMap(n int) counts {
	x, m := elemAnyAndMap(n)
	p := x.(*int)
	m[0] = *p - *p
	return m
}

func groupAndAny(n int) (*mapGroup, any) {
	m := newCounts(n)
	return groupOf(m), m
}

func returnGroupAndAny(n int) counts {
	g, x := groupAndAny(n)
	if g.slots[0].elem != 0 {
		return nil
	}
	return x.(counts)
}

// These functions copy the header of a map in several ways.

func returnCopied(n int) counts {
	a, b := newCounts(n), newCounts(1)
	*headerOf(b) = *headerOf(a)
	if len(b) != n {
		return nil
	}
	return a
}

func copyHeader(to, from *mapHeader) { *to = *from }

func returnCopiedByCallee(n int) counts {
	a, b := newCounts(n), newCounts(1)
	copyHeader(headerOf(b), headerOf(a))
	if len(b) != n {
		return nil
	}
	return a
}

func returnCopiedToFrame(n int) counts {
	a := newCounts(n)
	b := make(counts)
	for i := range n {
		b[i] = i
	}
	*(*fullHeader)(unsafe.Pointer(headerOf(b))) = *(*fullHeader)(unsafe.Pointer(headerOf(a)))
	if len(b) != n {
		return nil
	}
	return a
}

func cloneAny(m any) any {
	h := new(fullHeader)
	*h = *(*fullHeader)(unsafe.Pointer(headerOf(m)))
	var x any = counts(nil)
	(*[2]unsafe.Pointer)(unsafe.Pointer(&x))[1] = unsafe.Pointer(h)
	return x
}

func returnClonedAny(n int) counts {
	a := newCounts(n)
	if len(cloneAny(a).(counts)) != n {
		return nil
	}
	return a
}

// The caller provides the new header, and only a callee knows what it is.
func asCounts(h *fullHeader) any {
	var x any = counts(nil)
	(*[2]unsafe.Pointer)(unsafe.Pointer(&x))[1] = unsafe.Pointer(h)
	return x
}

func newAsCounts(from any) any {
	h := new(fullHeader)
	copyHeader(&h.mapHeader, headerOf(from))
	return asCounts(h)
}

func returnAsCounts(n int) counts {
	a := newCounts(n)
	if len(newAsCounts(a).(counts)) != n {
		return nil
	}
	return a
}

// The pointer has the type of a pointer to a variable, and the variable gets its
// map later.
func headerIn2(m *counts) **mapHeader { return (**mapHeader)(unsafe.Pointer(m)) }

func insideVariable(n int) *mapGroup {
	var m counts
	h := headerIn2(&m)
	m = newCounts(n)
	return (*h).group
}

// A call returns the map as a channel.

func chanOf(m counts) chan int { return *(*chan int)(unsafe.Pointer(&m)) }

func newChan(n int) chan int { return chanOf(newCounts(n)) }

func chanAndGroup(n int) (any, *mapGroup) {
	c := newChan(n)
	m := *(*counts)(unsafe.Pointer(&c))
	return m, headerOf(m).group
}

func insideChan(n int) *mapGroup {
	_, g := chanAndGroup(n)
	return g
}

// The runtime stores pointers into the tables in the iterator.

type mapIter struct {
	key, elem *int
	typ, it   unsafe.Pointer
}

//go:noescape
//go:linkname mapiterinit runtime.mapiterinit
func mapiterinit(typ unsafe.Pointer, m counts, it *mapIter)

func insideIter(n int) bool {
	var it mapIter
	m := newCounts(n)
	mapiterinit(*(*unsafe.Pointer)(unsafe.Pointer(&[]any{m}[0])), m, &it)
	n = len(m)
	keepOther(n)
	return *it.key == *it.elem && 0 <= *it.key && *it.key < n
}

// The interface is in a struct, or of the type of a type parameter.

type holder struct{ x any }

func held(n int) holder { return holder{newCounts(n)} }

func insideHeld(n int) *mapGroup {
	h := held(n)
	return groupOf(h.x)
}

func made[T any](n int, zero T) T {
	var x any = newCounts(n)
	if t, ok := x.(T); ok {
		return t
	}
	return zero
}

func insideMade[T any](n int, zero T) *mapGroup { return groupOf(made(n, zero)) }

// The operand has the type of a map whose entries have no pointers. The analysis
// does not see that these functions load something from it.

func typedGroup(m counts) *mapGroup { return (*(**mapHeader)(unsafe.Pointer(&m))).group }

func insideTyped(n int) *mapGroup {
	m := newCounts(n)
	return typedGroup(m)
}

func setTypedGroup(m counts, to **mapGroup) { *to = (*(**mapHeader)(unsafe.Pointer(&m))).group }

func insideTypedSet(n int) (g *mapGroup) {
	m := newCounts(n)
	setTypedGroup(m, &g)
	return g
}

var keptGroup *mapGroup

func keepTypedGroup(m counts) { keptGroup = (*(**mapHeader)(unsafe.Pointer(&m))).group }

func insideTypedKept(n int) *mapGroup {
	m := newCounts(n)
	keepTypedGroup(m)
	return nil
}

func sendTypedGroup(m counts, c chan *mapGroup) { c <- (*(**mapHeader)(unsafe.Pointer(&m))).group }

func sendFrom(n int, c chan *mapGroup) {
	m := newCounts(n)
	sendTypedGroup(m, c)
}

func insideSent(n int) *mapGroup {
	c := make(chan *mapGroup, 1)
	sendFrom(n, c)
	return <-c
}

func (h *mapHeader) first() *mapGroup { return h.group }

func firstTypedGroup(m counts) *mapGroup {
	f := (*mapHeader).first
	return (*(*func(counts) *mapGroup)(unsafe.Pointer(&f)))(m)
}

func insideTypedFunc(n int) *mapGroup {
	m := newCounts(n)
	return firstTypedGroup(m)
}

func copyTyped(to, from counts) {
	**(**mapHeader)(unsafe.Pointer(&to)) = **(**mapHeader)(unsafe.Pointer(&from))
}

func returnCopiedTyped(n int) counts {
	a, b := newCounts(1), newCounts(n)
	copyTyped(a, b)
	return a
}

func typedTable(m counts) *mapTable { return *(*(**largeHeader)(unsafe.Pointer(&m))).tables }

func insideTypedFrame(n int) (g *mapGroup, sum int) {
	m := make(counts)
	for i := range n {
		m[i] = i
	}
	g = typedTable(m).group
	return g, g.sum()
}

// These variables are smaller than the header of a map. They get their map after a
// callee has made a pointer to it.

func headerInBox(b *mapBox) **mapHeader { return (**mapHeader)(unsafe.Pointer(b)) }

func insideBox(n int) *mapGroup {
	var b mapBox
	h := headerInBox(&b)
	b.m = newCounts(n)
	return (*h).group
}

func insideBoxes(n int) *mapGroup {
	var b mapBox
	p := &b
	h := func(p **mapBox) **mapHeader { return (**mapHeader)(unsafe.Pointer(*p)) }(&p)
	b.m = newCounts(n)
	return (*h).group
}

func insideCapturedBox(n int) *mapGroup {
	var b mapBox
	f := func() **mapHeader { return (**mapHeader)(unsafe.Pointer(&b)) }
	h := f()
	b.m = newCounts(n)
	return (*h).group
}

func headerInAny[T any](p *T) **mapHeader { return (**mapHeader)(unsafe.Pointer(p)) }

func insideGenericBox(n int) *mapGroup {
	var b mapBox
	h := headerInAny(&b)
	b.m = newCounts(n)
	return (*h).group
}

func wordsOf(x *any) *[2]*mapHeader { return (*[2]*mapHeader)(unsafe.Pointer(x)) }

func insideAnyLater(n int) *mapGroup {
	var x any
	words := wordsOf(&x)
	x = countsIn(n)
	return words[1].group
}

func newBox(n int) (b mapBox) {
	h := headerInBox(&b)
	b.m = newCounts(n)
	keptGroup = (*h).group
	return b
}

func insideBoxResult(n int) *mapGroup {
	if len(newBox(n).m) != n {
		return nil
	}
	return keptGroup
}

// Here such a variable has a pointer or a channel, and a map only for the callee.

func asCountsIn(h **fullHeader) *counts { return (*counts)(unsafe.Pointer(h)) }

func cloneLater(m counts) counts {
	var h *fullHeader
	p := asCountsIn(&h)
	h = new(fullHeader)
	*h = *(*fullHeader)(unsafe.Pointer(headerOf(m)))
	return *p
}

func countsInChan(c *chan int) *counts { return (*counts)(unsafe.Pointer(c)) }

func chanFrom(m counts) chan int {
	h := new(fullHeader)
	*h = *(*fullHeader)(unsafe.Pointer(headerOf(m)))
	return *(*chan int)(unsafe.Pointer(&h))
}

func cloneChan(m counts) counts {
	var c chan int
	p := countsInChan(&c)
	c = chanFrom(m)
	return *p
}

// Here it is a string.

func headerText(m counts) string {
	h := new(fullHeader)
	*h = *(*fullHeader)(unsafe.Pointer(headerOf(m)))
	return unsafe.String((*byte)(unsafe.Pointer(h)), unsafe.Sizeof(*h))
}

func countsFrom(s string) counts {
	p := unsafe.StringData(s)
	return *(*counts)(unsafe.Pointer(&p))
}

func cloneText(m counts) counts { return countsFrom(headerText(m)) }

// The function that makes the string does not show that there is a map.

func textOf(h fullHeader) string {
	p := new(fullHeader)
	*p = h
	return unsafe.String((*byte)(unsafe.Pointer(p)), unsafe.Sizeof(*p))
}

func returnClonedValue(n int) counts {
	m := newCounts(n)
	s := textOf(*(*fullHeader)(unsafe.Pointer(headerOf(m))))
	if len(countsFrom(s)) != n {
		return nil
	}
	return m
}

func bytesOf(h fullHeader) []byte {
	p := new(fullHeader)
	*p = h
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), unsafe.Sizeof(*p))
}

func countsFromBytes(b []byte) any {
	p := unsafe.SliceData(b)
	return *(*counts)(unsafe.Pointer(&p))
}

func returnClonedBytes(n int) counts {
	m := newCounts(n)
	b := bytesOf(*(*fullHeader)(unsafe.Pointer(headerOf(m))))
	if len(countsFromBytes(b).(counts)) != n {
		return nil
	}
	return m
}

// This function does not use package unsafe at all.
func usedOf(h fullHeader) *uint64 {
	p := new(fullHeader)
	*p = h
	return &p.used
}

func countsAt(p *uint64) counts { return *(*counts)(unsafe.Pointer(&p)) }

func cloneUsed(h fullHeader) counts { return countsAt(usedOf(h)) }

func returnClonedUsed(n int) counts {
	m := newCounts(n)
	if len(cloneUsed(*(*fullHeader)(unsafe.Pointer(headerOf(m))))) != n {
		return nil
	}
	return m
}

func returnClonedLater(n int) counts {
	m := newCounts(n)
	if len(cloneLater(m)) != n {
		return nil
	}
	return m
}

func returnClonedChan(n int) counts {
	m := newCounts(n)
	if len(cloneChan(m)) != n {
		return nil
	}
	return m
}

func returnClonedText(n int) counts {
	m := newCounts(n)
	if len(cloneText(m)) != n {
		return nil
	}
	return m
}

// Here the header is in storage without pointers, or a result has so many words that
// the analysis takes them for one.

func wordsIn(m counts) *[6]uint64 {
	w := new([6]uint64)
	*w = *(*[6]uint64)(unsafe.Pointer(headerOf(m)))
	return w
}

func countsInWords(w *[6]uint64) any { return *(*counts)(unsafe.Pointer(&w)) }

func returnClonedWords(n int) counts {
	m := newCounts(n)
	if len(countsInWords(wordsIn(m)).(counts)) != n {
		return nil
	}
	return m
}

type manyWords struct {
	m    counts
	x    any
	more [64]*int
}

func newFull(m counts) *fullHeader {
	h := new(fullHeader)
	*h = *(*fullHeader)(unsafe.Pointer(headerOf(m)))
	return h
}

func cloneInMany(m counts) (r manyWords) {
	h, g := newFull(m), newFull(m)
	r.m, r.x = *(*counts)(unsafe.Pointer(&h)), *(*counts)(unsafe.Pointer(&g))
	return r
}

func cloneFromMany(m counts) counts { return cloneInMany(m).m }

func cloneAnyFromMany(m counts) any { return cloneInMany(m).x }

func returnClonedMany(n int) counts {
	m := newCounts(n)
	if len(cloneFromMany(m)) != n || len(cloneAnyFromMany(m).(counts)) != n {
		return nil
	}
	return m
}

// The caller has no type for the map in the large result.
func countsInMany(n int) (r manyWords) {
	r.m = newCounts(n)
	return r
}

func countsAndGroup(n int) counts {
	r := countsInMany(n)
	keptGroup = typedGroup(r.m)
	return r.m
}

func insideMany(n int) *mapGroup {
	if len(countsAndGroup(n)) != n {
		return nil
	}
	return keptGroup
}

// In the following functions the operands and results have other types than those of
// the function that runs, because something has converted the function value.

func asGroupOf(f func(*mapHeader) *mapGroup) func(counts) *mapGroup {
	return *(*func(counts) *mapGroup)(unsafe.Pointer(&f))
}

func firstOf(h *mapHeader) *mapGroup { return h.group }

func insideConvertedFunc(n int) *mapGroup {
	m := newCounts(n)
	return asGroupOf(firstOf)(m)
}

func insideConvertedClosure(n int) *mapGroup {
	calls := 0
	f := asGroupOf(func(h *mapHeader) *mapGroup { calls++; return h.group })
	m := newCounts(n)
	g := f(m)
	if calls != 1 {
		return nil
	}
	return g
}

func insideConvertedMethod(n int) *mapGroup {
	m := newCounts(n)
	return asGroupOf((*mapHeader).first)(m)
}

func groupAt(p unsafe.Pointer) *mapGroup { return (*(**mapHeader)(p)).group }

func asGroupIn(f func(unsafe.Pointer) *mapGroup) func(*counts) *mapGroup {
	return *(*func(*counts) *mapGroup)(unsafe.Pointer(&f))
}

func insideConvertedVariable(n int) *mapGroup {
	m := newCounts(n)
	return asGroupIn(groupAt)(&m)
}

func setGroup(h *mapHeader, to **mapGroup) { *to = h.group }

func asSetGroup(f func(*mapHeader, **mapGroup)) func(counts, **mapGroup) {
	return *(*func(counts, **mapGroup))(unsafe.Pointer(&f))
}

func insideConvertedSet(n int) (g *mapGroup) {
	m := newCounts(n)
	asSetGroup(setGroup)(m, &g)
	return g
}

func asClone(f func(counts) *fullHeader) func(counts) counts {
	return *(*func(counts) counts)(unsafe.Pointer(&f))
}

func cloneConverted(m counts) counts { return asClone(newFull)(m) }

func returnClonedConverted(n int) counts {
	m := newCounts(n)
	if len(cloneConverted(m)) != n {
		return nil
	}
	return m
}

// This function gets a pointer as a number, so it does not show that it keeps it.
var keptByNumber *point

func keepNumber(x uintptr) { keptByNumber = *(**point)(unsafe.Pointer(&x)) }

func asKeep(f func(uintptr)) func(*point) { return *(*func(*point))(unsafe.Pointer(&f)) }

func keptConverted(n int) {
	p := newPoint(n)
	asKeep(keepNumber)(p)
}

// A function in assembly gets addresses as numbers. It may copy a pointer from one
// operand to another.
//
//go:linkname system
func system(to, from uintptr)

//go:linkname systemBody main.system
func systemBody(to, from uintptr) {
	**(***uintptr)(unsafe.Pointer(&to)) = **(***uintptr)(unsafe.Pointer(&from))
}

func lentCopied(n int) *point {
	var to, from [1]*point
	from[0] = newPoint(n)
	system(uintptr(unsafe.Pointer(&to)), uintptr(unsafe.Pointer(&from)))
	return to[0]
}

func openedMaps() {
	p := lentCopied(6)
	println("lentCopied", newPoint(7).x, p.x, p.y)
	keptConverted(6)
	other := newPoint(7)
	println("keptConverted", keptByNumber.x, keptByNumber.y, other.x)
	for _, f := range []func(int) counts{
		returnCopiedTyped, returnClonedLater, returnClonedChan, returnClonedText, returnClonedValue, returnClonedBytes, returnClonedUsed,
		returnClonedWords, returnClonedMany, returnClonedConverted,
	} {
		m := f(6)
		keepOther(6)
		keepOther(6)
		println("opened", len(m), m[5])
	}
	for _, f := range []func(int) *mapGroup{
		insideTyped, insideTypedSet, insideSent, insideTypedFunc,
		insideBox, insideBoxes, insideCapturedBox, insideGenericBox, insideAnyLater, insideBoxResult, insideMany,
		insideConvertedFunc, insideConvertedClosure, insideConvertedMethod, insideConvertedVariable, insideConvertedSet,
	} {
		g := f(6)
		keepOther(6)
		keepOther(6)
		println("opened", g.slots[5].elem)
	}
	insideTypedKept(6)
	keepOther(6)
	keepOther(6)
	println("opened", keptGroup.slots[5].elem)
	g, sum := insideTypedFrame(50)
	keepOther(50)
	println("opened", g.sum() == sum)
}

func recastMaps() {
	for _, f := range []func(int) counts{
		returnElemAndMap, returnElemAnyAndMap, returnGroupAndAny, returnCopied, returnCopiedByCallee, returnCopiedToFrame, returnClonedAny, returnAsCounts,
	} {
		m := f(6)
		keepOther(6)
		println("recast", len(m), m[5])
	}
	m := returnCopiedToFrame(50)
	keepOther(50)
	println("recast", len(m), m[49])
	for _, f := range []func(int) *mapGroup{
		insideVariable, insideChan, insideHeld,
		func(n int) *mapGroup { return insideMade[any](n, nil) },
		func(n int) *mapGroup { return insideMade[counts](n, nil) },
	} {
		g := f(6)
		keepOther(6)
		println("inside", g.slots[5].elem)
	}
	println("insideIter", insideIter(5), insideIter(50))
}

func toldResults() {
	kept = newPoint(1000)
	println("olderResults", olderResults(9), kept.x, kept.y)
	println("olderAfterPanic", olderAfterPanic(9), kept.x, kept.y)
	println("relatedResults", relatedResults(9), kept.x, kept.y)
	println("resultsTogether", resultsTogether(9), kept.x, kept.y)
	keptAny = countsIn(7)
	println("insideOpenedOr", insideOpenedOr(0), insideOpenedOr(6), len(keptAny.(counts)))
	total := lenReturnedOr(0) + lenReturnedOr(6)
	keepOther(6)
	println("insideReturnedOr", total, *keptElem, len(keptAny.(counts)))
	keptCounts = newCounts(3)
	for _, f := range []func(int) counts{returnGrouped, returnCloned, returnReplaced} {
		m := f(6)
		keepOther(6)
		println("sameTables", len(m), m[5])
	}
	g := insideAsserted(6)
	keepOther(6)
	println("insideAsserted", g.slots[5].elem)
}

func maps() {
	toldResults()
	recastMaps()
	openedMaps()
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
