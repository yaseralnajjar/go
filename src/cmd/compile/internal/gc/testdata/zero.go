// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program releases everything that it allocates if the compiler makes it
// do so, although nothing here says it. It prints the functions for which that
// is not true, with the number of objects that they leave behind.
package main

import (
	"runtime"
	_ "unsafe"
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
