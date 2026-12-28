// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_wrap calls a value method with a nil pointer and asks the error for its
// text more than once.
package main

import "progs/live"

type value struct{ v int }

func (v value) Get() int { return v.v }

type getter interface{ Get() int }

//go:noinline
func call(g getter) (err error) {
	defer func() { err = recover().(error) }()
	g.Get()
	return nil
}

func round(i int) {
	const want = "value method main.value.Get called using nil *value pointer"
	err := call((*value)(nil))
	for range 3 {
		s := err.Error()
		live.Churn()
		live.Check(s == want, "text")
	}
	s := err.Error()
	err = nil
	live.Churn()
	live.Check(s == want, "text after the error")
}

func main() { live.Open("rv_wrap", "claims of frames that a panic goes through", round) }
