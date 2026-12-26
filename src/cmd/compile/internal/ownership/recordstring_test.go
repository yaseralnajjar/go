// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const labeledRecord = `package main
type Item struct{Label string; Number int; Data *int; Next *Item}
func cell(n int)*int{p:=new(int);*p=n;return p}
`

const snapshotRecord = labeledRecord + `
func cond()bool{return true}
func borrow(s string)string{return s}
func snapshot()string{b:=[]byte("text");s:=string(b);return s}
func escape(s string)string{v:=Item{Label:s};return v.Label}
`

func TestRecordString(t *testing.T) {
	for _, tt := range []struct{ name, body, want string }{
		{"reassign", `v:=Item{Label:"a"};if cond(){s:=snapshot();v.Label=s};println(v.Label)`, "text\n"},
		{"replace snapshot", `v:=Item{Label:snapshot()};v.Label="a";println(v.Label)`, "a\n"},
		{"owned", `s:=snapshot();v:=Item{Label:s};println(v.Label)`, "text\n"},
		{"call", `v:=Item{Label:snapshot()};println(v.Label)`, "text\n"},
		{"parameter", `s:=snapshot();println(escape(s))`, "text\n"},
		{"view", `s:=snapshot();v:=Item{Label:s[:]};println(v.Label)`, "text\n"},
		{"relay", `s:=snapshot();v:=Item{Label:borrow(s)};println(v.Label)`, "text\n"},
		{"borrow before rotation", `a:=snapshot();b:=snapshot();v:=a[:];println(v);a,b=b,a;println(b)`, "text\ntext\n"},
		{"range exit", `a:=snapshot();for _,v:=range a{b:=snapshot();a,b=b,a;println(v);break};println(a)`, "116\ntext\n"},
		{"shortened", `s:=snapshot();if len(s)>0{v:=Item{Label:s[1:]};println(v.Label)}`, "ext\n"},
		{"replace with alias", `v:=Item{Label:snapshot()};prev:=v.Label;v=Item{Label:snapshot()};println(prev,v.Label)`, "text text\n"},
		{"direct copy", `b:=[]byte("go");v:=Item{Label:string(b)};b[0]='n';println(v.Label)`, "go\n"},
		{"child move", `s:=snapshot();p:=&Item{Label:s,Next:&Item{Label:snapshot(),Data:cell(2)}};q:=p.Next;println(p.Label,q.Label,*q.Data)`, "text text 2\n"},
		{"concatenation", `s:=snapshot();p:=Item{Label:s+s};println(p.Label)`, "texttext\n"},
		{"omitted", `var p Item;println(len(p.Label));p.Label="text";println(p.Label)`, "0\ntext\n"},
		{"move", `p:=&Item{Label:"first",Data:cell(41)};q:=p;*q.Data++;println(q.Label,*q.Data)`, "first 42\n"},
		{"child", `p:=&Item{Label:"head",Next:&Item{Label:"tail",Data:cell(9)}};q:=p.Next;println(p.Label,q.Label,*q.Data)`, "head tail 9\n"},
		{"replace", `p:=&Item{Label:"old",Data:cell(1)};name:=p.Label;p=&Item{Label:"new",Data:cell(2)};println(name,p.Label,*p.Data)`, "old new 2\n"},
		{"swap", `a:=Item{Label:"left"};b:=Item{Label:"right"};a.Label,b.Label=b.Label,a.Label;println(a.Label,b.Label)`, "right left\n"},
		{"conditional", `p:=Item{Label:"start",Number:3};if p.Number>1{p.Label="end"};println(p.Label)`, "end\n"},
		{"array", `v:=[2]Item{{Label:"zero"}};v[1].Label="one";println(v[0].Label,v[1].Label)`, "zero one\n"},
		{"named", `type text string;type pair struct{A,B text};p:=pair{A:"a"};p.B="b";println(p.A,p.B)`, "a b\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", snapshotRecord+"func main(){"+tt.body+"}")
			checkProfiles(t, d, tt.want)
		})
	}
}

func TestRecordStringConstructor(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
type Row struct{Name string;Value int}
func New(key string)*Row{return &Row{Name:key}}`)
	write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){p:=leaf.New("row");p.Value=42;println(p.Name,p.Value)}`)
	checkProfiles(t, d, "row 42\n")
}

func TestRecordStringReject(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"tuple", `v:=Item{};s:=snapshot();v.Label,v.Number=s,2;println(v.Label)`},
		{"loop", `v:=Item{};for range 2{s:=snapshot();v.Label=s};println(v.Label)`},
		{"escape owner", `var out string;for range 2{s:=snapshot();out=escape(s)};println(out)`},
		{"repeated snapshot", `v:=Item{};for range 3{v=Item{Label:snapshot()}};println(v.Label)`},
		{"alias crossing rotation", `a:=snapshot();b:=snapshot();v:=a;a,b=b,a;println(v)`},
		{"backedge loan", `a:=snapshot();b:=snapshot();v:=a;for range 3{println(v);a,b=b,a}`},
		{"range", `a:=snapshot();for _,v:=range a{b:=snapshot();a,b=b,a;println(v)}`},
		{"exchange with static", `a:=snapshot();b:="static";a,b=b,a;println(a,b)`},
		{"exchange with borrow", `a:=snapshot();b:=snapshot();s:=b[:];a,s=s,a;println(a,s)`},
		{"continue", `a:=snapshot();b:=snapshot();for range a{a,b=b,a;continue}`},
		{"list iterator", `a:=snapshot();b:=snapshot();s:=[]string{a};for _,v:=range s{println(v);a,b=b,a}`},
		{"duplicate owner", `a:=snapshot();b:=snapshot();a,b=a,a;println(a,b)`},
		{"stale length", `p:=[]byte("elephant");q:=[]byte("x");a:=string(p);b:=string(q);a,b=b,a;println(a[4])`},
		{"moved", `p:=&Item{Label:"text",Data:cell(1)};q:=p;println(q.Label,p.Label)`},
		{"captured", `p:=&Item{Label:"text"};f:=func(){println(p.Label)};q:=p;println(q.Label);f()`},
		{"field address", `p:=&Item{Label:"text"};s:=&p.Label;p=new(Item);println(*s)`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", snapshotRecord+`func main(){`+tt.body+`}`)
			rejectProfiles(t, d)
		})
	}
}

func TestRecordLeafRotations(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Copy(b []byte)string{s:=string(b);return s}
type Field struct{Value string}
func Borrow(s string)string{r:=Field{s};return r.Value}
`)
	write(t, dir, "main.go", `package main
import("errors";"example.org/check/leaf")
type Row struct{Name, Label string;Err error;N int;P *int}
func cell(n int)*int{p:=new(int);*p=n;return p}
func main(){
 x:=[]byte("first")
 y:=[]byte("b")
 a:=Row{"entry",leaf.Copy(x),errors.ErrUnsupported,7,cell(1)}
 b:=Row{Label:leaf.Copy(y),P:cell(2)}
 for range 3{a,b=b,a}
 z:=leaf.Borrow(b.Label)
 println(b.Name,len(a.Name),a.Label,z,a.Err==nil,errors.Is(b.Err,errors.ErrUnsupported),b.N,*a.P)
}`)
	checkProfiles(t, dir, "entry 0 b first true true 7 2\n")
}
