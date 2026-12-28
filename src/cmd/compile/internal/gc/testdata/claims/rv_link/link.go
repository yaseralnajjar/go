// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package rv_link iterates over maps as widely used packages do that encode
// JSON: with functions of the runtime that are only there for them. See
// runtime/linkname_shim.go.
package rv_link

import "unsafe"

type iterator struct {
	key, elem, typ, it unsafe.Pointer
}

//go:linkname mapiterinit runtime.mapiterinit
//go:noescape
func mapiterinit(t, m unsafe.Pointer, it *iterator)

//go:linkname mapiternext runtime.mapiternext
//go:noescape
func mapiternext(it *iterator)

//go:linkname mapiterkey reflect.mapiterkey
//go:noescape
func mapiterkey(it *iterator) unsafe.Pointer

//go:linkname mapiterelem reflect.mapiterelem
//go:noescape
func mapiterelem(it *iterator) unsafe.Pointer

type eface struct{ typ, data unsafe.Pointer }

// Fields calls f for each element of the map m, with their addresses.
//
//go:noinline
func Fields(m any, f func(key, elem unsafe.Pointer)) {
	e := (*eface)(unsafe.Pointer(&m))
	var it iterator
	mapiterinit(e.typ, e.data, &it)
	for it.key != nil {
		f(it.key, it.elem)
		mapiternext(&it)
	}
}

// First is like Fields, but stops after the first element.
//
//go:noinline
func First(m any, f func(key, elem unsafe.Pointer)) {
	e := (*eface)(unsafe.Pointer(&m))
	var it iterator
	mapiterinit(e.typ, e.data, &it)
	if it.key != nil {
		f(it.key, it.elem)
	}
}

// Calls is like Fields, but calls functions for the addresses.
//
//go:noinline
func Calls(m any, f func(key, elem unsafe.Pointer)) {
	e := (*eface)(unsafe.Pointer(&m))
	it := new(iterator)
	mapiterinit(e.typ, e.data, it)
	for {
		key := mapiterkey(it)
		if key == nil {
			return
		}
		f(key, mapiterelem(it))
		mapiternext(it)
	}
}
