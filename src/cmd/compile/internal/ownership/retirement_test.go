// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestDeferredRetirement(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"leaf", "p:=new(node);p.left=&node{data:cell(1)};defer show(p.left.data);defer add(p.left.data);p.left=new(node)"},
		{"ancestor", "p:=new(node);p.left=&node{data:cell(1)};defer show(p.left.data);defer add(p.left.data);p=new(node)"},
		{"stack", "p:=new(node);p.left=&node{data:new(int)};*p.left.data=1;defer show(p.left.data);defer add(p.left.data);p=new(node)"},
		{"delete", "m:=make(map[int]*int);m[1]=cell(1);defer show(m[1]);defer add(m[1]);delete(m,1)"},
		{"clear", "m:=make(map[int]*int);m[1]=cell(1);defer show(m[1]);defer add(m[1]);clear(m)"},
		{"reinsert", "m:=make(map[int]*int);m[1]=cell(1);defer show(m[1]);defer add(m[1]);delete(m,1);m[1]=cell(7);if *m[1]!=7{println(7)}"},
		{"replace before delete", "m:=make(map[int]*int);m[1]=cell(1);defer show(m[1]);defer add(m[1]);m[1]=cell(7);delete(m,1)"},
		{"repeated target", "p:=new(node);q:=&node{data:cell(1)};r:=new(node);defer show(q.data);defer add(q.data);p.left,p.left=q,r"},
		{"displaced parent", "p:=&node{left:&node{data:cell(1)}};q:=new(node);r:=new(node);defer show(p.left.data);defer add(p.left.data);p,p.left=q,r"},
		{"initializers", "p:=&node{data:cell(1)};q:=new(node);_=q.value;defer show(p.data);defer add(p.data);p,q=&node{},&node{}"},
		{"rollback", "p:=new(node);p.left=&node{data:cell(1)};defer show(p.left.data);defer add(p.left.data);defer func(){recover()}();p=&node{data:fail()}"},
		{"late failure", "p:=new(node);p.left=&node{data:cell(1)};defer show(p.left.data);defer add(p.left.data);defer func(){recover()}();p=new(node);panic(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			var helper string
			if tc.name == "rollback" {
				helper = "func fail()*int{panic(1)}\n"
			}
			write(t, dir, "main.go", tree+helper+`
func show(x *int){println(*x)}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, "2\n")
		})
	}
}

func TestDeferredRetirementReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"detached", "p:=new(node);p.left=&node{data:cell(1)};defer add(p.left.data);p=new(node);add(p.left.data)"},
		{"moved", "p:=new(node);p.left=&node{data:cell(1)};defer add(p.left.data);c:=make(chan *int,1);c<-p.left.data;p=new(node)"},
		{"late alias", "p:=new(node);p.left=&node{data:cell(1)};q:=p.left.data;defer add(p.left.data);p=new(node);add(q)"},
		{"removed entry", "m:=make(map[int]*int);m[1]=cell(1);defer add(m[1]);delete(m,1);add(m[1])"},
		{"late entry alias", "m:=make(map[int]*int);m[1]=cell(1);q:=m[1];defer add(m[1]);delete(m,1);add(q)"},
		{"loop", "p:=new(node);p.left=&node{data:cell(1)};for range 2{defer add(p.left.data)};p=new(node)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
