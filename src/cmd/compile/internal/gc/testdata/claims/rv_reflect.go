// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_reflect uses the parts of package reflect that move words of values
// without their types: calls with many arguments and results, functions and
// types that reflect makes, and growing and swapping of slices.
package main

import (
	"fmt"
	"reflect"

	"progs/live"
)

type item struct {
	v    int
	next *item
}

type big struct {
	a, b *item
	s    string
	l    []*item
	n    [2]int
}

type mixed struct {
	p *item
	f float64
	s string
	e any
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func text(v int) string { return fmt.Sprint("text ", v) }

func newBig(v int) big {
	return big{a: newItem(v), b: newItem(v + 1), s: text(v), l: []*item{newItem(v + 2)}}
}

func (b big) ok(v int) bool {
	return b.a.v == v && b.b.v == v+1 && b.s == text(v) && b.l[0].v == v+2
}

// Many has arguments and results in registers and in memory.
func (b big) Many(p *item, s string, x big, e any, l []*item, m mixed) (*item, string, big, any, mixed) {
	b, x = x, b
	old := p
	p = newItem(p.v + 1)
	old.next = p
	return p, s + "!", b, x, mixed{old, m.f + 1, m.s, l}
}

type manyer interface {
	Many(p *item, s string, x big, e any, l []*item, m mixed) (*item, string, big, any, mixed)
}

func checkMany(v int, f func(p *item, s string, x big, e any, l []*item, m mixed) (*item, string, big, any, mixed)) {
	x, l := newBig(v+10), []*item{newItem(v)}
	p, s, y, e, m := f(newItem(v), text(v), x, l[0], l, mixed{l[0], 1.5, text(v + 1), nil})
	live.Churn()
	live.Check(p.v == v+1 && s == text(v)+"!", "results in registers")
	live.Check(y.ok(v+10) && x.ok(v+10) && e.(big).ok(v), "structures")
	live.Check(m.p.v == v && m.p.next == p && m.f == 2.5 && m.s == text(v+1) && m.e.([]*item)[0].v == v, "mixed result")
}

func calls(v int) {
	b := newBig(v)
	checkMany(v, b.Many)
	checkMany(v, reflect.ValueOf(b).MethodByName("Many").Interface().(func(p *item, s string, x big, e any, l []*item, m mixed) (*item, string, big, any, mixed)))
	var i manyer = &b
	checkMany(v, reflect.ValueOf(&i).Elem().Method(0).Interface().(func(p *item, s string, x big, e any, l []*item, m mixed) (*item, string, big, any, mixed)))
	f := reflect.ValueOf(b.Many)
	g := reflect.MakeFunc(f.Type(), func(args []reflect.Value) []reflect.Value {
		live.Churn()
		return f.Call(args)
	})
	checkMany(v, g.Interface().(func(p *item, s string, x big, e any, l []*item, m mixed) (*item, string, big, any, mixed)))
	b = big{}
	live.Churn()
	h := reflect.MakeFunc(reflect.TypeFor[func(*item, ...string) (string, error)](), func(args []reflect.Value) []reflect.Value {
		return []reflect.Value{args[1].Index(args[1].Len() - 1), reflect.Zero(reflect.TypeFor[error]())}
	}).Interface().(func(*item, ...string) (string, error))
	s, err := h(newItem(v), text(v), text(v+1))
	live.Churn()
	live.Check(s == text(v+1) && err == nil, "variadic function")
}

func slices(v int) {
	s := reflect.New(reflect.TypeFor[[]big]()).Elem()
	for i := range 5 {
		s.Set(reflect.Append(s, reflect.ValueOf(newBig(v+i))))
	}
	s.Grow(20)
	s.SetLen(7)
	s.Index(6).Set(s.Index(0))
	live.Churn()
	live.Check(s.Index(5).IsZero() && s.Index(6).Interface().(big).ok(v), "grown slice")
	swap := reflect.Swapper(s.Interface())
	swap(0, 4)
	swap(1, 6)
	live.Churn()
	x := s.Interface().([]big)
	live.Check(x[0].ok(v+4) && x[4].ok(v) && x[1].ok(v) && x[6].ok(v+1), "swapped elements")
	reflect.Copy(s.Slice(1, 7), s)
	live.Churn()
	live.Check(x[1].ok(v+4) && x[2].ok(v) && x[5].ok(v), "copied elements")
	s.SetLen(3)
	s.Set(reflect.AppendSlice(s, s))
	s.SetCap(6)
	a := s.Slice(0, 2).Convert(reflect.TypeFor[[2]big]()).Interface().([2]big)
	s.Clear()
	s.SetZero()
	live.Churn()
	live.Check(a[0].ok(v+4) && a[1].ok(v+4), "array")
	names := []string{text(1), text(2), text(3)}
	reflect.Swapper(names)(0, 2)
	any2 := []any{newItem(1), text(2), 3}
	reflect.Swapper(any2)(0, 1)
	live.Churn()
	live.Check(names[0] == text(3) && any2[0] == text(2) && any2[1].(*item).v == 1, "swapped words")
}

func types(v int) {
	bt, it := reflect.TypeFor[big](), reflect.TypeFor[any]()
	t := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.ArrayOf(3, bt)},
		{Name: "B", Type: it},
		{Name: "C", Type: reflect.MapOf(reflect.TypeFor[string](), bt)},
		{Name: "D", Type: reflect.FuncOf([]reflect.Type{it}, []reflect.Type{bt}, false)},
	})
	x := reflect.New(t).Elem()
	x.Field(0).Index(1).Set(reflect.ValueOf(newBig(v)))
	x.Field(1).Set(reflect.ValueOf(newBig(v + 1)))
	x.Field(2).Set(reflect.MakeMap(t.Field(2).Type))
	for i := range 12 {
		x.Field(2).SetMapIndex(reflect.ValueOf(text(i)), reflect.ValueOf(newBig(v+i)))
	}
	x.Field(3).Set(reflect.MakeFunc(t.Field(3).Type, func(args []reflect.Value) []reflect.Value {
		return []reflect.Value{args[0].Elem()}
	}))
	y := reflect.New(t).Elem()
	y.Set(x)
	x.SetZero()
	live.Churn()
	live.Check(y.Field(0).Index(1).Interface().(big).ok(v) && y.Field(1).Interface().(big).ok(v+1), "structure made by reflect")
	z := y.Field(3).Call([]reflect.Value{y.Field(1)})[0].Interface().(big)
	n := 0
	key, elem := reflect.New(reflect.TypeFor[string]()).Elem(), reflect.New(bt).Elem()
	iter := y.Field(2).MapRange()
	for iter.Next() {
		key.SetIterKey(iter)
		elem.SetIterValue(iter)
		y.Field(2).SetMapIndex(iter.Key(), reflect.Value{})
		live.Churn()
		b := elem.Interface().(big)
		live.Check(b.ok(b.a.v) && key.String() == text(b.a.v-v), "element of a map")
		n++
	}
	iter.Reset(y.Field(2))
	live.Check(n == 12 && !iter.Next(), "map")
	y.Field(0).SetZero()
	y.SetZero()
	live.Churn()
	live.Check(z.ok(v+1), "result")
	for k, e := range reflect.ValueOf(map[string]big{text(v): newBig(v)}).Seq2() {
		live.Churn()
		live.Check(e.Interface().(big).ok(v) && k.String() == text(v), "iterator")
	}
}

func channels(v int) {
	c := reflect.MakeChan(reflect.TypeFor[chan big](), 2)
	c.Send(reflect.ValueOf(newBig(v)))
	live.Check(c.TrySend(reflect.ValueOf(newBig(v+1))), "send")
	live.Check(!c.TrySend(reflect.ValueOf(newBig(v+2))), "send to a full channel")
	live.Churn()
	x, ok := c.TryRecv()
	live.Check(ok && x.Interface().(big).ok(v), "receive")
	i, y, _ := reflect.Select([]reflect.SelectCase{
		{Dir: reflect.SelectRecv, Chan: c},
		{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(make(chan int))},
	})
	live.Churn()
	live.Check(i == 0 && y.Interface().(big).ok(v+1) && x.Interface().(big).ok(v), "select")
	c.Send(x)
	c.Close()
}

func round(i int) {
	calls(i)
	slices(i)
	types(i)
	channels(i)
}

func main() { live.Main("rv_reflect", round) }
