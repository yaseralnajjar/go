// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const rowSearch = `package leaf
type Row struct {Name string; Number int; Old string; Active bool}
var Rows = []Row{{Name:"a",Number:2},{Name:"c",Number:7,Old:"x",Active:true},{Name:"e",Number:3}}

func Lookup(key string) *Row {
 lo:=0
 hi:=len(Rows)
 for lo<hi {
  m:=int(uint(lo+hi)>>1)
  name:=Rows[m].Name
  if key==name {return &Rows[m]}
  if key<name {hi=m} else {lo=m+1}
 }
 return nil
}
`

func TestRowLookup(t *testing.T) {
	for _, tt := range []struct{ name, code, want string }{
		{"search", `func show(s string){if r:=leaf.Lookup(s);r!=nil{println(r.Name,r.Number,r.Old,r.Active)}else{println("-")}}
func main(){show("");show("a");show("b");show("c");show("e");show("z")}`, "-\na 2  false\n-\nc 7 x true\ne 3  false\n-\n"},
		{"text", `func get(s string)string{if r:=leaf.Lookup(s);r!=nil{return r.Old};return "-"}
func main(){println(get("c"),get("d"))}`, "x -\n"},
		{"worker", `func send(c chan int){if p:=leaf.Lookup("c");p!=nil{c<-p.Number}else{c<- -1}}
func main(){c:=make(chan int);go send(c);println(<-c)}`, "7\n"},
		{"nested", `func main(){if a:=leaf.Lookup("a");a!=nil{if b:=leaf.Lookup("c");b!=nil{println(b.Number+a.Number)}}}`, "9\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", rowSearch)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
`+tt.code)
			checkProfiles(t, d, tt.want)
		})
	}
}

func TestRowLookupReject(t *testing.T) {
	const guard = `if p:=leaf.Lookup("a");p!=nil`
	for _, tt := range []struct{ name, body string }{
		{"unguarded", `p:=leaf.Lookup("c");println(p.Name)`},
		{"temporary", `println(leaf.Lookup("c").Number)`},
		{"absent", guard + `{}else{println(p.Name)}`},
		{"condition", `if p:=leaf.Lookup("z");p==nil{println(p.Name)}`},
		{"write", guard + `{p.Name="x"}`},
		{"compound", guard + `{p.Number++}`},
		{"tuple", guard + `{p.Old,p.Active="x",false}`},
		{"reference", guard + `{q:=&p.Number;*q=42}`},
		{"overwrite", guard + `{p=nil;println(p.Name)}`},
		{"alias", guard + `{q:=p;q.Name="x"}`},
		{"copy", guard + `{v:=*p;println(v.Name)}`},
		{"call", guard + `{mutate(p)}`},
		{"closure", guard + `{f:=func(){p.Active=true};f()}`},
		{"defer", guard + `{defer mutate(p)}`},
		{"worker", guard + `{go mutate(p)}`},
		{"indirect", `f:=leaf.Lookup;if p:=f("a");p!=nil{println(p.Name)}`},
		{"discard", `leaf.Lookup("a")`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", rowSearch)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func mutate(p *leaf.Row){p.Number++}
func main(){`+tt.body+`}`)
			rejectProfiles(t, d)
		})
	}
}

func TestRowLookupSourceReject(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"bounds", "return &Rows[i]"},
		{"off by one", "if i>=0&&i<=len(Rows){return &Rows[i]};return nil"},
		{"local", "r:=Row{};return &r"},
		{"hidden write", "if i>=0&&i<len(Rows){Rows[i].Active=true;return &Rows[i]};return nil"},
		{"mixed", "if i>=0&&i<len(Rows){return &Rows[i]};return new(Row)"},
		{"view", "if i>=0&&i<len(Rows){s:=Rows;return &s[i]};return nil"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", rowSearch+"func At(i int)*Row{"+tt.body+"}")
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){if p:=leaf.At(1);p!=nil{println(p.Number)}}`)
			rejectProfiles(t, d)
		})
	}
}

// The signature is unchanged. A caller that could modify the private
// record returned by the constructor cannot mutate a table entry.
func TestRowLookupArchive(t *testing.T) {
	const decl = `type Row struct{name string; value int}
func (p *Row) Advance() int {p.value++;return p.value}
`
	const private = decl + `func Find(key string)*Row{return &Row{name:key}}`
	const shared = decl + `var rows=[]Row{{name:"a"}}
func Find(key string)*Row{
 for i:=range rows{if rows[i].name==key{return &rows[i]}}
 return nil
}`
	checkStaleEffect(t, private, shared, `p:=leaf.Find("a");if p.Advance()==1`, "lookup permits only reads of a present row")
}
