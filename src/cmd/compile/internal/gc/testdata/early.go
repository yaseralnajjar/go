// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program uses the forms for which the compiler looks at a function
// between escape analysis and walk, or while it walks another one.
package main

// Nothing is left of these bodies when they have been ordered.
func empty() {}
func emptyBlocks() {
	{
	}
}
func (point) method()                    {}
func _()                                 { println(func() string { return "not compiled" }()) }
func init()                              {}
func instantiated[T any](T)              {}
func callEmpty(f func())                 { f() }
func callMethod(m interface{ method() }) { m.method() }

type point struct{ x, y int }

type big struct {
	name string
	v    [4]int
}

var sink any

// The static value of a captured variable is in the enclosing function.
func captured() {
	static := big{"static", [4]int{1, 2, 3, 4}}
	zero := big{}
	n := 1000
	dynamic := big{"dynamic", [4]int{n}}
	show := func() {
		for _, x := range []any{static, zero, n, dynamic} {
			switch x := x.(type) {
			case big:
				println(x.name, x.v[0], x.v[3])
			case int:
				println(x)
			}
		}
	}
	show()
	sink = show
	sink.(func())()
}

// A literal that is called directly gets its captured variables as
// parameters while the enclosing function is walked.
func direct(s string) (r string) {
	n := len(s)
	func(t string) {
		r = s + t
		n += len(r)
		m := map[point]string{{n, 1}: r, {2, n}: s}
		func() {
			for i := range 2 {
				r += m[point{n, i}]
			}
		}()
	}("!")
	println(n)
	return
}

type number interface{ ~int | ~string }

func show[T number](v T) string {
	var x any = v
	switch x := x.(type) {
	case int:
		return "int"
	case string:
		return "string " + x
	case interface{ String() string }:
		return x.String()
	}
	return "?"
}

type named int

func (n named) String() string { return "named" }

func note(s string, n int) int {
	print(s, " ")
	return n
}

func order() {
	m := map[int]int{note("a", 1): note("b", 2), 7: 8, note("c", 3): note("d", 4)}
	k := 1
	k, m[k] = note("e", 3), note("f", 9)
	a := [3]int{1, 2, 3}
	sum := 0
	for i, v := range a {
		a[2] = 10
		sum += i * v
	}
	b := []byte("key")
	names := map[string]int{"key": 5}
	v, ok := names[string(b)]
	println(k, m[1], m[3], m[7], len(m), sum, v, ok)
	println(point{1, 2} == point{note("g", 1), note("h", 2)}, note("i", 0) == 1 && note("j", 1) == 1)
	x, y := pair()
	y, x = x, y
	println(x, y)
	copied := make([]int, len(a))
	copy(copied, a[:])
	println(copied[2])
}

func pair() (int, int) { return 1, 2 }

func recovers(n int) (r int) {
	defer func() {
		if e := recover(); e != nil {
			r = -e.(int)
		}
	}()
	for i := range n {
		defer func() { r += i }()
		if i == 3 {
			panic(i)
		}
	}
	return n
}

func channels() {
	c, d := make(chan int, 1), make(chan big, 1)
	c <- 5
	for range 3 {
		select {
		case v := <-c:
			println("c", v)
			d <- big{name: "sent"}
		case v, ok := <-d:
			println("d", v.name, ok)
		default:
			println("none")
		}
	}
}

func seq(yield func(int) bool) {
	for i := range 5 {
		if !yield(i) {
			return
		}
	}
}

func iterate() int {
	for i := range seq {
		if i == 3 {
			return i
		}
	}
	return 0
}

func main() {
	empty()
	emptyBlocks()
	instantiated(1)
	callEmpty(empty)
	callEmpty(func() {})
	callEmpty(point{}.method)
	callMethod(point{})
	callMethod(&point{})
	captured()
	println(direct("s"))
	println(show(1), show("x"), show(named(1)))
	order()
	println(recovers(2), recovers(5))
	channels()
	println(iterate())
}
