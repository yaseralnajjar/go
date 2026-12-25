// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const poolProgram = `package main

import "sync"

type pair struct { a, b int }
var cache = sync.Pool{New: func() any { return new(pair) }}

func fill(b []byte) int {
	if len(b) > 0 {
		b[0] = 42
	}
	return len(b)
}

func main() {
`

func TestSyncPool(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"empty", `
	var p sync.Pool
	x, ok := p.Get().(*pair)
	println(!ok && x == nil)`},
		{"optional", `
	var p sync.Pool
	x := new(pair)
	x.a = 42
	p.Put(x)
	y, ok := p.Get().(*pair)
	if !ok {
		println(y == nil)
		return
	}
	println(y.a == 42)
	p.Put(y)`},
		{"distinct", `
	x := cache.Get().(*pair)
	x.a = 1
	y := cache.Get().(*pair)
	y.a = 2
	println(x.a == 1 && y.a == 2)
	cache.Put(x)
	cache.Put(y)`},
		{"transfer", `
	q := sync.Pool{New: func() any { return &pair{} }}
	x := cache.Get().(*pair)
	x.a = 42
	q.Put(x)
	y := q.Get().(*pair)
	println(y.a == 0 || y.a == 42)
	if y.a == 42 {
		cache.Put(y)
	} else {
		q.Put(y)
	}`},
		{"buffer", `
	p := sync.Pool{New: func() any { return new([32768]byte) }}
	x := p.Get().(*[32768]byte)
	n := fill(x[8:16:16])
	println(n == 8 && x[8] == 42)
	p.Put(x)`},
		{"concurrent", `
	done := make(chan bool)
	for i := range 8 {
		go func() {
			valid := true
			for j := range 1000 {
				x := cache.Get().(*pair)
				if x.a != x.b {
					valid = false
				}
				x.a = i + j + 1
				x.b = x.a
				cache.Put(x)
			}
			done <- valid
		}()
	}
	all := true
	for range 8 {
		if !<-done {
			all = false
		}
	}
	println(all)`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", poolProgram+tt.body+"\n}")
			checkProfiles(t, dir, "true\n")
		})
	}
}

func TestSyncPoolReject(t *testing.T) {
	const get = "x := cache.Get().(*pair)\n"
	const buffer = `p := sync.Pool{New: func() any { return new([64]byte) }}
	x := p.Get().(*[64]byte)
	`
	for _, tt := range []struct{ name, body string }{
		{"use after put", get + "cache.Put(x); println(x.a)"},
		{"partial move", get + "if x.a > 0 { cache.Put(x) }; cache.Put(x)"},
		{"backedge", get + "for range 2 { cache.Put(x) }"},
		{"alias", get + "a := x; cache.Put(x); a.b = 3"},
		{"interior", get + "a := &x.a; cache.Put(x); *a = 3"},
		{"capture", get + "go func() { x.a++ }(); cache.Put(x)"},
		{"source", "x := new(pair); cache.Put(x); x.a = 3"},
		{"typed nil", "x := (*pair)(nil); cache.Put(x)"},
		{"heterogeneous", "x := new(int); cache.Put(x)"},
		{"miss", "var p sync.Pool; x := p.Get().(*pair); println(x.a)"},
		{"unguarded", "var p sync.Pool; x, ok := p.Get().(*pair); if ok { println(x.a) }; p.Put(x)"},
		{"status", "var p sync.Pool; x, ok := p.Get().(*pair); ok = true; if ok { println(x.a) }"},
		{"factory effects", "p := sync.Pool{New: func() any { println(1); return new(pair) }}; println(p.Get())"},
		{"borrow after put", buffer + "p.Put(x); fill(x[:])"},
		{"async borrow", buffer + "go fill(x[:]); p.Put(x)"},
		{"late borrow", buffer + "defer fill(x[:]); p.Put(x)"},
		{"saved view", buffer + "b := x[:]; p.Put(x); b[0] = 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", poolProgram+tt.body+"\n}")
			rejectProfilesWith(t, dir, "sync.Pool")
		})
	}
}
