// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const labeledRecord = `package main
type Item struct{Label string; Number int; Data *int; Next *Item}
func cell(n int)*int{p:=new(int);*p=n;return p}
`

func TestRecordString(t *testing.T) {
	for _, tt := range []struct{ name, body, want string }{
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
			write(t, d, "main.go", labeledRecord+"func main(){"+tt.body+"}")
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
		{"owned", `s:=snapshot();v:=Item{Label:s};println(v.Label)`},
		{"call", `v:=Item{Label:snapshot()};println(v.Label)`},
		{"parameter", `s:=snapshot();println(escape(s))`},
		{"reassign", `v:=Item{Label:"a"};if cond(){s:=snapshot();v.Label=s};println(v.Label)`},
		{"tuple", `v:=Item{};s:=snapshot();v.Label,v.Number=s,2;println(v.Label)`},
		{"loop", `v:=Item{};for range 2{s:=snapshot();v.Label=s};println(v.Label)`},
		{"view", `s:=snapshot();v:=Item{Label:s[:]};println(v.Label)`},
		{"relay", `s:=snapshot();v:=Item{Label:borrow(s)};println(v.Label)`},
		{"moved", `p:=&Item{Label:"text",Data:cell(1)};q:=p;println(q.Label,p.Label)`},
		{"captured", `p:=&Item{Label:"text"};f:=func(){println(p.Label)};q:=p;println(q.Label);f()`},
		{"field address", `p:=&Item{Label:"text"};s:=&p.Label;p=new(Item);println(*s)`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", labeledRecord+`
func cond()bool{return true}
func borrow(s string)string{return s}
func snapshot()string{b:=[]byte("text");s:=string(b);return s}
func escape(s string)string{v:=Item{Label:s};return v.Label}
func main(){`+tt.body+`}`)
			rejectProfiles(t, d)
		})
	}
}
