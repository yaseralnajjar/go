// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The program calls functions of packages that belong to the runtime, or that
// hand storage to it. See TestLowerLifetimeCallees.
package main

import (
	"hash/maphash"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unique"
	_ "unsafe"
	"weak"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

type T struct{ x, y, z int }

func newT(n int) *T { return &T{n, n + 1, n + 2} }

func (p *T) is(n int) bool { return *p == T{n, n + 1, n + 2} }

// Each of these functions releases what it allocates.

func itoa(n int) bool { return len(strconv.Itoa(n+1000)) == 4 }

func formatInt(n int) bool { return strconv.FormatInt(int64(n), 2) != "" }

func clone(n int) bool {
	b := []byte("0123456789")
	s := string(b[:n+1])
	c := strings.Clone(s)
	return c == s
}

func cut(n int) bool {
	_, after, found := strings.Cut(strconv.Itoa(n+1000), "0")
	return found && len(after) == 2
}

// Storage of each of these functions is used after it returns.

type box struct{ p *T }

var (
	kept  *T
	timer = make(chan *T, 1)
	seed  = maphash.MakeSeed()
)

func afterFunc(n int) func() bool {
	x := newT(n)
	time.AfterFunc(time.Millisecond, func() { timer <- x })
	return func() bool { return (<-timer).is(n) }
}

func reset(n int) func() bool {
	x := newT(n)
	t := time.AfterFunc(time.Hour, func() { timer <- x })
	t.Reset(time.Millisecond)
	return func() bool { return (<-timer).is(n) }
}

func finalizer(n int) func() bool {
	x := &box{newT(n)}
	runtime.SetFinalizer(x, func(x *box) { kept = x.p })
	return func() bool { return true }
}

func cleanup(n int) func() bool {
	runtime.AddCleanup(new(box), func(p *T) { kept = p }, newT(n))
	return func() bool { return true }
}

func pin(n int) func() bool {
	var p runtime.Pinner
	x := newT(n)
	p.Pin(x)
	return func() bool { p.Unpin(); return true }
}

// The runtime keeps the handle of a weak pointer in storage that is not in the
// heap, and returns it.

func weakly(n int) func() bool {
	kept = newT(n)
	ok := weak1(kept)
	return func() bool { return ok && weak.Make(kept).Value() == kept }
}

func weak1(p *T) bool { return weak.Make(p) != weak.Pointer[T]{} }

func call(n int) func() bool {
	reflect.ValueOf(func(p *T) { kept = p }).Call([]reflect.Value{reflect.ValueOf(newT(n))})
	return func() bool { return kept.is(n) }
}

// The runtime keeps the names of the new types. The declaration of the function
// that hands them over is go:noescape all the same.

func names(n int) func() bool {
	t := reflect.StructOf([]reflect.StructField{{Name: "F", Type: reflect.ArrayOf(n+1000, reflect.TypeFor[T]())}})
	return func() bool { return t.String() == "struct { F ["+strconv.Itoa(n+1000)+"]main.T }" }
}

// The deferred call matters: it makes the exit release what the owners have.

func handle(n int) func() bool {
	h := make1(n)
	return func() bool { return h.Value().p.is(n) }
}

func make1(n int) (h unique.Handle[box]) {
	defer func() { recover() }()
	x := newT(n)
	h = unique.Make(box{x})
	return h
}

func hash(n int) func() bool {
	hash1(n)
	return func() bool { return kept.is(n) }
}

func hash1(n int) {
	defer func() { recover() }()
	x := newT(n)
	if maphash.Comparable(seed, box{x}) != 0 {
		kept = x
	}
}

func main() {
	for _, f := range []struct {
		name string
		call func(int) bool
	}{
		{"itoa", itoa}, {"formatInt", formatInt}, {"clone", clone}, {"cut", cut},
	} {
		ok := f.call(9)
		before, _ := ownlive()
		for i := range 10 {
			ok = f.call(i) && ok
		}
		after, _ := ownlive()
		println(f.name, ok, "leaves", after-before)
	}
	for _, f := range []struct {
		name string
		call func(int) func() bool
	}{
		{"afterFunc", afterFunc}, {"reset", reset}, {"finalizer", finalizer}, {"cleanup", cleanup},
		{"pin", pin}, {"weakly", weakly}, {"names", names}, {"call", call}, {"handle", handle}, {"hash", hash},
	} {
		check := f.call(1)
		// If something was released by mistake, this uses it again.
		list := make([]*T, 100)
		for i := range list {
			list[i] = newT(-i)
		}
		if !check() {
			println(f.name, "uses released storage")
			os.Exit(1)
		}
	}
}
