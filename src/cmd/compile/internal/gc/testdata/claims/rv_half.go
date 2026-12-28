// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_half clears one half of a word whose other half is not zero, and then the
// whole word. The calls in between read memory, so that no write is superfluous.
package main

import "progs/live"

type item struct{ v int }

type halves struct {
	a [4]byte
	b int32
	p *item
}

type nested struct {
	h halves
	n int
}

//go:noinline
func object(v int32, b []byte) (string, *halves) {
	x := new(halves)
	x.b = v
	s := string(b[:4])
	x.a = [4]byte{}
	t := string(b[4:])
	*x = halves{}
	return s + t, x
}

//go:noinline
func field(v int32, b []byte) (string, *nested) {
	x := new(nested)
	x.h.b = v
	s := string(b[:4])
	x.h.a = [4]byte{}
	t := string(b[4:])
	x.h = halves{}
	return s + t, x
}

func round(i int) {
	s, h := object(int32(i+1), []byte("some text"))
	live.Check(s == "some text" && *h == halves{}, "object is not zero")
	s, x := field(int32(i+1), []byte("some text"))
	live.Check(s == "some text" && *x == nested{}, "field is not zero")
}

func main() { live.Main("rv_half", round) }
