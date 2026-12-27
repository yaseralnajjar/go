// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The program calls functions of packages that belong to the runtime, or that
// hand storage to it. See TestLowerLifetimeCallees.
package main

import (
	"context"
	"hash/maphash"
	"internal/godebug"
	"internal/synctest"
	"iter"
	"os"
	"reflect"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unique"
	"unsafe"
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

func timerChannel(n int) func() bool {
	c := timerChannel1()
	return func() bool { return !(<-c).IsZero() }
}

func timerChannel1() <-chan time.Time {
	t := time.NewTimer(time.Millisecond)
	return t.C
}

func labels(n int) func() bool {
	labels1(n)
	return func() bool {
		var b strings.Builder
		pprof.Lookup("goroutine").WriteTo(&b, 1)
		pprof.SetGoroutineLabels(context.Background())
		return strings.Contains(b.String(), `"key1001":"value1001"`)
	}
}

func labels1(n int) {
	s := strconv.Itoa(n + 1000)
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("key"+s, "value"+s)))
}

var setting = godebug.New("#callees")

func setenv(n int) func() bool {
	os.Setenv("GODEBUG", "clobberfree=1,callees="+strconv.Itoa(n+1000))
	return func() bool { return setting.Value() == "1001" && strings.HasSuffix(os.Getenv("GODEBUG"), "=1001") }
}

// Other packages declare these functions of the runtime like this, too. They
// copy pointers from one operand to storage behind another.

//go:noescape
//go:linkname mapassign reflect.mapassign
func mapassign(t, m, key, val unsafe.Pointer)

func assign(n int) func() bool {
	m := make(map[int]*T)
	assign1(m, n)
	return func() bool { return m[n].is(n) }
}

//go:noinline
func assign1(m map[int]*T, n int) {
	x := newT(n)
	var i any = m
	w := (*[2]unsafe.Pointer)(unsafe.Pointer(&i))
	mapassign(w[0], w[1], unsafe.Pointer(&n), unsafe.Pointer(&x))
}

// The result of entry is in the tables of a map that nothing else refers to.

//go:noescape
//go:linkname mapaccess reflect.mapaccess
func mapaccess(t, m, key unsafe.Pointer) unsafe.Pointer

//go:noinline
func table() map[int]T {
	m := make(map[int]T)
	for i := range 20 {
		m[i] = T{i, i + 1, i + 2}
	}
	return m
}

func entry(n int) *T {
	m := table()
	var i any = m
	w := (*[2]unsafe.Pointer)(unsafe.Pointer(&i))
	return (*T)(mapaccess(w[0], w[1], unsafe.Pointer(&n)))
}

// The same without a function of the runtime. A small map has a single group,
// which gets the elements in order.

//go:noinline
func smallTable() map[int]T {
	m := make(map[int]T)
	for i := range 5 {
		m[i] = *newT(i)
	}
	return m
}

func slot(n int) *T {
	h := (*struct {
		used, seed uint64
		group      *struct {
			ctrl  uint64
			slots [8]struct {
				key  int
				elem T
			}
		}
	})(reflect.ValueOf(smallTable()).UnsafePointer())
	return &h.group.slots[n].elem
}

// If an interface gets the elements of a map without a copy, it refers to them.
func setIterValue(n int) *T {
	iter := reflect.ValueOf(table()).MapRange()
	var x any
	for iter.Next() {
		if iter.Key().Int() == int64(n) {
			reflect.ValueOf(&x).Elem().SetIterValue(iter)
			break
		}
	}
	t := x.(T)
	table()
	if t2 := x.(T); t2 != t {
		return nil
	}
	return &t
}

func setIterKey(n int) *T {
	m := make(map[T]int)
	for i := range 20 {
		m[*newT(i)] = i
	}
	iter := reflect.ValueOf(m).MapRange()
	var x any
	for iter.Next() {
		if iter.Value().Int() == int64(n) {
			reflect.ValueOf(&x).Elem().SetIterKey(iter)
			break
		}
	}
	t := x.(T)
	table()
	if x.(T) != t {
		return nil
	}
	return &t
}

// These functions get storage back that they have handed over, and return it.

func returned(f func(int) *T) func(int) func() bool {
	return func(n int) func() bool {
		x := f(n)
		return func() bool { return x.is(n) }
	}
}

func weakValue(n int) *T {
	x := newT(n)
	w := weak.Make(x)
	y := w.Value()
	runtime.KeepAlive(x)
	return y
}

func atomicValue(n int) *T {
	var v atomic.Value
	x := newT(n)
	v.Store(x)
	return v.Load().(*T)
}

func pull(n int) *T {
	x := newT(n)
	next, _ := iter.Pull(func(yield func(*T) bool) { yield(x) })
	y, _ := next()
	next()
	return y
}

// The coroutine ends the goroutine that waits for it. The deferred function
// still needs the closure of that.
func pullExit(n int) *T {
	x := *newT(n)
	go func() {
		defer func() { y := x; runtime.Gosched(); timer <- &y }()
		next, _ := iter.Pull(func(yield func(int) bool) { runtime.Goexit() })
		next()
	}()
	return <-timer
}

func bubble(n int) *T {
	synctest.Run(func() {
		x := newT(n)
		go func() { kept = x }()
		synctest.Wait()
	})
	return kept
}

func makeFunc(n int) *T {
	x := newT(n)
	f := reflect.MakeFunc(reflect.TypeFor[func(*T) *T](), func(args []reflect.Value) []reflect.Value { return args })
	return f.Interface().(func(*T) *T)(x)
}

func set(n int) *T {
	var b [2]box
	x := newT(n)
	reflect.ValueOf(&b).Elem().Index(1).Set(reflect.ValueOf(box{x}))
	return b[1].p
}

func received(n int) *T {
	c := make(chan box, 1)
	x := newT(n)
	reflect.Select([]reflect.SelectCase{{Dir: reflect.SelectSend, Chan: reflect.ValueOf(c), Send: reflect.ValueOf(box{x})}})
	v, _ := reflect.ValueOf(c).Recv()
	return v.Interface().(box).p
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
		{"timerChannel", timerChannel}, {"labels", labels}, {"setenv", setenv}, {"assign", assign},
		{"weakValue", returned(weakValue)}, {"atomicValue", returned(atomicValue)}, {"pull", returned(pull)},
		{"pullExit", returned(pullExit)}, {"bubble", returned(bubble)}, {"makeFunc", returned(makeFunc)},
		{"set", returned(set)}, {"received", returned(received)}, {"entry", returned(entry)},
		{"setIterValue", returned(setIterValue)},
		{"slot", returned(slot)}, {"setIterKey", returned(setIterKey)},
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
