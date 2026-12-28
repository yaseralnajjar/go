// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Reflection checks calls, functions and copies that package reflect makes.
package main

import (
	"reflect"
	"strconv"

	"progs/live"
)

type item struct {
	v    int
	name string
}

type record struct {
	P    *item
	Name string
	List []*item
	Any  any
	M    map[string]*item
}

type server struct{ last *item }

// Swap has its arguments and result in registers.
func (s *server) Swap(p *item, name string) (*item, string) {
	old := s.last
	s.last = p
	live.Churn()
	return old, name + strconv.Itoa(p.v)
}

// Large has its argument and result in memory.
func (s *server) Large(a [3]*item) [3]*item {
	s.last = a[0]
	a[0], a[2] = a[2], a[0]
	a[1] = newItem(a[1].v + 1)
	live.Churn()
	return a
}

var kept = newItem(77)

//go:noinline
func newItem(v int) *item { return &item{v, strconv.Itoa(v)} }

func round(i int) {
	// A function made by reflection returns older storage again and again.
	f := reflect.MakeFunc(reflect.TypeFor[func(*item) (*item, []*item)](), func(in []reflect.Value) []reflect.Value {
		p := in[0].Interface().(*item)
		return []reflect.Value{reflect.ValueOf(kept), reflect.ValueOf([]*item{p, kept})}
	}).Interface().(func(*item) (*item, []*item))
	for range 3 {
		p, s := f(newItem(i))
		live.Churn()
		live.Check(p == kept && s[0].v == i && s[1] == kept, "MakeFunc")
	}
	g := reflect.MakeFunc(reflect.TypeFor[func([3]*item) [3]*item](), func(in []reflect.Value) []reflect.Value {
		return in
	}).Interface().(func([3]*item) [3]*item)
	a := g([3]*item{newItem(i), kept, newItem(1)})
	live.Churn()
	live.Check(a[0].v == i && a[1] == kept && a[2].v == 1, "MakeFunc with values in memory")

	// Method values, called directly and by reflection.
	s := &server{}
	v := reflect.ValueOf(s)
	swap := v.MethodByName("Swap").Interface().(func(*item, string) (*item, string))
	p := newItem(i)
	old, name := swap(p, "a")
	live.Churn()
	live.Check(old == nil && name == "a"+p.name && s.last == p && p.v == i, "method value")
	old, _ = swap(newItem(i+1), "b")
	live.Churn()
	live.Check(old == p && s.last.v == i+1 && p.name == strconv.Itoa(i), "second call of a method value")

	large := v.MethodByName("Large").Interface().(func([3]*item) [3]*item)
	a = [3]*item{newItem(1), newItem(2), newItem(3)}
	b := large(a)
	live.Churn()
	live.Check(b[0].v == 3 && b[1].v == 3 && b[2].v == 1 && a[0].v == 1 && a[1].v == 2, "method value with values in memory")

	out := v.Method(1).Call([]reflect.Value{reflect.ValueOf(p), reflect.ValueOf("c")})
	live.Churn()
	live.Check(out[0].Interface().(*item) == b[2] && out[1].String() == "c"+p.name, "Call")

	// Fields, elements and copies.
	r := &record{P: p, Name: name, List: []*item{p, newItem(2)}, Any: newItem(3), M: map[string]*item{"x": p}}
	e := reflect.ValueOf(r).Elem()
	copied := reflect.New(e.Type()).Elem()
	copied.Set(e)
	e.Field(0).Set(reflect.ValueOf(newItem(5)))
	e.FieldByName("List").Set(reflect.Append(e.Field(2), reflect.ValueOf(newItem(6))))
	e.Field(3).SetZero()
	e.Field(4).SetMapIndex(reflect.ValueOf("y"), reflect.ValueOf(newItem(7)))
	live.Churn()
	c := copied.Interface().(record)
	live.Check(c.P == p && c.Any.(*item).v == 3 && len(c.List) == 2 && c.M["y"].v == 7, "copy of a struct")
	live.Check(r.P.v == 5 && r.List[2].v == 6 && r.Any == nil, "changed fields")
	live.Check(reflect.DeepEqual(c.List, []*item{newItem(i), newItem(2)}), "DeepEqual")

	n := 0
	for it := e.Field(4).MapRange(); it.Next(); {
		k, x := it.Key().String(), it.Value().Interface().(*item)
		e.Field(4).SetMapIndex(it.Key(), reflect.Value{})
		live.Churn()
		n += len(k) + x.v
	}
	live.Check(n == 2+i+7 && len(r.M) == 0, "MapRange")

	ch := reflect.MakeChan(reflect.TypeFor[chan *item](), 1)
	ch.Send(reflect.ValueOf(newItem(i)))
	_, x, ok := reflect.Select([]reflect.SelectCase{{Dir: reflect.SelectRecv, Chan: ch}})
	live.Churn()
	live.Check(ok && x.Interface().(*item).v == i, "Select")

	// A type that did not exist before. Package reflect keeps it.
	t := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[any]()},
		{Name: "B", Type: reflect.TypeFor[*item]()},
	})
	z := reflect.New(t).Elem()
	z.Field(0).Set(z)
	z.Field(1).Set(reflect.ValueOf(p))
	y := z.Interface()
	z.SetZero()
	live.Churn()
	live.Check(reflect.ValueOf(y).Field(1).Interface().(*item).v == i, "StructOf")
}

func main() { live.Main("reflection", round) }
