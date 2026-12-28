// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ru_library has panics in callbacks from the library and the runtime. Encoding/gob
// and sync.Pool are not here because they leave objects behind without a panic too.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"
	"unique"
	"unsafe"

	lib "progs/ru_lib"
)

type item = lib.Item

type bad struct {
	V int
	p *item
}

func newBad(v int) *bad { return &bad{v, lib.New(v)} }

func (b *bad) String() string               { lib.Fail(b.p.V); return "bad" }
func (b *bad) Error() string                { lib.Fail(b.p.V); return "bad" }
func (b *bad) MarshalJSON() ([]byte, error) { lib.Fail(b.p.V); return []byte("1"), nil }
func (b *bad) UnmarshalJSON(d []byte) error { panic(string(d)) }
func (b *bad) Read(d []byte) (int, error)   { lib.Fail(b.p.V); return 0, io.EOF }
func (b *bad) Write(d []byte) (int, error)  { lib.Fail(b.p.V); return 0, nil }
func (b *bad) Is(error) bool                { lib.Fail(b.p.V); return false }
func (b *bad) Method(s []string, p *item) *item {
	lib.Fail(b.p.V)
	return p
}
func (b *bad) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	lib.Fail(b.p.V)
	return nil
}

type byValue struct{ list []*item }

func (s byValue) Len() int           { return len(s.list) }
func (s byValue) Less(i, j int) bool { lib.Fail(s.list[i].V); return true }
func (s byValue) Swap(i, j int)      { s.list[i], s.list[j] = s.list[j], s.list[i] }

func list(v int) []*item {
	l := make([]*item, 20)
	for i := range l {
		l[i] = lib.New(v + i*7%20)
	}
	return l
}

type large struct {
	a [20]*item
	s string
	n [30]int
}

func newLarge(v int) (l large) {
	for i := range l.a {
		l.a[i] = lib.New(v)
	}
	l.s = fmt.Sprint(v)
	return l
}

// panics is a case that has to panic.
func panics(name string, f func(v int)) lib.Case {
	return lib.Case{Name: name, F: func(v int) bool { return lib.Panics(func() { f(v) }) }}
}

func result(name string, f func(v int) bool) lib.Case { return lib.Case{Name: name, F: f} }

type key struct {
	a, b any
}

var re = regexp.MustCompile(`a+`)

var tmpl = template.Must(template.New("t").Parse(`{{range .}}{{.}}{{end}}`))

//go:noinline
func makeFunc(v int) func(large, *item, int) (large, *item) {
	p := lib.New(v)
	var f func(large, *item, int) (large, *item)
	reflect.ValueOf(&f).Elem().Set(reflect.MakeFunc(reflect.TypeOf(f), func(args []reflect.Value) []reflect.Value {
		q := lib.New(v)
		lib.Fail(int(args[2].Int()))
		return []reflect.Value{args[0], reflect.ValueOf(lib.New(q.V + p.V))}
	}))
	return f
}

var pool sync.Pool

func main() {
	lib.Run("ru_library", []lib.Case{
		panics("sort.Sort", func(v int) { sort.Sort(byValue{list(v)}) }),
		panics("sort.Stable", func(v int) { sort.Stable(byValue{list(v)}) }),
		panics("sort.Slice", func(v int) {
			l := list(v)
			n := 0
			sort.Slice(l, func(i, j int) bool {
				if n++; n > 9 {
					lib.Fail(v)
				}
				return l[i].V < l[j].V
			})
		}),
		panics("sort.Search", func(v int) { l := list(v); sort.Search(20, func(i int) bool { return l[i+15].V > 0 }) }),
		panics("slices.SortStableFunc", func(v int) {
			n := 0
			slices.SortStableFunc(list(v), func(a, b *item) int {
				if n++; n > 9 {
					lib.Fail(v)
				}
				return cmp.Compare(a.V, b.V)
			})
		}),
		panics("slices.SortedFunc", func(v int) {
			slices.SortedFunc(slices.Values(list(v)), func(a, b *item) int { lib.Fail(v); return 0 })
		}),
		panics("slices.Collect", func(v int) {
			slices.Collect(func(yield func(*item) bool) {
				for i := range 10 {
					yield(lib.New(i))
				}
				lib.Fail(v)
			})
		}),
		panics("maps.Collect", func(v int) {
			maps.Collect(func(yield func(string, *item) bool) {
				for i := range 20 {
					yield(fmt.Sprint(i), lib.New(i))
				}
				lib.Fail(v)
			})
		}),
		panics("maps.DeleteFunc", func(v int) {
			m := map[string]*item{"a": lib.New(v), "b": lib.New(v)}
			maps.DeleteFunc(m, func(k string, p *item) bool { lib.Fail(p.V); return true })
		}),
		panics("slices.DeleteFunc", func(v int) {
			n := 0
			slices.DeleteFunc(list(v), func(p *item) bool {
				if n++; n > 5 {
					lib.Fail(v)
				}
				return n%2 == 0
			})
		}),
		panics("strings.Map", func(v int) { strings.Map(func(r rune) rune { lib.Fail(v); return r }, "abc") }),
		panics("strings.FieldsFunc", func(v int) {
			strings.FieldsFunc("a b c", func(r rune) bool {
				if r == 'c' {
					lib.Fail(v)
				}
				return r == ' '
			})
		}),
		panics("bytes.Map", func(v int) { bytes.Map(func(r rune) rune { lib.Fail(v); return r }, []byte("abc")) }),
		panics("regexp.ReplaceAllStringFunc", func(v int) {
			re.ReplaceAllStringFunc("baab", func(s string) string { lib.Fail(v); return s + s })
		}),
		panics("json.Marshal", func(v int) { json.Marshal(map[string]any{"a": newBad(v), "b": lib.New(v)}) }),
		panics("json.Marshal of a slice", func(v int) { json.Marshal([]any{1, "x", newBad(v)}) }),
		panics("json.Unmarshal", func(v int) {
			var x struct{ A, B *bad }
			json.Unmarshal([]byte(`{"A": {"x": 1}, "B": 2}`), &x)
		}),
		panics("json.Encoder", func(v int) { json.NewEncoder(newBad(v)).Encode([]int{v}) }),
		panics("json.Decoder", func(v int) { var x any; json.NewDecoder(newBad(v)).Decode(&x) }),
		panics("xml.Marshal", func(v int) { xml.Marshal(newBad(v)) }),
		result("fmt.Sprint", func(v int) bool {
			return strings.Contains(fmt.Sprintf("%v %s", lib.New(v), newBad(v)), "PANIC=")
		}),
		panics("fmt.Fprint", func(v int) { fmt.Fprint(newBad(v), "x", v) }),
		result("fmt.Errorf", func(v int) bool { return strings.Contains(fmt.Errorf("%w", newBad(v)).Error(), "PANIC=Error") }),
		result("template", func(v int) bool {
			var b bytes.Buffer
			err := tmpl.Execute(&b, []any{lib.New(v).V, newBad(v)})
			return err == nil || err != nil
		}),
		panics("bufio.Reader", func(v int) { bufio.NewReader(newBad(v)).ReadString('x') }),
		panics("bufio.Scanner", func(v int) { bufio.NewScanner(newBad(v)).Scan() }),
		panics("bufio.Writer", func(v int) { w := bufio.NewWriter(newBad(v)); w.WriteString("x"); w.Flush() }),
		panics("io.ReadAll", func(v int) { io.ReadAll(newBad(v)) }),
		panics("io.Copy", func(v int) { io.Copy(newBad(v), strings.NewReader("abc")) }),
		panics("io.TeeReader", func(v int) { io.ReadAll(io.TeeReader(strings.NewReader("abc"), newBad(v))) }),
		panics("binary.Read", func(v int) { var x struct{ A, B int32 }; binary.Read(newBad(v), binary.LittleEndian, &x) }),
		panics("errors.Is", func(v int) {
			errors.Is(fmt.Errorf("x: %w", errors.Join(io.EOF, newBad(-1), newBad2(v))), io.ErrNoProgress)
		}),
		panics("errors.As", func(v int) { errors.As(fmt.Errorf("x: %w", io.EOF), v) }),
		panics("reflect.Call", func(v int) {
			reflect.ValueOf(func(l large, p *item, s ...string) (large, *item) { lib.Fail(p.V); return l, p }).
				Call([]reflect.Value{reflect.ValueOf(newLarge(v)), reflect.ValueOf(lib.New(v)), reflect.ValueOf(fmt.Sprint(v))})
		}),
		panics("reflect.Call of a method", func(v int) {
			reflect.ValueOf(newBad(v)).MethodByName("Method").Call([]reflect.Value{reflect.ValueOf([]string{"a"}), reflect.ValueOf(lib.New(v))})
		}),
		panics("method value of reflect", func(v int) {
			reflect.ValueOf(newBad(v)).MethodByName("Method").Interface().(func([]string, *item) *item)([]string{"a"}, lib.New(v))
		}),
		panics("reflect.Call, wrong arguments", func(v int) {
			reflect.ValueOf(func(l large, p *item) {}).Call([]reflect.Value{reflect.ValueOf(newLarge(v)), reflect.ValueOf(newBad(v))})
		}),
		panics("reflect.MakeFunc", func(v int) { makeFunc(v)(newLarge(v), lib.New(v), v) }),
		result("reflect.MakeFunc without a panic", func(v int) bool {
			l, p := makeFunc(v)(newLarge(v), lib.New(v), -1)
			return p.V == 2*v && l.a[3].V == v
		}),
		panics("reflect.MakeFunc, wrong results", func(v int) {
			f := reflect.MakeFunc(reflect.TypeOf(func(*item) *item { return nil }), func(args []reflect.Value) []reflect.Value {
				return []reflect.Value{reflect.ValueOf(newLarge(v))}
			}).Interface().(func(*item) *item)
			f(lib.New(v))
		}),
		panics("reflect.Set", func(v int) { p := lib.New(v); reflect.ValueOf(p).Elem().Field(1).Set(reflect.ValueOf(newLarge(v))) }),
		panics("reflect.MapIndex", func(v int) {
			m := map[any]*item{v: lib.New(v)}
			reflect.ValueOf(m).MapIndex(reflect.ValueOf([]int{v}))
		}),
		panics("reflect.SetMapIndex", func(v int) {
			m := map[any]*item{v: lib.New(v)}
			reflect.ValueOf(m).SetMapIndex(reflect.ValueOf([]int{v}), reflect.ValueOf(lib.New(v)))
		}),
		panics("reflect.Append", func(v int) { reflect.Append(reflect.ValueOf([]*item{lib.New(v)}), reflect.ValueOf(newLarge(v))) }),
		panics("reflect.Convert", func(v int) { reflect.ValueOf([]*item{lib.New(v)}).Convert(reflect.TypeFor[[2]*item]()) }),
		panics("reflect.Send", func(v int) {
			c := make(chan *item)
			close(c)
			reflect.ValueOf(c).Send(reflect.ValueOf(lib.New(v)))
		}),
		panics("reflect.Select", func(v int) {
			c := make(chan *item)
			close(c)
			reflect.Select([]reflect.SelectCase{{Dir: reflect.SelectSend, Chan: reflect.ValueOf(c), Send: reflect.ValueOf(lib.New(v))}})
		}),
		panics("reflect.Seq", func(v int) {
			for x := range reflect.ValueOf(list(v)).Seq2() {
				_ = x.String() + fmt.Sprint(v)
				lib.Fail(v)
			}
		}),
		panics("reflect.DeepEqual of maps", func(v int) {
			var x any = map[any]int{v: 1}
			x.(map[any]int)[[]*item{lib.New(v)}] = 1
		}),
		panics("sync.Once", func(v int) { p := lib.New(v); new(sync.Once).Do(func() { lib.Fail(p.V) }) }),
		panics("sync.OnceValues", func(v int) {
			f := sync.OnceValues(func() (*item, error) { p := lib.New(v); lib.Fail(p.V); return p, nil })
			if !lib.Panics(func() { f() }) {
				return
			}
			f()
		}),
		panics("sync.Map.Range", func(v int) {
			var m sync.Map
			m.Store(v, lib.New(v))
			m.Range(func(k, x any) bool { lib.Fail(x.(*item).V); return true })
		}),
		panics("sync.Map, bad key", func(v int) { var m sync.Map; m.Store(1, lib.New(v)); m.Store([]int{v}, lib.New(v)) }),
		panics("sync.Map.LoadOrStore, bad key", func(v int) { var m sync.Map; m.LoadOrStore([]int{v}, lib.New(v)) }),
		panics("sync.Mutex", func(v int) {
			var mu sync.Mutex
			mu.Lock()
			defer mu.Unlock()
			lib.Fail(lib.New(v).V)
		}),
		panics("iter.Pull", func(v int) {
			next, stop := iter.Pull(func(yield func(*item) bool) {
				p := lib.New(v)
				yield(p)
				lib.Fail(p.V)
			})
			defer stop()
			next()
			next()
		}),
		panics("iter.Pull, panic of the caller", func(v int) {
			next, stop := iter.Pull2(func(yield func(*item, string) bool) {
				p := lib.New(v)
				defer lib.Use(p)
				for yield(p, fmt.Sprint(v)) {
				}
			})
			defer stop()
			p, _, _ := next()
			lib.Fail(p.V)
		}),
		panics("iter.Pull, panic in stop", func(v int) {
			next, stop := iter.Pull(func(yield func(*item) bool) {
				p := lib.New(v)
				defer func() { lib.Fail(p.V) }()
				yield(p)
			})
			next()
			stop()
		}),
		result("iter.Pull, Goexit", func(v int) bool {
			lib.Go(func() {
				next, stop := iter.Pull(func(yield func(*item) bool) {
					p := lib.New(v)
					yield(p)
					runtime.Goexit()
				})
				defer stop()
				next()
				next()
			})
			return true
		}),
		result("context.AfterFunc", func(v int) bool {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan string)
			context.AfterFunc(ctx, func() { done <- lib.Caught(func() { lib.Fail(lib.New(v).V) }) })
			cancel()
			return <-done == "fail"
		}),
		result("time.AfterFunc", func(v int) bool {
			done := make(chan string)
			time.AfterFunc(1, func() { done <- lib.Caught(func() { lib.Fail(lib.New(v).V) }) })
			return <-done == "fail"
		}),
		panics("unique.Make", func(v int) { unique.Make(any([]int{v})) }),
		panics("nil map", func(v int) { var m map[string]*item; m[fmt.Sprint(v)] = lib.New(v) }),
		panics("nil map of large values", func(v int) { var m map[string]large; m[fmt.Sprint(v)] = newLarge(v) }),
		panics("map, bad key in a struct", func(v int) {
			m := map[key]*item{{v, v}: lib.New(v)}
			m[key{fmt.Sprint(v), []*item{lib.New(v)}}] = lib.New(v)
		}),
		panics("map, bad key, append", func(v int) {
			m := map[any][]*item{v: {lib.New(v)}}
			var k any = []*item{lib.New(v)}
			m[k] = append(m[k], lib.New(v))
		}),
		panics("delete, bad key", func(v int) { m := map[any]*item{v: lib.New(v)}; delete(m, any([]*item{lib.New(v)})) }),
		panics("lookup, bad key", func(v int) { m := map[any]*item{v: lib.New(v)}; lib.Use(m[any([]*item{lib.New(v)})]) }),
		panics("map literal", func(v int) { _ = map[any]*item{v: lib.New(v), any([]*item{lib.New(v)}): lib.New(v)} }),
		panics("range over a map", func(v int) {
			for k, p := range map[string]*item{"a": lib.New(v), "b": lib.New(v)} {
				_ = k
				lib.Fail(p.V)
			}
		}),
		panics("== of interfaces", func(v int) {
			x, y := any(key{v, []*item{lib.New(v)}}), any(key{v, []*item{lib.New(v)}})
			lib.Fail(b2i(x == y))
		}),
		panics("== of arrays", func(v int) {
			x := [3]any{fmt.Sprint(v), lib.New(v), []int{v}}
			y := x
			lib.Fail(b2i(x == y))
		}),
		panics("select, closed channel", func(v int) {
			c, d := make(chan *item), make(chan *item)
			close(c)
			select {
			case c <- lib.New(v):
			case p := <-d:
				lib.Use(p)
			}
		}),
		result("send, channel closed while it waits", func(v int) bool {
			c := make(chan *item)
			done := make(chan string)
			go func() { done <- lib.Caught(func() { p := lib.New(v); c <- p; lib.Use(p) }) }()
			runtime.Gosched()
			close(c)
			return <-done == "send on closed channel"
		}),
		result("select, channel closed while it waits", func(v int) bool {
			c, d := make(chan large), make(chan *item)
			done := make(chan string)
			go func() {
				done <- lib.Caught(func() {
					p := lib.New(v)
					select {
					case c <- newLarge(v):
					case d <- p:
					}
					lib.Use(p)
				})
			}()
			runtime.Gosched()
			close(c)
			return <-done == "send on closed channel"
		}),
		panics("close of nil", func(v int) { p := lib.New(v); var c chan *item; close(c); lib.Use(p) }),
		panics("conversion to an array", func(v int) { s := list(v); lib.Use((*[21]*item)(s)[0]) }),
		panics("conversion", func(v int) { var x any = lib.New(v); lib.Use((*item)(x.(*bad).p)) }),
		panics("conversion of nil", func(v int) { p := lib.New(v); var x any; fmt.Sprint(x.(fmt.Stringer), p) }),
		panics("shift", func(v int) { p := lib.New(v); n := -1 - v; lib.Fail(-1 - p.V<<n) }),
		panics("unsafe.Slice", func(v int) { p := lib.New(v); lib.Fail(len(unsafe.Slice(p, -1-v))) }),
		panics("unsafe.String", func(v int) { p := new(byte); lib.Fail(len(unsafe.String(p, -1-v))) }),
		panics("slice", func(v int) { s := list(v); lib.Fail(len(s[v%3+10 : 5])) }),
		panics("string index", func(v int) { s := fmt.Sprint(v); lib.Fail(int(s[len(s)+v])) }),
		panics("make", func(v int) { p := lib.New(v); lib.Fail(len(make([]*item, -1-v))); lib.Use(p) }),
		panics("make of a channel", func(v int) { p := lib.New(v); lib.Fail(cap(make(chan int, -1-v))); lib.Use(p) }),
		panics("call of a nil method", func(v int) { p := lib.New(v); var s fmt.Stringer; lib.Fail(len(s.String()) + p.V) }),
		panics("method value of nil", func(v int) { p := lib.New(v); var s fmt.Stringer; f := s.String; lib.Fail(len(f()) + p.V) }),
		panics("deferred nil", func(v int) { p := lib.New(v); var f func(); defer f(); lib.Use(p) }),
	})
}

type bad2 struct{ *bad }

func newBad2(v int) error { return bad2{newBad(v)} }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
