// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ifaces checks values in interfaces, and methods that are called through
// wrappers.
package main

import (
	"errors"
	"fmt"

	"progs/live"
)

type inner struct{ v int }

// outer promotes the methods of inner, so its method table has wrappers.
type outer struct {
	name string
	*inner
}

type valuer interface{ value() int }

// deep promotes the methods of an interface.
type deep struct {
	n int
	valuer
}

type boxed struct {
	a, b *inner
	s    string
}

func (b boxed) value() int { return b.a.v + b.b.v + len(b.s) }

type custom struct{ code *inner }

func (c custom) Error() string { return fmt.Sprint("code ", c.code.v) }

var (
	current *outer
	below   *deep
)

// value overwrites the slot that its wrapper has loaded the receiver from.
//
//go:noinline
func (in *inner) value() int {
	if current != nil {
		current.inner = nil
	}
	if below != nil {
		below.valuer = nil
	}
	live.Churn()
	return in.v
}

//go:noinline
func call(v valuer) int { return v.value() }

//go:noinline
func box(i int) any {
	switch i % 6 {
	case 0:
		return i
	case 1:
		return fmt.Sprint(i)
	case 2:
		return []*inner{{i}}
	case 3:
		return boxed{&inner{i}, &inner{1}, "x"}
	case 4:
		return [2]*inner{{i}, {1}}
	}
	return &inner{i}
}

//go:noinline
func unbox(x any) int {
	switch x := x.(type) {
	case int:
		return x
	case string:
		return len(x)
	case []*inner:
		return x[0].v
	case valuer:
		return x.value()
	case [2]*inner:
		return x[0].v + x[1].v
	}
	return -1
}

//go:noinline
func fail(i int) error {
	return fmt.Errorf("round: %w", custom{&inner{i}})
}

func round(i int) {
	current = &outer{"o", &inner{i}}
	live.Check(call(current) == i, "receiver behind a wrapper")
	live.Check(current.inner == nil, "the method has run")
	current = nil

	below = &deep{1, &inner{i}}
	live.Check(call(below) == i, "interface behind a wrapper")
	live.Check(below.valuer == nil, "the method has run")
	below = nil

	all := make([]any, 6)
	want := 0
	for j := range all {
		n := i*6 + j
		all[j] = box(n)
		want += [6]int{n, len(fmt.Sprint(n)), n, n + 2, n + 1, n}[j]
	}
	got := 0
	for j, x := range all {
		all[j] = nil
		live.Churn()
		got += unbox(x)
	}
	live.Check(got == want, "values in interfaces")

	// A struct that is copied out of an interface has its own claims.
	x := box(3)
	b := x.(boxed)
	x = nil
	live.Churn()
	live.Check(b.value() == 5, "copy out of an interface")
	var v valuer = b
	b = boxed{}
	live.Churn()
	live.Check(v.value() == 5 && v == v.(any), "copy into an interface")

	err := fail(i)
	var c custom
	live.Check(errors.As(err, &c), "errors.As")
	err = nil
	live.Churn()
	live.Check(c.Error() == fmt.Sprint("code ", i), "error in an error")

	pairs := [2]valuer{&inner{1}, boxed{&inner{1}, &inner{1}, ""}}
	pairs[0], pairs[1] = pairs[1], pairs[0]
	live.Churn()
	live.Check(pairs[0].value() == 2 && pairs[1].value() == 1, "array of interfaces")
}

func main() { live.Main("ifaces", round) }
