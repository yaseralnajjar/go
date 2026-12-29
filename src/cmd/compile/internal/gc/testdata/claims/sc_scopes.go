// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Sc_scopes has stacks that are chains of objects, each of which refers to the outer
// one, as the resolver of package go/parser has. Each variant runs in a process of its
// own, since the faults that it looks for end the process.
package main

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type object struct {
	name string
	decl any
}

type scope struct {
	outer   *scope
	objects map[string]*object
}

//go:noinline
func newScope(outer *scope) *scope { return &scope{outer, make(map[string]*object, 4)} }

type resolver struct {
	top   *scope
	label *scope
	stack [][]*object
}

func (r *resolver) openTop()  { r.top = newScope(r.top) }
func (r *resolver) closeTop() { r.top = r.top.outer }

func (r *resolver) openLabel() {
	r.label = newScope(r.label)
	r.stack = append(r.stack, nil)
}

func (r *resolver) closeLabel() {
	n := len(r.stack) - 1
	s := r.label
	for _, o := range r.stack[n] {
		o.decl = s.objects[o.name]
	}
	r.stack = r.stack[:n]
	r.label = r.label.outer
}

// both has the two chains, as in go/parser.
//
//go:noinline
func (r *resolver) both(n int) {
	if n == 0 {
		return
	}
	r.openTop()
	defer r.closeTop()
	r.body(n)
}

//go:noinline
func (r *resolver) body(n int) {
	r.openLabel()
	defer r.closeLabel()
	r.both(n - 1)
}

// one has a single chain.
//
//go:noinline
func (r *resolver) one(n int) {
	if n == 0 {
		return
	}
	r.openLabel()
	defer r.closeLabel()
	r.one(n - 1)
}

// plain has no defer statement.
//
//go:noinline
func (r *resolver) plain(n int) {
	if n == 0 {
		return
	}
	r.label = newScope(r.label)
	r.plain(n - 1)
	r.label = r.label.outer
}

func loop(n int) {
	r := new(resolver)
	for range n {
		r.label = newScope(r.label)
	}
	for r.label != nil {
		r.label = r.label.outer
	}
}

func parse(pre, left, base, right, post string, n int) {
	src := pre + strings.Repeat(left, n) + base + strings.Repeat(right, n) + post
	if _, err := parser.ParseFile(token.NewFileSet(), "", src, parser.DeclarationErrors); err != nil {
		fmt.Println("FAIL:", err)
		os.Exit(1)
	}
}

var variants = []struct {
	name string
	run  func(n int)
}{
	{"loop", loop},
	{"plain", func(n int) { new(resolver).plain(n) }},
	{"one", func(n int) { new(resolver).one(n) }},
	{"both", func(n int) { new(resolver).both(n) }},
	{"parse go", func(n int) {
		parse("package main; func main() { ", "go func() { ", "", " }()", " }", n)
	}},
	{"parse defer", func(n int) {
		parse("package main; func main() { ", "defer func() { ", "", " }()", " }", n)
	}},
	{"parse block", func(n int) {
		parse("package main; func main() { ", "{", "", "}", " }", n)
	}},
}

func main() {
	if len(os.Args) == 3 {
		v, _ := strconv.Atoi(os.Args[1])
		n, _ := strconv.Atoi(os.Args[2])
		for range 5 {
			variants[v].run(n)
		}
		return
	}
	failed := false
	for i, v := range variants {
		for _, n := range []int{2, 10, 30, 100, 300, 990} {
			out, err := exec.Command(os.Args[0], strconv.Itoa(i), strconv.Itoa(n)).CombinedOutput()
			if err == nil {
				fmt.Println("ok:", v.name, n)
				continue
			}
			failed = true
			fmt.Printf("FAIL: %s %d: %v\n", v.name, n, err)
			for _, line := range bytes.Split(out[:min(len(out), 3000)], []byte("\n")) {
				if s := string(line); strings.HasPrefix(s, "fatal") || strings.HasPrefix(s, "runtime: own") || strings.HasPrefix(s, "runtime.own") || strings.HasPrefix(s, "main.") {
					fmt.Println("\t" + s)
				}
			}
		}
	}
	if failed {
		os.Exit(1)
	}
}
