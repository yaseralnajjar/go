// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package imported passes storage to functions of another package, and uses
// package unsafe. The comments are as in owners.go.
package imported

import (
	"dep"
	"unsafe"
)

func text(a string) string {
	return string([]byte(a)) // want "conversion: unique; .*may use older storage instead" "conversion: unique; returned to the caller$"
}

func keep0(a string) {
	s := text(a) // want "call result: shared: may be kept by an imported function"
	dep.Keep0(s)
}

func keep1(a string) {
	s := text(a) // want "variable: unique" "call result: shared: may be kept by an imported function"
	dep.Keep1(&s)
}

// The analysis does not tell s from what it refers to, seen from &p.
func keep2(a string) {
	s := text(a) // want "variable: shared" "call result: shared: may be kept by an imported function"
	p := &s      // want "variable: unique"
	dep.Keep2(&p)
}

func keep3(a string) {
	s := text(a) // want "variable: shared" "call result: shared: may be kept by an imported function"
	p := &s      // want "variable: shared"
	q := &p      // want "variable: unique"
	dep.Keep3(&q)
}

func set1(a string) {
	s := text(a) // want "variable: unique" "call result: unplaced: a callee may overwrite its owner"
	dep.Set1(&s)
}

func set2(a string) {
	s := text(a) // want "variable: unique" "call result: unplaced: a callee may overwrite its owner"
	p := &s      // want "variable: unique"
	dep.Set2(&p)
}

func set3(a string) {
	s := text(a) // want "variable: unique" "call result: unplaced: a callee may overwrite its owner"
	p := &s      // want "variable: unique"
	q := &p      // want "variable: unique"
	dep.Set3(&q)
}

func get3(a string) byte {
	s := text(a)      // want "variable: unique" "call result: unique; released at exit"
	p := &s           // want "variable: unique"
	q := &p           // want "variable: unique"
	t := dep.Get3(&q) // want "call result: not analyzed: imported function"
	return t[0]
}

func new3(a string) *string {
	s := text(a)        // want "variable: shared" "call result: shared: may be kept by an imported function"
	p := &s             // want "variable: shared"
	q := &p             // want "variable: unique"
	return dep.New3(&q) // want "call result: not analyzed: imported function"
}

// The second element of s is p.b.
func neighbor() string {
	var p struct{ a, b *string } // want "variable: unique"
	p.b = new(string)            // want "new: bounded: in use when its owner ends"
	s := unsafe.Slice(&p.a, 2)
	x := s[1]
	p.b = nil
	return *x
}

// The result of Hide is x.
func hidden() string {
	x := new(string)                            // want "new: bounded: in use when its owner ends"
	y := (*string)(dep.Hide(unsafe.Pointer(x))) // want "call result: not analyzed: imported function"
	x = nil
	return *y
}

func address() string {
	x := new(string) // want "new: shared: converted to an integer"
	y := (*string)(unsafe.Pointer(dep.Address(x)))
	x = nil
	return *y
}

// In the following functions y refers to x as storage of another type.

func disguised() string {
	x := new(dep.Text)                // want "new: bounded: in use when its owner ends"
	y := dep.Disguise(x).(*dep.Other) // want "call result: not analyzed: imported function"
	x = nil
	return y.S
}

type line struct {
	s    string
	next *line
}

type other struct {
	s    string
	next *other
}

func disguise(p *line) any { return (*other)(unsafe.Pointer(p)) }
func relay(p *line) any    { return disguise(p) }

func relayed() string {
	x := new(line) // want "new: bounded: in use when its owner ends"
	y := relay(x).(*other)
	x = nil
	return y.s
}

// A function can return storage of any type as bytes.

func view(p *line) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(p)), 8) }

type buffer struct {
	b []byte
	s string
}

func exchangeView(a, b *buffer, p *line) []byte {
	a.b = view(p)
	return b.b
}

func viewed() int {
	p := new(line) // want "new: bounded: in use when its owner ends"
	var x buffer   // want "variable: unique"
	b := exchangeView(&x, &x, p)
	p, x.b = nil, nil
	return int(b[0])
}

func exchangeText(a, b *buffer, p *dep.Text) string {
	a.s = dep.View(p) // want "call result: not analyzed: imported function"
	return b.s
}

func viewedText() int {
	p := new(dep.Text)           // want "new: bounded: in use when its owner ends"
	var x buffer                 // want "variable: unique"
	s := exchangeText(&x, &x, p) // want "call result: not analyzed: function that returns such a result"
	p, x.s = nil, ""
	return int(s[0])
}

// A function can copy pointers within and between its arguments without a word
// from package escape.

func moved() int {
	var p dep.Pair   // want "variable: unique"
	x := new(string) // want "new: unplaced: a callee may overwrite its owner"
	p.B = x
	p.Move()
	p.B, x = nil, nil
	return len(*p.A)
}

func movedElement() int {
	x := new(string)           // want "new: held: by an object"
	list := make([]*string, 2) // want "make: unique; released at exit$"
	list[1] = x
	dep.MoveElement(list)
	list[1], x = nil, nil
	return len(*list[0])
}

//go:noescape
func copyWords(dst, src **string)

func copied() int {
	var a, b *string // want "variable: unique" "variable: unique"
	x := new(string) // want "new: unplaced: a callee may overwrite its owner"
	b = x
	copyWords(&a, &b)
	b, x = nil, nil
	return len(*a)
}

// A header of package reflect has the address of its data as a number.

type header struct {
	data     uintptr
	len, cap int
}

func headers() []byte {
	x := string(make([]byte, 100)) // want "variable: shared: converted to an integer" "conversion: shared: converted to an integer" "make: unique"
	var b []byte                   // want "variable: shared: converted to an integer"
	h := (*header)(unsafe.Pointer(&b))
	h.data = (*header)(unsafe.Pointer(&x)).data
	h.len, h.cap = len(x), len(x)
	x = ""
	return b
}

// By their types p and q refer to different variables. The analysis gives up
// on x when they do not.
func exchange(p **line, x *line, q **other) *other {
	*p = x
	return *q
}

func exchanged() string {
	x := new(line) // want "new: shared"
	var v *line    // want "variable: unique"
	y := exchange(&v, x, (**other)(unsafe.Pointer(&v)))
	x, v = nil, nil
	y.next = new(other) // want "new: shared"
	return y.s
}
