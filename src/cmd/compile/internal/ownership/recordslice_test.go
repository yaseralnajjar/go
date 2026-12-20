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

const recordViews = `
type Pair[T any] struct {
	Data, View []T
}

//go:noinline
func Tail[T any](s []T) []T {
	if len(s) > 0 {
		return s[1:]
	}
	return s
}
`

func TestGenericRecordView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", fixedLeaf+recordViews)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"

//go:noinline
func Bump[T ~uint16](x T) T {
	var p leaf.Pair[T]
	p.Data = make([]T, 3)
	p.Data[1] = x
	p.View = leaf.Tail(p.Data)
	if len(p.View) == 0 {
		return 0
	}
	p.View[0] += 2
	y := p.View[0]
	p = leaf.Pair[T]{}
	return y
}`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"example.org/check/mid"
)
func main() { println(mid.Bump(leaf.Word(40)), mid.Bump(uint16(10))) }`)
	checkProfiles(t, dir, "42 12\n")
}

func TestRecordView(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy", "p.View = p.Data; p.View[1] += 2; return p.Data[1]"},
		{"move", "p.View = p.Data[1:]; q := p; q.View[0] += 2; return q.Data[1]"},
		{"reborrow", "s := p.Data[1:]; p.View = s; p.View[0] += 2; return p.Data[1]"},
		{"disjoint", "p.View = p.Data[1:2:2]; add(p.Data[:1:1], p.View); return p.Data[0]"},
		{"array", "a := [3]byte{1, 40, 3}; p.View = a[1:]; p.View[0] += 2; return a[1]"},
		{"growth", "p.View = p.Data[1:]; n := p.View[0]; p.Data = append(p.Data, 2); return n + p.Data[3]"},
		{"last use", "p.View = p.Data[1:]; n := p.View[0]; p = Pair[byte]{}; return n + 2"},
		{"outside owner", "q := Pair[byte]{View: p.Data[1:]}; v := q.View; q = Pair[byte]{}; return v[0] + 2"},
		{"different elements", "var q [2]Pair[byte]; q[1] = p; q[0].View = q[1].Data[1:]; q[0].View[0] += 2; return q[1].Data[1]"},
		{"named", "type B []byte; type S struct{ View B }; var s S; s.View = B(p.Data); s.View[1] += 2; return p.Data[1]"},
		{"loop", "p.View = p.Data[1:]; for range 2 { p.View[0]++ }; n := p.View[0]; p = Pair[byte]{}; return n"},
		{"first append", "p.View = append(p.View, 42); return p.View[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordViewMain+tc.body+"}")
			checkProfiles(t, dir, "42\n")
		})
	}
}

const recordViewMain = "package main\n" + recordViews + `
func add(a, b []byte) {
	if len(a) > 0 && len(b) > 0 { a[0] += b[0] }
}
func read(s []byte) { if len(s) > 0 { println(s[0]) } }
func main() { println(run()) }
func run() byte {
	var p Pair[byte]
	p.Data = make([]byte, 3)
	p.Data[0] = 2
	p.Data[1] = 40
`

func TestRejectRecordView(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"overlap", "p.View = p.Data[1:]; add(p.Data[1:], p.View); return p.View[0]", "overlapping exclusive borrows"},
		{"capacity", "p.View = p.Data[:1]; add(p.Data[1:], p.View); return p.Data[1]", "overlapping exclusive borrows"},
		{"move", "p.View = p.Data[1:]; q := p; return q.View[0] + p.View[0]", "use of moved record"},
		{"descendant", "p.View = p.Data[1:]; v := p.View[:1]; p = Pair[byte]{}; return v[0]", "expected a live owner"},
		{"literal", "p.View = p.Data; p = Pair[byte]{View: p.View}; return p.View[1]", "expected a live owner"},
		{"growth", "p.Data = append(p.Data, 1); p.View = p.Data[1:]; p.Data = append(p.Data, 2); return p.View[0]", "ownership:"},
		{"descendant growth", "p.Data = append(p.Data, 1); p.View = p.Data[1:]; v := p.View; p.Data = append(p.Data, 2); return v[0]", "ownership:"},
		{"lowered capacity", "b := []byte(\"hello\"); p.View = b[1:]; return byte(cap(p.View))", "cannot observe a capacity"},
		{"borrower growth", "p.View = p.Data[1:]; p.View = append(p.View, 2); return p.View[0]", "ownership:"},
		{"defer", "p.View = p.Data; defer read(p.View); p = Pair[byte]{}; return 0", "ownership:"},
		{"capture", "p.View = p.Data; f := func() byte { return p.View[1] }; return f()", "cannot be captured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordViewMain+tc.body+"}")
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

func TestRecordPointerBorrowRetirement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Block[T any] [2048]T
type Pair[T any] struct { Data *Block[T]; View *T }
//go:noinline
func At[T any](p *Block[T]) *T { return &p[1] }
`)
	const start = `package main
import "example.org/check/leaf"
func main() {
	var p leaf.Pair[int]
	p.Data = new(leaf.Block[int])
	p.Data[1] = 40
	p.View = leaf.At(p.Data)
	*p.View += 2
`
	write(t, dir, "main.go", start+`	n := *p.View
	p = leaf.Pair[int]{}
	println(n)
}`)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "main.go", start+`
	p.Data = new(leaf.Block[int])
	println(*p.View)
	p = leaf.Pair[int]{}
}`)
	rejectProfilesWith(t, dir, "conflicts with live borrow")
}
