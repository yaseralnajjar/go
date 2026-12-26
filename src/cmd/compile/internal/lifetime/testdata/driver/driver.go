// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The driver calls the functions of the random program and of forms.go in
// compiled form. TestCompiled links them, and dep.go. Each line of the input names a
// function, the seed for its arguments, and the outcomes of toss after an x.
package main

import (
	"bufio"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"slices"
	"strings"
)

func main() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	for in.Scan() {
		f := strings.Fields(in.Text())
		var seed int64
		fmt.Sscan(f[1], &seed)
		tosses = f[2][1:]
		fmt.Fprintln(out, f[0], seed, run(reflect.ValueOf(functions[f[0]]), seed))
	}
}

var (
	tosses  string // the outcomes to come
	overrun bool
	spawned []func()
)

func toss() bool {
	if tosses == "" {
		overrun = true
		return false
	}
	yes := tosses[0] == '1'
	tosses = tosses[1:]
	return yes
}

// later stands for a go statement.
func later(f func()) { spawned = append(spawned, f) }

func run(fn reflect.Value, seed int64) string {
	overrun, spawned, hook = false, nil, nil
	args := arguments(rand.New(rand.NewSource(seed)), fn.Type())
	results := call(func() []reflect.Value { return fn.Call(args) })
	for len(spawned) != 0 {
		f := spawned[0]
		spawned = spawned[1:]
		if f != nil {
			call(func() []reflect.Value { f(); return nil })
		}
	}
	d := &describer{seen: make(map[*node]int)}
	if results == nil {
		d.WriteString("panic")
	}
	for _, v := range append(results, args...) {
		d.value(v)
		d.WriteByte(' ')
	}
	d.value(reflect.ValueOf(&global).Elem())
	fmt.Fprintf(d, " %q", G)
	if overrun {
		return "more conditions than expected"
	}
	return d.String()
}

func call(f func() []reflect.Value) (results []reflect.Value) {
	defer func() { recover() }()
	return f()
}

// arguments does the same as the method in interp_test.go.
func arguments(r *rand.Rand, t reflect.Type) []reflect.Value {
	nodes := []*node{new(node), new(node), new(node), nil}
	pick := func() *node { return nodes[r.Intn(len(nodes))] }
	str := func() string { return []string{"k", "xy", ""}[r.Intn(3)] }
	fun := func() func(*node) *node { return []func(*node) *node{same, publish, forget}[r.Intn(3)] }
	for _, n := range nodes[:3] {
		n.next, n.other = pick(), pick()
		n.pair[0], n.pair[1] = pick(), pick()
		n.str = str()
		n.fun = fun()
		if x := pick(); x != nil {
			n.any = x
		}
	}
	global = pick()
	hook = fun()
	G = str()

	var args []reflect.Value
	for i := range t.NumIn() {
		x := reflect.New(t.In(i)).Elem()
		switch x := x.Addr().Interface().(type) {
		case **node:
			*x = pick()
		case ***node:
			n := nodes[r.Intn(3)]
			*x = []**node{&n.next, &n.pair[0], &n.pair[1]}[r.Intn(3)]
		case *string:
			*x = str()
		case *[]byte:
			*x = []byte(str())
		case *func(*node) *node:
			*x = fun()
		case *any:
			if n := pick(); n != nil {
				*x = n
			}
		case *[]*node:
			n := 1 + r.Intn(2)
			*x = []*node{pick(), pick()}[:n]
		case *map[string]*node:
			*x = make(map[string]*node)
			if r.Intn(2) == 0 {
				(*x)["k"] = pick()
			}
		case *chan *node:
			*x = make(chan *node, 2)
			if r.Intn(2) == 0 {
				*x <- pick()
			}
		default:
			panic(fmt.Sprintf("parameter of type %T", x))
		}
		args = append(args, x)
	}
	return args
}

type describer struct {
	strings.Builder
	seen map[*node]int
}

func (d *describer) value(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		fmt.Fprintf(d, "%q", v.String())
	case reflect.Int, reflect.Int32:
		fmt.Fprint(d, v.Int())
	case reflect.Interface:
		if v.IsNil() {
			d.WriteString("nil")
			return
		}
		d.WriteString("any:")
		switch v = v.Elem(); {
		case strings.Contains(v.Type().String(), "runtime."):
			d.WriteString("error") // from a panic
		case v.Kind() == reflect.Struct:
			d.fields(v)
		default:
			d.value(v)
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			fmt.Fprintf(d, "%q", v.Bytes())
			return
		}
		d.WriteString("[")
		for i := range v.Len() {
			d.value(v.Index(i))
			d.WriteByte(' ')
		}
		d.WriteString("]")
	case reflect.Map:
		var keys []string
		for _, k := range v.MapKeys() {
			keys = append(keys, k.String())
		}
		slices.Sort(keys)
		d.WriteString("map[")
		for _, k := range keys {
			fmt.Fprintf(d, "%q:", k)
			d.value(v.MapIndex(reflect.ValueOf(k)))
			d.WriteByte(' ')
		}
		d.WriteString("]")
	case reflect.Func:
		if v.IsNil() {
			d.WriteString("nil")
		} else {
			d.WriteString("func")
		}
	case reflect.Chan:
		if v.IsNil() {
			d.WriteString("nil")
			return
		}
		d.WriteString("chan[")
		for range v.Len() {
			x, _ := v.Recv()
			d.value(x)
			d.WriteByte(' ')
		}
		d.WriteString("]")
	case reflect.Pointer:
		if v.IsNil() {
			d.WriteString("nil")
			return
		}
		if v.Type().Elem().Kind() == reflect.Pointer {
			d.WriteString("&")
			d.value(v.Elem())
			return
		}
		p := (*node)(v.UnsafePointer())
		if n, ok := d.seen[p]; ok {
			fmt.Fprintf(d, "#%d", n)
			return
		}
		n := len(d.seen)
		d.seen[p] = n
		fmt.Fprintf(d, "#%d", n)
		d.fields(v.Elem())
	default:
		panic(fmt.Sprintf("value of kind %v", v.Kind()))
	}
}

func (d *describer) fields(v reflect.Value) {
	d.WriteString("{")
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.Int:
		case reflect.Array:
			for i := range f.Len() {
				d.value(f.Index(i))
				d.WriteByte(' ')
			}
		default:
			d.value(f)
			d.WriteByte(' ')
		}
	}
	d.WriteString("}")
}
