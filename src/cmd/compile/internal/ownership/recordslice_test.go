// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const sliceRecordDecl = `package main
type Item struct{
	Seq int
	Data []byte
	Next *Item
}
func head(b []byte)byte{if len(b)>0{return b[0]};return 0}
`

func TestRecordSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceRecordDecl+`
func main(){
	x:=&Item{Seq:1,Data:[]byte{4,5}}
	x.Next=&Item{Seq:2,Data:make([]byte,1)}
	x.Next.Data[0]=9
	for i:=range 513{x.Data=append(x.Data,byte(i))}
	y:=x.Next
	y.Data=append(y.Data,x.Data...)
	z:=x
	if len(z.Data)==515 && head(z.Data)==4 && len(y.Data)==516 && head(y.Data)==9 && y.Seq==2{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
func TestRecordSliceZero(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceRecordDecl+`
func main(){
	var a Item
	if a.Data!=nil{return}
	for i:=range 256{a.Data=append(a.Data,byte(i+1))}
	p:=new(Item)
	p.Data=make([]byte,2)
	p.Data[0]=7
	if len(a.Data)==256 && head(a.Data)==1 && head(p.Data)==7{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectRecordSlice(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"moved", "q:=p;_=head(q.Data);_=p.Data[0]"},
		{"captured", "f:=func()int{return len(p.Data)};_=f()"},
		{"replace live view", "p.Data=append(p.Data,2);v:=p.Data;p=new(Item);_=head(v)"},
		{"replace child view", "p.Next=new(Item);p.Next.Data=append(p.Next.Data,2);v:=p.Next.Data;p=new(Item);_=head(v)"},
		{"replace deferred", "p.Data=append(p.Data,2);v:=p.Data;defer head(p.Data);p=new(Item);_=head(v)"},
		{"replace borrowed", "p.Data=append(p.Data,2);p=&Item{Data:p.Data};_=head(p.Data)"},
		{"double grow", "p.Data=append(p.Data,3);v:=p.Data;p.Data=append(p.Data,7);_=head(v)"},
		{"deferred", "defer head(p.Data);for range p.Data{p.Data=append(p.Data,7)}"},
		{"traversal", "for range p.Data{p.Data=append(p.Data,7)}"},
		{"return borrow", "q:=func()[]byte{return p.Data};_=q()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceRecordDecl+"func main(){p:=&Item{Data:[]byte{1}};"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestRecordSliceStackView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceRecordDecl+`
func main(){
	p:=&Item{Data:[]byte{9}}
	old:=p.Data
	p.Data=append(p.Data,1)
	p.Data[0]=4
	if head(old)==9 && head(p.Data)==4{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestReplaceRecordSlice(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"literal", `p=&Item{Seq:int(head(p.Data)),Data:[]byte{3}};if p.Seq==1&&head(p.Data)==3{println("ok")}`},
		{"grown", `p.Data=append(p.Data,2,3);p=&Item{Seq:len(p.Data)};if p.Seq==3&&len(p.Data)==0{println("ok")}`},
		{"truncated", `p.Data=append(p.Data,2,3);p.Data=p.Data[:0];p=new(Item);if p.Data==nil{println("ok")}`},
		{"promote", `p.Data=append(p.Data,2,3);p.Next=new(Item);p.Next.Data=append(p.Next.Data,p.Data...);p=p.Next;if head(p.Data)==1&&len(p.Data)==3{println("ok")}`},
		{"empty", `p.Next=new(Item);if p.Next.Data!=nil{return};p.Next=new(Item);if p.Next.Data==nil{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceRecordDecl+"func main(){p:=&Item{Data:[]byte{1}};"+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}
