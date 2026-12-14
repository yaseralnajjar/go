// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestOwnerMap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type K uint64
type Table map[K]*int
func cell(x int)*int{p:=new(int);*p=x;return p}
func inc(p *int){*p++}
func main(){
	const last K=^K(0)
	m:=make(Table)
	p:=cell(1)
	m[last]=p
	m[0]=cell(len(m))
	inc(m[last])
	if len(m)!=2 || *m[last]!=2 || *m[0]!=1{return}
	m[last]=cell(*m[last]+len(m))
	delete(m,0)
	delete(m,0)
	if len(m)!=1 || *m[last]!=4{return}
	m[0]=cell(7)
	clear(m)
	if len(m)!=0{return}
	m[last]=new(int)
	*m[last]=3
	b:=make(map[bool]*int)
	b[true]=new(int)
	b[false]=cell(7)
	*b[true]=*m[last]+*b[false]
	if len(b)==2 && *b[true]==10 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestOwnerMapReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"move", "p:=cell();m[0]=p;_=*p"},
		{"copy out", "m[0]=cell();p:=m[0];_=*p"},
		{"duplicate", "p:=cell();m[0]=p;m[1]=p"},
		{"missing", "_=*m[0]"},
		{"removed", "m[1]=cell();delete(m,1);_=*m[1]"},
		{"clear", "m[1]=cell();clear(m);_=*m[1]"},
		{"deferred", "m[1]=cell();defer read(m[1]);delete(m,1)"},
		{"captured", "m[1]=cell();f:=func(){read(m[1])};f()"},
		{"conditional delete", "m[0]=cell();if len(m)>0{delete(m,0)}"},
		{"dynamic lookup", "m[1]=cell();n:=1;_=*m[n]"},
		{"dynamic deleted load", "m[1]=cell();n:=1;delete(m,n);_=*m[n]"},
		{"comma ok", "m[1]=cell();_,ok:=m[1];_=ok"},
		{"transfer", "m[1]=cell();c:=make(chan *int,1);c<-m[1]"},
		{"alias", "m[1]=cell();a:=m;read(a[1])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func read(*int){}
func main(){m:=make(map[int]*int);`+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v %s", err, out)
			}
		})
	}
}
