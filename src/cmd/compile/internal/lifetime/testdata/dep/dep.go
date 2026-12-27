// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package dep is imported by the random program, forms.go and imported.go.
// The analysis knows its functions only by the tags of escape analysis, except
// if the random program is split, see TestSplit.
//
// The differential test executes them. For that purpose it compiles this
// file again as a part of the random program.
package dep

import "unsafe"

// G has what the functions below keep.
var G string

// The number in a name says how many pointers lead from the parameter to
// the string that the function is about.

func Keep0(s string)    { G = s }
func Keep1(p *string)   { G = *p }
func Keep2(p **string)  { G = **p }
func Keep3(p ***string) { G = ***p }

func Get0(s string) string    { return s }
func Get1(p *string) string   { return *p }
func Get2(p **string) string  { return **p }
func Get3(p ***string) string { return ***p }

func Set1(p *string)   { *p = G }
func Set2(p **string)  { **p = G }
func Set3(p ***string) { ***p = G }

// These return new storage that refers to the string.

func New0(s string) *string    { return &s }
func New1(p *string) *string   { s := *p; return &s }
func New2(p **string) *string  { s := **p; return &s }
func New3(p ***string) *string { s := ***p; return &s }

// Escape analysis does not see that the results are the argument.

func Hide(p unsafe.Pointer) unsafe.Pointer {
	x := uintptr(p)
	return unsafe.Pointer(x ^ 0)
}

func Address(p *string) uintptr { return uintptr(unsafe.Pointer(p)) }

type Text struct {
	S    string
	Next *Text
}

type Other struct {
	S    string
	Next *Other
}

// Disguise returns its argument with another type.
func Disguise(p *Text) any { return (*Other)(unsafe.Pointer(p)) }

// Escape analysis ignores an assignment between parts of the same argument.

type Pair struct{ A, B *string }

func (p *Pair) Move() { p.A = p.B }

func MoveElement(list []*string) { list[0] = list[1] }

type Lists struct{ A, B []*string }

func (l *Lists) Cut()  { l.A = l.B[1:] }
func (l *Lists) Move() { l.A[0] = l.B[1] }

type Texts struct{ S, T string }

func (t *Texts) Move() { t.S = t.T }

// Transfer copies a pair. Escape analysis knows only that it promises to keep
// nothing, because its body is that of another function.
//
//go:noescape
//go:linkname Transfer dep.TransferBody
func Transfer(dst, src *Pair)

func TransferBody(dst, src *Pair) { *dst = *src }

// System gets addresses as numbers, like a function in assembly. The storage has to
// exist until it returns.
//
//go:linkname System
func System(a, b uintptr)

//go:linkname SystemBody dep.System
func SystemBody(a, b uintptr) {}

// View returns the first bytes of its argument.
func View(p *Text) string { return unsafe.String((*byte)(unsafe.Pointer(p)), 8) }
