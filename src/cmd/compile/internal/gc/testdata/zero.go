// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program releases everything that it allocates if the compiler makes it
// do so, although nothing here says it. It prints the functions for which that
// is not true, with the number of objects that they leave behind.
package main

import _ "unsafe"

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
