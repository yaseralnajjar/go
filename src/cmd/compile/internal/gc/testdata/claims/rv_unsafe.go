// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_unsafe uses the patterns that the documentation of package unsafe allows.
package main

import (
	"fmt"
	"math"
	"reflect"
	"sync/atomic"
	"unsafe"

	"progs/live"
)

type item struct {
	v    int
	next *item
}

type record struct {
	n    int
	a    [4]*item
	name string
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func newRecord(v int) *record {
	r := &record{n: v, name: fmt.Sprint("record ", v)}
	for i := range r.a {
		r.a[i] = newItem(v + i)
	}
	return r
}

// offset walks over the fields of an object by numbers.
//
//go:noinline
func offset(v int) int {
	r := newRecord(v)
	sum := 0
	for i := range uintptr(4) {
		p := *(**item)(unsafe.Pointer(uintptr(unsafe.Pointer(r)) + unsafe.Offsetof(r.a) + i*unsafe.Sizeof(r.a[0])))
		*(**item)(unsafe.Add(unsafe.Pointer(r), unsafe.Offsetof(r.a)+i*8)) = nil
		live.Churn()
		sum += p.v - v
	}
	return sum
}

// field returns the address of a field of an object that nobody else has.
//
//go:noinline
func field(v int) *string {
	r := newRecord(v)
	return (*string)(unsafe.Pointer(uintptr(unsafe.Pointer(r)) + unsafe.Offsetof(r.name)))
}

// align clears the low bits of an address in an object.
//
//go:noinline
func align(v int) *[4]uint64 {
	b := make([]byte, 256)
	b[128] = byte(v)
	p := unsafe.Pointer(&b[128+v%8])
	return (*[4]uint64)(unsafe.Pointer(uintptr(p) &^ 63))
}

// headers changes slices and strings through their headers.
//
//go:noinline
func headers(v int) (string, []*item) {
	r := newRecord(v)
	var s string
	b := []byte(r.name)
	hs, hb := (*reflect.StringHeader)(unsafe.Pointer(&s)), (*reflect.SliceHeader)(unsafe.Pointer(&b))
	hs.Data = hb.Data
	hs.Len = hb.Len
	b = nil
	live.Churn()
	l := r.a[:0:0]
	h := (*reflect.SliceHeader)(unsafe.Pointer(&l))
	h.Data = uintptr(unsafe.Pointer(&r.a))
	h.Len, h.Cap = 4, 4
	return s, l
}

// addresses uses the results of methods of package reflect.
//
//go:noinline
func addresses(v int) int {
	p := (*item)(unsafe.Pointer(reflect.ValueOf(newItem(v)).Pointer()))
	q := (*item)(reflect.ValueOf(&struct{ i item }{item{v: v + 1}}).Elem().Field(0).Addr().UnsafePointer())
	live.Churn()
	return p.v + q.v
}

// convert looks at the words of a value with another type.
//
//go:noinline
func convert(v int) any {
	var x any = newItem(v)
	w := *(*[2]unsafe.Pointer)(unsafe.Pointer(&x))
	x = nil
	live.Churn()
	y := *(*any)(unsafe.Pointer(&w))
	w = [2]unsafe.Pointer{}
	live.Churn()
	f := float64(v)
	live.Check(math.Float64bits(f) == *(*uint64)(unsafe.Pointer(&f)), "number")
	return y
}

type node struct {
	next unsafe.Pointer // *node
	v    *item
}

// stack is a list that several goroutines change without a lock.
type stack struct{ head unsafe.Pointer }

func (s *stack) push(v *item) {
	n := &node{v: v}
	for {
		old := atomic.LoadPointer(&s.head)
		n.next = old
		if atomic.CompareAndSwapPointer(&s.head, old, unsafe.Pointer(n)) {
			return
		}
	}
}

func (s *stack) pop() *item {
	for {
		old := atomic.LoadPointer(&s.head)
		if old == nil {
			return nil
		}
		next := atomic.LoadPointer(&(*node)(old).next)
		if atomic.CompareAndSwapPointer(&s.head, old, next) {
			return (*node)(old).v
		}
	}
}

func concurrent(v int) {
	var s stack
	sums := make(chan int)
	for g := range 4 {
		go func() {
			sum := 0
			for i := range 50 {
				s.push(newItem(v + g*50 + i))
				if p := s.pop(); p != nil {
					sum += p.v - v
				}
			}
			sums <- sum
		}()
	}
	sum := 0
	for range 4 {
		sum += <-sums
	}
	for p := s.pop(); p != nil; p = s.pop() {
		sum += p.v - v
	}
	live.Check(sum == 199*200/2, "stack")
}

func round(i int) {
	live.Check(offset(i) == 6, "offset")
	s := field(i)
	live.Churn()
	live.Check(*s == fmt.Sprint("record ", i), "field")
	a := align(i)
	live.Churn()
	live.Check(a[0]&0xff == 0 && (*[32]byte)(unsafe.Pointer(a))[0] == 0 || a[0]&0xff == uint64(byte(i)), "align")
	n, l := headers(i)
	live.Churn()
	live.Check(n == fmt.Sprint("record ", i) && l[3].v == i+3, "headers")
	live.Check(addresses(i) == 2*i+1, "addresses")
	x := convert(i)
	live.Churn()
	live.Check(x.(*item).v == i, "convert")
	concurrent(i)
}

func main() { live.Main("rv_unsafe", round) }
