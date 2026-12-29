// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Package lk_graph finds out why objects are not free: what they refer to,
// which of these references are in cycles, and whether anything else has a claim
// on the objects. It refers to them by address only, so it has no claims itself.
package lk_graph

import (
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

// These take an unsafe.Pointer in the runtime. A claim on it could be one on an
// object that is dead.

//go:linkname ownclaimcount runtime.ownclaimcount
func ownclaimcount(p uintptr) int

//go:linkname ownsame runtime.ownsame
func ownsame(p, q uintptr) bool

//go:linkname ownisobject runtime.ownisobject
func ownisobject(p uintptr) bool

type edge struct {
	from, to, slot uintptr
	path           string
	self           bool // within one object, which does not count
}

type object struct {
	typ  reflect.Type // nil if not known
	n    int
	refs int // from other objects of the graph
	leaf bool
}

// A Graph has the objects that Add has found.
type Graph struct {
	Leaves  []string // types whose objects are not looked into
	objects map[uintptr]*object
	order   []uintptr
	edges   []edge
	typed   []uintptr
	raw     []uintptr
	cur     uintptr
	done    map[uintptr]bool
}

func pointer(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// Live returns the number of live objects after a grace period.
func Live() int64 {
	for range 5 {
		time.Sleep(time.Millisecond)
		debug.FreeOSMemory()
	}
	n, _ := ownlive()
	return n
}

// Unsettled returns the number of live objects now.
func Unsettled() int64 {
	n, _ := ownlive()
	return n
}

// Alive reports whether there is an object at p.
func Alive(p uintptr) bool { return p != 0 && ownisobject(p) && ownclaimcount(p) > 0 }

func baseOf(p uintptr) uintptr {
	p &^= 7
	for ownsame(p, p-8) {
		p -= 8
	}
	return p
}

func (g *Graph) visit(slot, p uintptr, path string, t reflect.Type, n int) {
	if !Alive(p) {
		return
	}
	b := baseOf(p)
	if slot != 0 {
		g.edges = append(g.edges, edge{g.cur, b, slot, path, b == g.cur})
	}
	o := g.objects[b]
	if o == nil {
		o = new(object)
		g.objects[b] = o
		g.order = append(g.order, b)
	}
	if slot != 0 && b != g.cur {
		o.refs++
	}
	if o.typ == nil && t != nil && p == b {
		o.typ, o.n = t, n
		o.leaf = slices.Contains(g.Leaves, t.String())
		g.typed = append(g.typed, b)
	} else if o.typ == nil {
		g.raw = append(g.raw, b)
	}
}

// direct reports whether an interface has values of type t in its data word.
func direct(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return true
	case reflect.Struct:
		return t.NumField() == 1 && direct(t.Field(0).Type)
	case reflect.Array:
		return t.Len() == 1 && direct(t.Elem())
	}
	return false
}

// walk visits what the value of type t at addr refers to.
func (g *Graph) walk(t reflect.Type, addr uintptr, path string) {
	word := func(i uintptr) uintptr { return *(*uintptr)(pointer(addr + i*8)) }
	switch t.Kind() {
	case reflect.Pointer:
		g.visit(addr, word(0), path, t.Elem(), 1)
	case reflect.Map, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		g.visit(addr, word(0), path, nil, 0)
	case reflect.String:
		g.visit(addr, word(0), path, reflect.TypeFor[byte](), int(word(1)))
	case reflect.Slice:
		g.visit(addr, word(0), path, t.Elem(), int(word(2)))
	case reflect.Interface:
		v := reflect.NewAt(t, pointer(addr)).Elem()
		if v.IsNil() {
			return
		}
		if dyn := v.Elem().Type(); direct(dyn) {
			g.walk(dyn, addr+8, path)
		} else {
			g.visit(addr+8, word(1), path, dyn, 1)
		}
	case reflect.Struct:
		if t.PkgPath() == "sync/atomic" && strings.HasPrefix(t.Name(), "Pointer[") {
			g.visit(addr, word(0), path, t.Field(0).Type.Elem().Elem(), 1)
			return
		}
		for i := range t.NumField() {
			f := t.Field(i)
			g.walk(f.Type, addr+f.Offset, path+"."+f.Name)
		}
	case reflect.Array:
		switch t.Elem().Kind() {
		case reflect.Pointer, reflect.Struct, reflect.Interface, reflect.String, reflect.Slice, reflect.Array:
			for i := range t.Len() {
				g.walk(t.Elem(), addr+uintptr(i)*t.Elem().Size(), path)
			}
		}
	}
}

// Add adds the object of type t at p, and all that it leads to. It looks at
// objects whose type is not known, such as closures and maps, word by word.
func (g *Graph) Add(p uintptr, t reflect.Type) {
	if g.objects == nil {
		g.objects = map[uintptr]*object{}
		g.done = map[uintptr]bool{}
	}
	g.visit(0, p, "", t, 1)
	for len(g.typed)+len(g.raw) > 0 {
		if n := len(g.typed); n > 0 {
			b := g.typed[n-1]
			g.typed = g.typed[:n-1]
			o := g.objects[b]
			if g.done[b] || o.leaf {
				continue
			}
			g.done[b] = true
			g.cur = b
			if o.typ.Kind() != reflect.Uint8 {
				for i := range o.n {
					g.walk(o.typ, b+uintptr(i)*o.typ.Size(), "")
				}
			}
			continue
		}
		n := len(g.raw)
		b := g.raw[n-1]
		g.raw = g.raw[:n-1]
		if g.done[b] {
			continue
		}
		g.done[b] = true
		g.cur = b
		for p := b; ownsame(b, p); p += 8 {
			g.visit(p, *(*uintptr)(pointer(p)), fmt.Sprintf("+%d", p-b), nil, 0)
		}
	}
}

func (g *Graph) name(b uintptr) string {
	if o := g.objects[b]; o.typ != nil {
		if o.n != 1 {
			return fmt.Sprintf("[%d]%v", o.n, o.typ)
		}
		return o.typ.String()
	}
	return "object"
}

// Print prints the objects, those with claims from outside of the graph, and the
// references in cycles or between them.
func (g *Graph) Print() {
	core := map[uintptr]bool{}
	for _, b := range g.order {
		core[b] = true
	}
	for changed := true; changed; {
		changed = false
		in, out := map[uintptr]bool{}, map[uintptr]bool{}
		for _, e := range g.edges {
			if !e.self && core[e.from] && core[e.to] {
				out[e.from], in[e.to] = true, true
			}
		}
		for b := range core {
			if !in[b] || !out[b] {
				delete(core, b)
				changed = true
			}
		}
	}
	var names, outside []string
	for _, b := range g.order {
		names = append(names, g.name(b))
		if n := ownclaimcount(b); n != g.objects[b].refs {
			outside = append(outside, fmt.Sprintf("%s %d", g.name(b), n-g.objects[b].refs))
		}
	}
	fmt.Printf("  %d objects: %s\n", len(names), strings.Join(names, ", "))
	fmt.Printf("  claims from outside: %s\n", strings.Join(outside, ", "))
	for _, e := range g.edges {
		if !e.self && core[e.from] && core[e.to] {
			fmt.Printf("  in cycles: %s%s -> %s\n", g.name(e.from), e.path, g.name(e.to))
		}
	}
}

// Slots returns the addresses of the fields with the given names, such as
// "http.conn.r".
func (g *Graph) Slots(names []string) (list []uintptr) {
	for _, e := range g.edges {
		if slices.Contains(names, g.name(e.from)+e.path) {
			list = append(list, e.slot)
		}
	}
	return list
}

// Cut clears the given fields. It returns the number of objects that this frees.
func Cut(slots []uintptr) int64 {
	before := Live()
	// Hold all of the objects with these fields until the last one is clear. Without that,
	// the first store could free some of them, or be the reason that they are going to be
	// free, and then nobody may write to them.
	held := make([]unsafe.Pointer, 0, len(slots))
	for _, p := range slots {
		if Alive(p) {
			held = append(held, pointer(p))
		}
	}
	for _, p := range held {
		*(*unsafe.Pointer)(p) = nil
	}
	clear(held)
	return before - Live()
}
