// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A registered argument retains the displaced allocation through the
// write. With no registration the same retirement must release it first.
func TestDeferredRetirementTrace(t *testing.T) {
	for _, tc := range []struct{ name, prepare, save, retire string }{
		{"leaf", "p:=new(node);p.child=&node{data:leaf.New(1)}", "p.child.data", "p.child=new(node)"},
		{"ancestor", "p:=new(node);p.child=&node{data:leaf.New(1)}", "p.child.data", "p=new(node)"},
		{"repeated target", "p:=new(node);q:=&node{data:leaf.New(1)};r:=new(node)", "q.data", "p.child,p.child=q,r"},
		{"displaced parent", "p:=&node{child:&node{data:leaf.New(1)}};q:=new(node);r:=new(node)", "p.child.data", "p,p.child=q,r"},
		{"short declaration", "p:=&node{data:leaf.New(1)}", "p.data", "p,old:=new(node),node{};old.child=new(node)"},
		{"initializers", "p:=&node{data:leaf.New(1)};q:=new(node);q.child=new(node)", "p.data", "p,q=&node{},&node{}"},
		{"element", "var p [2]node;p[0].data=leaf.New(1)", "p[0].data", "p[0]=node{}"},
		{"delete", "m:=make(map[int]*leaf.Page);m[1]=leaf.New(1)", "m[1]", "delete(m,1)"},
		{"clear", "m:=make(map[int]*leaf.Page);m[1]=leaf.New(1)", "m[1]", "clear(m)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{ child *node; data *leaf.Page }
func show(p *leaf.Page){if p[0]==2{println("pass")}}
func inc(p *leaf.Page){p[0]++}
func run(save bool){
	`+tc.prepare+`
	if save{defer show(`+tc.save+`);defer inc(`+tc.save+`)}
	`+tc.retire+`
	if !save{println("pass")}
}
func main(){run(true);run(false)}`)
			compareOutputs(t, dir, "pass\npass\n")
			checkUnwindTrace(t, dir, "1 write -1 2 -2 write")
		})
	}
}

// Replacing a leaf and then its ancestor retires two different
// generations. Each registration is independent. The guard for the
// second generation must not disturb an earlier saved pointer.
func TestDeferredRetirementGenerations(t *testing.T) {
	for _, tc := range []struct{ name, args, events string }{
		{"neither", "false,false,false", "1 2 -1 -2 write"},
		{"first", "true,false,false", "1 2 -2 write write -1"},
		{"second", "false,true,false", "1 2 -1 write write -2"},
		{"both", "true,true,false", "1 2 write write write -2 -1"},
		{"unwind", "true,true,true", "1 2 write write write -2 -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{child *node;data *leaf.Page}
func show(p *leaf.Page,want int){if p[0]==want{println("pass")}}
func run(first,second,fail bool){
	defer func(){if recover()!=nil{println("pass")}}()
	p:=&node{child:&node{data:leaf.New(1)}}
	if first{defer show(p.child.data,1)}
	p.child.data=leaf.New(2)
	if second{defer show(p.child.data,2)}
	p=new(node)
	if fail{panic(1)}
	println("pass")
}
func main(){run(`+tc.args+`)}`)
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}
