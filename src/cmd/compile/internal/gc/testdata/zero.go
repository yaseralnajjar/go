// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program releases everything that it allocates if the compiler makes it
// do so, although nothing here says it. It prints the functions for which that
// is not true, with the number of objects that they leave behind.
package main

import (
	"runtime"
	"unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

type point struct{ x, y int }

type buffer struct {
	data []byte
	name string
	pos  *point
}

// These return new storage, which the caller has to release.

func data(n int) []byte { return make([]byte, n+1) }

func text(n int) string {
	b := make([]byte, 2+n%3)
	for i := range b {
		b[i] = byte('a' + i)
	}
	return string(b)
}

func newPoint(n int) *point { return &point{n, n} }

func newBuffer(n int) buffer { return buffer{data(n), "buffer " + text(n), newPoint(n)} }

func adder(n int) func(int) int { return func(m int) int { return n + m } }

func boxed(n int) any {
	switch n % 3 {
	case 0:
		return point{n, n}
	case 1:
		return newPoint(n)
	}
	return n
}

func moved(n int) *int { n++; return &n }

// These borrow their operands.

func sum(b []byte) (n int) {
	for i := range b {
		b[i]++
		n += int(b[i])
	}
	return n
}

func pass(p *point) *point { return p }

func swap(a, b *point) (*point, *point) { return b, a }

// These return new storage in some cases, and in others an operand or something
// that exists as long as the program. Only the function itself knows which.

type failure struct{ code int }

func (f *failure) Error() string { return "failure" }

var origin = &point{1, 2}
var errOrigin error = &failure{3}

func pointAt(n int) *point {
	if n%3 == 0 {
		return origin
	}
	return newPoint(n)
}

func pointOr(p *point, n int) *point {
	if n%2 == 0 {
		return p
	}
	return newPoint(n)
}

func parse(n int) (*point, error) {
	switch n % 5 {
	case 0:
		return nil, errOrigin
	case 1:
		return nil, &failure{n}
	case 2:
		return origin, nil
	}
	return newPoint(n), nil
}

// The callee has told this function what it now tells its caller.
func reparse(n int) (*point, error) {
	p, err := parse(n)
	if err != nil {
		return nil, err
	}
	p.y = 2
	return p, nil
}

// The deferred call tells something, too, and it returns later than parse.
func parseDeferred(n int, total *int) (p *point, err error) {
	defer func() {
		q := pointAt(n + 1)
		*total += q.y
	}()
	return parse(n)
}

// The function returns after a panic in some cases.
func parseRecovered(n int) (p *point, err error) {
	defer func() { recover() }()
	p = pointAt(n)
	if n%4 == 0 {
		panic("the result has a value")
	}
	return parse(n + 1)
}

func pointsOr(p *point, n int) (a, b *point) {
	switch n % 4 {
	case 0:
		return p, p
	case 1:
		return p, newPoint(n)
	case 2:
		return newPoint(n), p
	}
	return newPoint(n), newPoint(n + 1)
}

func textOr(s string, n int) string {
	if n%2 == 0 {
		return s
	}
	return "<" + s + ">"
}

func extend(list []int, n int) []int { return append(list, n) }

func boxedOr(x any, n int) any {
	if n%4 == 0 {
		return x
	}
	return boxed(n)
}

func orNew[T any](p *T, n int) *T {
	if n%2 == 0 {
		return p
	}
	return new(T)
}

type parsed struct {
	number int
	where  *point
	reason error
}

func parseStruct(n int) (x parsed) {
	x.number = n
	x.where, x.reason = parse(n)
	return x
}

// The functions of the table. Each gets the number of the round.

func element(n int) int {
	m := map[string]int{"a": 0}
	k := "a"
	k, m[k] = text(n), n
	return len(k) + m["a"]
}

func replace(n int) int {
	p := data(n)
	for i := range n % 7 {
		p = data(i)
	}
	return len(p)
}

func field(n int) int { return len(taken(n)) }

func taken(n int) []byte {
	x := newBuffer(n)
	x.pos.x++
	return x.data
}

func operand(n int) int {
	p := newPoint(n)
	q := pass(p)
	return sum(data(n)) + q.x
}

func slices(n int) int {
	b := data(n)
	b[0] = 1
	b = b[n:]
	list := make([]point, n%5+1)
	list[n%5].x = n
	return len(b) + list[n%5].x
}

// What has no size is at an address of the runtime, which is not released.
func empty(n int) int {
	return len(points(n%2)) + len(points(0))
}

func points(n int) []point { return make([]point, n) }

func strings(n int) int {
	s := text(n)
	t := "<" + s + ">"
	b := []byte(t)
	b[0] = 'x'
	for range n % 4 {
		t = "+" + t
	}
	return len(t) + len(b)
}

func closures(n int) int {
	f := adder(n)
	for i := range n % 4 {
		f = adder(f(i))
	}
	return f(1)
}

func interfaces(n int) int {
	switch x := boxed(n).(type) {
	case point:
		return x.x
	case *point:
		return x.y
	case int:
		return x
	}
	return 0
}

func structs(n int) int {
	x := newBuffer(n)
	if n%2 == 0 {
		x.pos = newPoint(1)
	}
	y := x
	y.name = "short " + text(n)
	return len(y.name) + y.pos.x
}

func paths(n int) int {
	var p *point
	if n%2 == 0 {
		p = newPoint(n)
	}
	for i := 0; ; i++ {
		q := newPoint(i)
		if i == n%5 {
			break
		}
		if i%2 == 0 {
			continue
		}
		if p == nil {
			p = q
			continue
		}
		if i == 3 {
			return p.x + q.x
		}
	}
	if p == nil {
		return 0
	}
	return p.x
}

// Each iteration has a b of its own. Its value goes to the next one through a
// temporary that no statement clears.
func iterations(n int) int {
	total := 0
	for b := data(n % 5); len(b) > 1; b = data(len(b) - 2) {
		size := func() int { return len(b) }
		total += size() + sum(b)
	}
	return total
}

func exchange(n int) int {
	a, b := newPoint(1), newPoint(2)
	for range n % 4 {
		a, b = b, a
	}
	c, d := swap(a, b)
	return c.x - d.y
}

func variables(n int) int {
	var large [1 << 18]byte
	large[n%len(large)] = 1
	p := moved(n)
	return *p + sum(large[n%1000:][:10])
}

func channels(n int) int {
	c := make(chan int, n%3+1)
	c <- n
	return <-c
}

func deferred(n int) (total int) {
	p := newPoint(n)
	defer func() { total += p.x }()
	return sum(data(n))
}

func stop(total *int) {
	if recover() != nil {
		*total++
	}
}

// A panic ends this before a variable has storage, or after one or two have.
func recovered(n int) (total int) {
	defer stop(&total)
	if n%4 == 0 {
		panic("no variable")
	}
	p := newPoint(n)
	if n%4 == 1 {
		var q *point
		return q.x
	}
	b := data(n)
	if n%4 == 2 {
		panic("two variables")
	}
	return sum(b) + p.x
}

func unwound(n int) (total int) {
	defer stop(&total)
	p := newPoint(n)
	return again(n) + p.x
}

func again(n int) int {
	p := newPoint(n)
	defer func() {
		if p.x%3 == 0 {
			panic("second")
		}
	}()
	b := data(n)
	if n%2 == 0 {
		panic("first")
	}
	return sum(b)
}

var starts, ends = make(chan int), make(chan int)

func goexit(n int) int {
	go goroutine()
	starts <- n
	return <-ends
}

func goroutine() {
	n := <-starts
	defer func() { ends <- n }()
	leave(n)
}

func leave(n int) {
	p := newPoint(n)
	defer func() { p.x++ }()
	b := data(n)
	if n%3 != 0 {
		runtime.Goexit()
	}
	sum(b)
}

// The stack moves while the deferred call runs.
func growing(n int) (total int) {
	p := newPoint(n)
	defer func() { total += deep(n%50) + p.x }()
	return sum(data(n))
}

func deep(n int) int {
	var room [1000]byte
	room[n] = 1
	if n == 0 {
		return 0
	}
	return deep(n-1) + int(room[n])
}

// With one more, the calls are not open-coded.
func eightDefers(n int) (total int) {
	p := newPoint(n)
	defer func() { total += p.x }()
	defer func() { total *= 2 }()
	defer func() { total += 3 }()
	defer func() { total *= 4 }()
	defer func() { total += 5 }()
	defer func() { total *= 6 }()
	defer func() { total += 7 }()
	defer func() { total *= 8 }()
	return sum(data(n))
}

func eightReturns(n int) (total int) {
	p := newPoint(n)
	defer func() { total += p.x }()
	b := data(n)
	switch n % 8 {
	case 0:
		return 1
	case 1:
		return sum(b)
	case 2:
		return p.y
	case 3:
		return 4
	case 4:
		return len(b)
	case 5:
		return 6
	case 6:
		return 7
	}
	return 8
}

func results(n int) int { return changed(n).x + len(inHeap(n)) }

func changed(n int) (p *point) {
	defer func() { p.x++ }()
	return newPoint(n)
}

type link struct {
	n *int
	b *[]byte
}

func newLink() *link { return new(link) }

func inHeap(n int) (b []byte) {
	l := newLink()
	l.b = &b
	*l.b = data(n)
	return b
}

func inHeapDeferred(n int) (total int) {
	defer stop(&total)
	defer func() { total++ }()
	l := newLink()
	l.n = &total
	*l.n = n
	if n%2 == 0 {
		panic("the result has a value")
	}
	return total + 1
}

// These return one of their operands, or a part of it. Which one depends on n.

func either(a, b *point, n int) *point {
	if n%2 == 0 {
		return a
	}
	return b
}

func sometimes(p *point, n int) *point {
	if n%3 == 0 {
		return nil
	}
	return p
}

func trim(s string, n int) string { return s[n%2:] }

func self(n int) int {
	p := newPoint(n)
	for range n % 4 {
		p = pass(p)
	}
	return p.x
}

func lost(n int) int {
	p := newPoint(n)
	for i := range n % 5 {
		p = sometimes(p, i+n)
		if p == nil {
			p = newPoint(i)
		}
	}
	return p.x
}

// The storage that p loses is in use until q ends.
func lent(n int) (total int) {
	p := newPoint(n)
	for i := range n % 12 {
		q := p
		p = sometimes(p, i+n)
		total += q.x
		if p == nil {
			p = newPoint(i)
		}
	}
	return total + p.x
}

func chosen(n int) int {
	p, q := newPoint(n), newPoint(n+1)
	for i := range n % 6 {
		p, q = either(p, q, i), either(q, p, i)
	}
	p = either(p, q, n)
	r := newPoint(n + 2)
	return p.x*3 + q.x + r.x
}

func fields(n int) int {
	x := newBuffer(n)
	x.pos = pass(x.pos)
	x.data = x.data[n%2*n:]
	x.name = trim(x.name, n)
	y := newBuffer(n + 1)
	return len(x.data) + len(x.name) + x.pos.x + y.pos.x
}

func stored(n int) int {
	var x, y buffer
	z := &x
	if n%2 == 0 {
		z = &y
	}
	z.pos = newPoint(n)
	p := newPoint(n + 1)
	if x.pos != nil {
		return x.pos.x + p.x
	}
	return y.pos.x*2 + p.x
}

func returned(n int) int {
	p, q := oneOf(n), lastOf(n)
	r := newPoint(n)
	return p.x*3 + q.x + r.x
}

func oneOf(n int) *point {
	p, q := newPoint(n), newPoint(n+1)
	return either(p, q, n)
}

func lastOf(n int) (r *point) {
	for i := range n%4 + 1 {
		p := newPoint(i)
		r = either(p, r, i)
	}
	return r
}

func returnedDeferred(n int) int {
	p := oneOrNil(n)
	q := newPoint(n)
	if p == nil {
		return q.x
	}
	return p.x*3 + q.x
}

func oneOrNil(n int) (r *point) {
	defer func() { recover() }()
	p := newPoint(n)
	r = sometimes(p, n)
	if n%4 == 0 {
		panic("the result has a value")
	}
	p = newPoint(n + 1)
	return either(p, r, n/2)
}

// These may use the storage of an operand instead of new storage.

func appended(n int) int {
	var list []int
	for i := range n % 100 {
		list = append(list, i)
	}
	total := 0
	for i := range n % 9 {
		list = append(list[:0], make([]int, i)...)
		list = append(list, i)
		total += len(list)
	}
	for range n % 5 {
		list = append(list[1:], total)
	}
	for _, x := range list {
		total = total*3 + x
	}
	return total
}

// All operands stay in use.
func forked(n int) int {
	a := make([]int, n%4, 4)
	b := append(a, 1)
	c := append(b, 2, 3)
	d := append(a[:0], c...)
	return len(a) + b[0] + c[1] + d[len(d)-1]
}

func joined(n int) int {
	s, t := text(n), text(n + 1)[:n%2]
	u := s + t[:0]
	v := t + s[1:]
	w := s[:0] + t[:0]
	u += t[:0]
	v += u
	w = w + v[1:]
	return len(u)*3 + len(v)*2 + len(w)
}

func suffixes(n int) int {
	b := make([]byte, 5, 5+n%8)
	return suffix(b, n) + len(b)
}

func suffix(b []byte, n int) int {
	b = append(b, 1, 2)
	c := append(b, 3)
	b[0] = 4
	return int(b[0]) + len(c) + int(c[len(c)-1])
}

func inFrame(n int) int {
	var room [8]int
	list := append(room[2:4], make([]int, n%9)...)
	list = append(list, 5)
	return len(list) + room[4] + list[len(list)-1]
}

func appendedDeferred(n int) (total int) {
	var list []int
	defer func() {
		recover()
		total += len(list)
	}()
	for i := range n % 12 {
		list = append(list, i)
		if i == n%7 {
			panic("the slice has a value")
		}
	}
	return cap(list[:0]) - len(list)
}

// Maps. Up to 8 entries need one group of slots, and more need tables.

type counts map[int]int

func newCounts(n int) counts {
	m := make(counts)
	fill(m, n)
	return m
}

func fill(m map[int]int, n int) {
	for i := range n {
		m[i] += i
	}
}

func count(m map[int]int) (n int) {
	for k, x := range m {
		n += k + 2*x
	}
	return n
}

// The maps are in the frame, but not their tables.
func framed(n int) (total int) {
	m := make(map[int]int)
	fill(m, n%40)
	total = count(m)
	for i := range n % 5 {
		m := make(map[int]int, i*10)
		fill(m, i*20)
		total += count(m)
	}
	return total
}

func fixedHints(n int) int {
	a, b := make(map[int]int, 5), make(map[int]int, 50)
	fill(a, n%20)
	b[n] = n
	return count(a) + count(b)
}

func repeated(n int) (total int) {
	i := 0
again:
	m := map[int]int{i: n}
	fill(m, 10*i)
	total += count(m)
	if i++; i < n%4+1 {
		goto again
	}
	return total
}

func literals(n int) int {
	names := map[string]int{"a": 1, "b": 2, "c": 3, "d": 4, "e": 5, "f": 6, "g": 7, "h": 8, "i": n}
	total := count(map[int]int{0: 0, 1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 6, 7: 7, 8: 8, 9: 9})
	total += count(map[int]int{0: 0, 1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 6, 7: 7, 8: 8, 9: n})
	if len(map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, n + 9: true}) != 9 {
		return 0
	}
	return total + len(names) + names["i"]
}

func mapResults(n int) int {
	m := newCounts(n % 30)
	total := len(m)
	for i := range n % 5 {
		m = newCounts(7 * i)
		total += count(m)
	}
	return total
}

type table struct {
	pos   point
	cells counts
}

func newTable(n int) table { return table{point{n, n}, newCounts(n % 12)} }

func inStruct(n int) int {
	t := newTable(n)
	u := t
	t = newTable(n + 1)
	return count(u.cells) - count(t.cells) + u.pos.x
}

func inClosure(n int) int {
	add := counter(newCounts(n % 11))
	for i := range n % 20 {
		add(i)
	}
	m := make(map[int]int)
	set := func(i int) { m[i]++ }
	for i := range n % 20 {
		set(i)
	}
	return add(0) + count(m)
}

// What a closure refers to leaks. So this one has neither the map nor the address
// of a variable.
func counter(m counts) func(int) int {
	total := count(m)
	return func(i int) int { return total + i }
}

func inInterface(n int) int {
	switch x := boxedMap(n).(type) {
	case counts:
		x[n]++
		return count(x)
	case *point:
		return x.x
	case nil:
		return 3
	}
	return 0
}

func boxedMap(n int) any {
	switch n % 4 {
	case 0:
		return newCounts(n % 9)
	case 1:
		return newCounts(n % 99)
	case 2:
		return newPoint(n)
	}
	return nil
}

func (m counts) Error() string { return "counts" }

func asError(n int) (total int) {
	err := check(n)
	for i := range n % 4 {
		if err == nil {
			total++
		}
		err = check(n + i)
	}
	if m, ok := err.(counts); ok {
		total += count(m)
	}
	return total
}

func check(n int) error {
	switch n % 3 {
	case 0:
		return newCounts(n % 25)
	case 1:
		return *newBadPoint(n)
	}
	return nil
}

type badPoint point

func (p badPoint) Error() string { return "point" }

func newBadPoint(n int) *badPoint { return &badPoint{n, n} }

// The keys and elements are too large for the slots.
func wide(n int) (total int) {
	type key [20]int
	m := make(map[key][30]int)
	for i := range n % 40 {
		m[key{i}] = [30]int{29: i}
		if i%3 == 0 {
			delete(m, key{i / 2})
		}
	}
	for k, x := range m {
		total += k[0]*2 + x[29]
	}
	x := m[key{n % 7}]
	return total + x[29]
}

// The loop deletes and adds entries, clears the map, and is left early.
func changing(n int) (total int) {
	m := newCounts(100)
	for range n % 4 {
		for k := range m {
			delete(m, k)
			m[k+200] = k
			if len(m)%50 == 20 {
				clear(m)
			}
			if k == n%100 {
				break
			}
		}
		clear(m)
		fill(m, 60)
	}
	return count(m)
}

func mapDeferred(n int) (total int) {
	defer stop(&total)
	m, o := make(map[int]int), newCounts(n%10)
	defer func() { total += count(m) + count(o) }()
	fill(m, n%30)
	if n%3 == 0 {
		panic("the maps have values")
	}
	o = newCounts(3)
	if n%3 == 1 {
		var none map[int]int
		none[n] = 1
	}
	return len(o)
}

func mapInHeap(n int) int { return count(namedMap(n)) }

type mapLink struct{ m *counts }

func newMapLink() *mapLink { return new(mapLink) }

func namedMap(n int) (m counts) {
	l := newMapLink()
	l.m = &m
	*l.m = newCounts(n % 20)
	return m
}

func eitherMap(a, b counts, n int) counts {
	if n%2 == 0 {
		return a
	}
	return b
}

func chosenMap(n int) int {
	a, b := newCounts(n%20), newCounts(3)
	a = eitherMap(a, b, n)
	c := newCounts(9)
	return count(a) + count(c)
}

// The compiled code only knows the shape of these maps.
func set[K comparable](list ...K) map[K]bool {
	m := make(map[K]bool)
	for _, k := range list {
		m[k] = true
	}
	return m
}

func size[K comparable](list ...K) int {
	m := make(map[K]struct{})
	for _, k := range list {
		m[k] = struct{}{}
	}
	return len(m)
}

func generic(n int) int {
	a := set(1, 2, 3, 4, 5, 6, 7, 8, 9, n)
	b := set("a", "b", "c", "d", "e", "f", "g", "h", "i")
	c := set[any](1, "b", 3, 4, 5, 6, 7, 8, 9)
	d := set([20]int{1}, [20]int{2}, [20]int{n})
	return len(a) + len(b) + len(c) + len(d) + size(1, 2, 3, 4, 5, 6, 7, 8, 9, n) + size("a", "b")
}

// Control leaves the loops over maps in the frame in several ways.
func mapLabels(n int) (total int) {
	n %= 9
outer:
	for i := range n {
		m := make(map[int]int)
		fill(m, i*7)
		for k := range m {
			o := map[int]int{k: i}
			fill(o, 12)
			if i == n-1 {
				total += len(o) / 12
				goto done
			}
			if len(o)+k > 20 {
				total += len(m)
				continue outer
			}
		}
	}
done:
	return total
}

// The interfaces refer to something new, but not all of them to a map, and one
// to the inside of an object.
func wrapped(n int) any {
	switch n % 6 {
	case 0:
		return [1]counts{newCounts(n%50 + 10)}
	case 1:
		return struct {
			_ struct{}
			p *point
		}{p: newPoint(n)}
	case 2:
		return &newPoint(n).y
	case 3:
		return func() int { return n }
	case 4:
		return make(chan int, 3)
	}
	return newCounts(n % 30)
}

func unwrap(x any) int {
	switch x := x.(type) {
	case [1]counts:
		return count(x[0])
	case struct {
		_ struct{}
		p *point
	}:
		return x.p.x + x.p.y
	case *int:
		return *x
	case func() int:
		return x()
	case chan int:
		return cap(x)
	case counts:
		return count(x)
	}
	return -1
}

func inWrapper(n int) (total int) {
	x := wrapped(n)
	total += unwrap(x)
	x = wrapped(n + 1)
	y := x
	x = wrapped(n + 2)
	return total + unwrap(x) + unwrap(y)
}

type row [40]int

func (r row) last() int { return r[39] }

func rows(n int) map[int]row {
	m := make(map[int]row)
	for i := range n {
		m[i] = row{i, 39: i}
	}
	return m
}

// No variable refers to these maps. Most of them are gone after the statement
// or its head, but not before their elements have been copied.
func mapOperands(n int) (total int) {
	n = n%12 + 3
	total += rows(n)[n-1][39] + rows(n)[n-2].last()
	for i, x := range rows(n)[n-1] {
		total += i * x
	}
	if rows(n)[1] == rows(n + 1)[1] {
		total++
	}
	if x, ok := rows(n)[n/2]; ok {
		total += x.last()
	}
	switch x := rows(n)[3]; x.last() {
	case newCounts(n)[3]:
		total += 7
	}
	for i := 0; newCounts(n)[i] < n-1; i++ {
		total += newCounts(i + 1)[i]
	}
	newCounts(n)[3]++
	delete(newCounts(n), 3)
	clear(newCounts(n))
	return total
}

// The loop goes on with the map that the variable no longer has.
func replacedInRange(n int) (total int) {
	m := newCounts(n % 40)
	for k, x := range m {
		m = newCounts(k%5 + 20)
		total += len(m)/20*1000 + k + x
	}
	return total
}

type node struct {
	x    int
	next *node
}

func newNode(n int) *node { return &node{x: n} }

// This function uses package unsafe, and reads a pointer from what a call has
// returned.
func signed(n int) *node {
	f := -float64(n)
	x := newNode(n)
	if x.next == nil {
		x.x += int(*(*uint64)(unsafe.Pointer(&f)) >> 63)
	}
	return x
}

func converted(n int) int { return signed(n).x }

// The callees say whether there is something to release.

func told(n int) int { return pointAt(n).x }

func toldOperand(n int) int {
	p := newPoint(n)
	q := pointOr(p, n)
	r := newPoint(n + 1)
	return p.x + q.x*2 + r.x*3
}

func toldAgain(n int) (total int) {
	p := newPoint(n)
	for i := range n % 7 {
		p = pointOr(p, i+n/2)
		total += p.x
	}
	return total + p.x
}

// The answers for all calls in a statement come one after the other.
func toldTogether(n int) int {
	p, q := pointAt(n), pointAt(n+1)
	r, s := pointOr(pointAt(n+2), n), pointAt(3)
	return p.x + q.x*2 + r.x*3 + s.x*4 + pointAt(n).y*pointAt(n+1).y
}

func toldErrors(n int) (total int) {
	for i := range n%6 + 1 {
		p, err := parse(n + i)
		if err != nil {
			total += err.(*failure).code
			continue
		}
		total += p.x
	}
	return total
}

func toldTwice(n int) int {
	p, err := reparse(n)
	q := newPoint(n)
	if err != nil {
		return err.(*failure).code + q.x
	}
	return p.x + p.y + q.x
}

func toldDeferred(n int) (total int) {
	p, err := parseDeferred(n, &total)
	if err != nil {
		return total + err.(*failure).code
	}
	return total + p.x
}

func toldRecovered(n int) int {
	p, err := parseRecovered(n)
	if err != nil {
		return err.(*failure).code
	}
	if p == nil {
		return 1
	}
	return p.x
}

func toldPairs(n int) int {
	p := newPoint(n)
	q, r := pointsOr(p, n)
	q, r = pointsOr(r, n/4)
	return p.x + q.x*2 + r.x*3
}

func toldText(n int) (total int) {
	s := text(n)
	for i := range n % 5 {
		s = textOr(s, i+n/3)
		total += len(s)
	}
	return total + int(s[0])
}

func toldSlices(n int) int {
	list := make([]int, 2, 6)
	for i := range n % 20 {
		list = extend(list, i)
	}
	return len(list) + list[len(list)-1]
}

func toldInterfaces(n int) int {
	x := boxed(n)
	y := boxedOr(x, n/2)
	switch y := y.(type) {
	case point:
		return y.x
	case *point:
		return y.y
	}
	return 0
}

func toldGeneric(n int) int {
	p, c := newPoint(n), 5
	q, d := orNew(p, n), orNew(&c, n+1)
	return p.x + q.x + *d
}

func toldFields(n int) int {
	x := parseStruct(n)
	y := x
	x = parseStruct(n + 1)
	if x.reason != nil || y.reason != nil {
		return x.number
	}
	return x.where.x + y.where.x
}

var functions = []struct {
	name string
	f    func(int) int
}{
	{"element", element},
	{"replace", replace},
	{"field", field},
	{"operand", operand},
	{"slices", slices},
	{"empty", empty},
	{"strings", strings},
	{"closures", closures},
	{"interfaces", interfaces},
	{"structs", structs},
	{"paths", paths},
	{"iterations", iterations},
	{"exchange", exchange},
	{"variables", variables},
	{"channels", channels},
	{"deferred", deferred},
	{"recovered", recovered},
	{"unwound", unwound},
	{"goexit", goexit},
	{"growing", growing},
	{"eightDefers", eightDefers},
	{"eightReturns", eightReturns},
	{"results", results},
	{"inHeapDeferred", inHeapDeferred},
	{"self", self},
	{"lost", lost},
	{"lent", lent},
	{"chosen", chosen},
	{"fields", fields},
	{"stored", stored},
	{"returned", returned},
	{"returnedDeferred", returnedDeferred},
	{"appended", appended},
	{"forked", forked},
	{"joined", joined},
	{"suffixes", suffixes},
	{"inFrame", inFrame},
	{"appendedDeferred", appendedDeferred},
	{"framed", framed},
	{"fixedHints", fixedHints},
	{"repeated", repeated},
	{"literals", literals},
	{"mapResults", mapResults},
	{"inStruct", inStruct},
	{"inClosure", inClosure},
	{"inInterface", inInterface},
	{"asError", asError},
	{"wide", wide},
	{"changing", changing},
	{"mapDeferred", mapDeferred},
	{"mapInHeap", mapInHeap},
	{"chosenMap", chosenMap},
	{"generic", generic},
	{"mapLabels", mapLabels},
	{"inWrapper", inWrapper},
	{"mapOperands", mapOperands},
	{"replacedInRange", replacedInRange},
	{"converted", converted},
	{"told", told},
	{"toldOperand", toldOperand},
	{"toldAgain", toldAgain},
	{"toldTogether", toldTogether},
	{"toldErrors", toldErrors},
	{"toldTwice", toldTwice},
	{"toldDeferred", toldDeferred},
	{"toldRecovered", toldRecovered},
	{"toldPairs", toldPairs},
	{"toldText", toldText},
	{"toldSlices", toldSlices},
	{"toldInterfaces", toldInterfaces},
	{"toldGeneric", toldGeneric},
	{"toldFields", toldFields},
}

func main() {
	start, _ := ownlive()
	total := 0
	for _, rounds := range []int{10, 1000} {
		for _, x := range functions {
			before, _ := ownlive()
			for i := range rounds {
				total += x.f(i)
			}
			if after, _ := ownlive(); after != before {
				println(x.name, "leaves", after-before, "objects after", rounds, "rounds")
			}
		}
	}
	end, _ := ownlive()
	println("total", total, "and", end-start, "objects")
}
