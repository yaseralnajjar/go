// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
)

// Compare every code point with ordinary Go. Encode the expected bit
// masks as runs to keep the generated fixture small. Several functions
// share one lookup routine but use different lengths and offsets.
func TestUnicodeClasses(t *testing.T) {
	dir := setup(t)
	classes := []struct {
		name string
		has  func(rune) bool
	}{
		{"IsDigit", unicode.IsDigit}, {"IsLetter", unicode.IsLetter},
		{"IsMark", unicode.IsMark}, {"IsNumber", unicode.IsNumber},
		{"IsUpper", unicode.IsUpper}, {"IsLower", unicode.IsLower},
		{"IsTitle", unicode.IsTitle}, {"IsSymbol", unicode.IsSymbol},
		{"IsSpace", unicode.IsSpace}, {"IsControl", unicode.IsControl},
		{"IsPunct", unicode.IsPunct}, {"IsPrint", unicode.IsPrint},
		{"IsGraphic", unicode.IsGraphic},
	}
	var src strings.Builder
	src.WriteString(`package main
import "unicode"
func mask(r rune) int{
	bits:=0
`)
	for i, c := range classes {
		fmt.Fprintf(&src, "if unicode.%s(r){bits|=%d}\n", c.name, 1<<i)
	}
	src.WriteString(`return bits
}
type run struct {start, mask int}
var expected=[8192]run{
`)
	prev, runs := -1, 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		m := 0
		for i, c := range classes {
			if c.has(r) {
				m |= 1 << i
			}
		}
		if m != prev {
			fmt.Fprintf(&src, "{%d,%d},\n", r, m)
			prev = m
			runs++
		}
	}
	if runs >= 8192 {
		t.Fatal("increase run table size")
	}
	src.WriteString(`{0x110000,0},
}
func main(){
	if mask(-1)!=0||mask(0x110000)!=0||mask(-1<<31)!=0||mask(1<<31-1)!=0{return}
	k:=0
	for i:=range 0x110000{
		if i==expected[(k+1)&8191].start{k++}
		if mask(rune(i))!=expected[k&8191].mask{return}
	}
	println("ok")
}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

const tableSource = `package leaf
type row struct { value,step int }
type table struct { rows []row; skip int }
var data=&table{[]row{{0,1},{9,3},{16,4}},1}
var alias=data
func visit(s []row) int{
	total:=0
	for i:= range s{
		p:=&s[i]
		total+=p.value/p.step
	}
	return total
}
func lookup(t *table) int{
	s:=t.rows
	off:=t.skip
	return visit(s[off:])
}
func Read()int{return lookup(alias)}
`

func TestFrozenTable(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", tableSource)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func work(c chan int){c<-leaf.Read()}
func main(){
	c:=make(chan int)
	go work(c)
	go work(c)
	a:= <-c
	b:= <-c
	if a==7&&a==b&&leaf.Read()==7{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFrozenTableReject(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"rebind global", "return lookup", "alias=nil;return lookup"},
		{"write field", "s:=t.rows", "t.skip=0;s:=t.rows"},
		{"write alias", "off:=t.skip", "s[1].step=0;off:=t.skip"},
		{"clear", "off:=t.skip", "clear(s);off:=t.skip"},
		{"copy", "off:=t.skip", "copy(s,s[1:]);off:=t.skip"},
		{"via view", "off:=t.skip", "v:=s[:];clear(v);off:=t.skip"},
		{"via pointer", "total+=", "p.step=0;total+="},
		{"via call", "func visit", "func erase(p *row){p.step=0};func visit"},
		{"via helper", "func visit", "func reset(s []row){clear(s)};func visit"},
		{"reassigned slice", "total:=0", "s=make([]row,1);total:=0"},
		{"other argument", "return lookup", "if visit(make([]row,2))>1{return 0};return lookup"},
		{"nil table", "return lookup", "if lookup(nil)>0{return 0};return lookup"},
		{"zero divisor", "{9,3}", "{9,0}"},
		{"missing field", "{9,3}", "{value:9}"},
		{"sparse", "{9,3}", "3:{9,3}"},
		{"out of bounds", "}},1}", "}},4}"},
		{"changed low", "return visit", "off=-1;return visit"},
		{"negative offset", "}},1}", "}},-1}"},
		{"exported helper", "lookup", "Lookup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := strings.ReplaceAll(tableSource, tc.from, tc.to)
			if tc.name == "via call" {
				source = strings.Replace(source, "total+=", "erase(p);total+=", 1)
			}
			if tc.name == "via helper" {
				source = strings.Replace(source, "total:=0", "reset(s);total:=0", 1)
			}
			if source == tableSource {
				t.Fatal("unchanged source")
			}
			write(t, dir, "leaf/leaf.go", source)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Read()==7{println("ok")}}`)
			rejectTable(t, dir)
		})
	}
}

func TestFrozenAlternatives(t *testing.T) {
	for _, tc := range []struct {
		name, lit string
		valid     bool
	}{
		{"empty", "{}", true},
		{"different offset", "{[]row{{0,1},{2,1},{4,1},{1,1}},4}", true},
		{"missing rows", "{skip:1}", false},
		{"offset beyond end", "{[]row{{1,1}},2}", false},
		{"negative offset", "{[]row{{1,1}},-1}", false},
		{"zero divisor", "{[]row{{1,0}},0}", false},
		{"implicit zero", "{[]row{{value:5}},0}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", tableSource+"var other=&table"+tc.lit+"\nfunc Second()int{return lookup(other)}")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Read()==7&&leaf.Second()==0{println("ok")}}`)
			if tc.valid {
				checkProfiles(t, dir, "ok\n")
				return
			}
			rejectTable(t, dir)
		})
	}
}

func rejectTable(t *testing.T, dir string) {
	t.Helper()
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected rejection: %v %s", err, out)
	}
}

// A constant-valued column can replace a field read only when the
// value is shared across every row and every caller. A copied row may
// change locally without changing its source.
func TestFrozenColumn(t *testing.T) {
	const code = `package leaf
type row struct{ step int }
type table struct{ rows []row }
var a=&table{[]row{{3},{3}}}
var b=&table{[]row{{4},{4}}}
func count(s []row) int {
	n:=0
	for i:=range s {
		r:=s[i]
		if r.step==3 {n+=12/r.step}
		if r.step==4 {n+=12/r.step}
		q:=s[i]
		q.step=5
		if q.step!=5{return 0}
	}
	return n
}
func read(p *table)int{s:=p.rows;return count(s)}
func First()int{return read(a)}
func Second()int{return read(b)}
`
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", code)
	for _, test := range []string{"leaf.First()==8", "leaf.Second()==6", "leaf.First()==8&&leaf.Second()==6"} {
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if `+test+`{println("ok")}}`)
		checkProfiles(t, dir, "ok\n")
	}
}

// Operand ordering saves the field used by the remainder before
// checking it. Both the generated slot and a user copy must retain
// the nonzero fact, even when the column has no single constant value.
func TestFrozenColumnSnapshot(t *testing.T) {
	const body = `p:=s[i]
		step:=p.step
		if p.step==1 || p.value%p.step==0 {total+=p.value/step}`
	source := strings.Replace(tableSource, "p:=&s[i]\n\t\ttotal+=p.value/p.step", body, 1)
	if source == tableSource {
		t.Fatal("missing row lookup")
	}
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Read())}`)
	write(t, dir, "leaf/leaf.go", source)
	checkProfiles(t, dir, "7\n")

	for _, tc := range []struct{ name, from, to string }{
		{"zero column", "{9,3}", "{9,0}"},
		{"changed row", "step:=", "p.step=0;step:="},
		{"changed copy", "step:=p.step", "step:=p.step;step=0"},
		{"addressed copy", "step:=p.step", "step:=p.step;q:=&step;*q=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "leaf/leaf.go", strings.Replace(source, tc.from, tc.to, 1))
			rejectTable(t, dir)
		})
	}
}

func TestUnusedContainers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Value()==3{println("ok")}}`)
	const prefix = `package leaf
func note()int{println("live");return 3}
var x=note()
func Value()int{return x}
`
	write(t, dir, "leaf/leaf.go", prefix+`
var row=[]int{x,1,2}
var second=row
var table=map[string][]int{"a":row,"b":second,"c":{},"d":{},"e":{},"f":{},"g":{},"h":{},"i":{},"j":{}}
`)
	checkProfiles(t, dir, "live\nok\n")
	for _, decl := range []string{
		"var a=[]int{note()}",
		"var a=map[string]int{\"k\":note()}",
		"var a=map[int]int{note():7}",
		"var a=map[any]int{[]int{3}:7}",
		"var a=[]int{1};var b=[]int{a[x]}",
		"var a=[]int{x};func init(){clear(a)}",
	} {
		write(t, dir, "leaf/leaf.go", prefix+decl)
		rejectTable(t, dir)
	}
}

// A loop over a known empty column cannot evaluate the division.
// Access outside the loop still requires an independent range proof.
func TestEmptyFrozenColumn(t *testing.T) {
	src := strings.Replace(tableSource, "[]row{{0,1},{9,3},{16,4}},1", "", 1)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Read()==0{println("ok")}}`)
	write(t, dir, "leaf/leaf.go", src)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "leaf/leaf.go", strings.Replace(src, "for i:= range s{", "for i:= range 1{", 1))
	rejectTable(t, dir)
}

func TestPrivateFrozenTable(t *testing.T) {
	src := strings.Replace(tableSource, "package leaf", "package main", 1)
	dir := setup(t)
	write(t, dir, "main.go", src+`
var codes=[]int{1,2,3}
var backup=codes
func score(s []int)int {
	x:=0
	for i:=range s{x+=s[i]}
	return x
}
func worker(c chan int){c<-Read()+score(backup)}
func main(){
	c:=make(chan int)
	go worker(c)
	go worker(c)
	x:= <-c
	y:= <-c
	if x==13 && y==13 && codes[1]==2 && score(codes)==6 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPrivateFrozenTableReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"offset", "", "for i:=range data{println(other[i+1])}"},
		{"shorter", "var short=[]int{1,2}", "for i:=range data{println(short[i])}"},
		{"sparse source", "var long=[]int{5:1}", "for i:=range long{println(data[i])}"},
		{"reassigned key", "", "for i:=range data{i++;println(other[i])}"},
		{"mutate during range", "", "for i:=range data{other[i]=0}"},
		{"export", "var Public=data", "_=Public[0]"},
		{"dynamic", "func makeTable()[]int{return []int{1,2}};var x=makeTable()", "_=x[0]"},
		{"replace", "", "other=[]int{0}"},
		{"clear", "", "clear(other)"},
		{"indexed", "", "other[0]++"},
		{"address", "", "p:=&other[1];*p=9"},
		{"view", "", "v:=other[:];v[1]=1"},
		{"copy", "", "copy(other,data)"},
		{"append", "", "other=append(other,3)"},
		{"handle", "func edit(a []int){a[0]=3}", "edit(other)"},
		{"pointer", "func edit(x *int){*x=0}", "edit(&other[0])"},
		{"init", "func init(){data[1]=8}", "_=other[1]"},
		{"worker", "func edit(c chan int){c<-data[1];other[0]=0}", "c:=make(chan int);go edit(c);<-c"},
		{"return", "func share()[]int{return data}", "v:=share();v[0]=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nvar data=[]int{4,5,6}\nvar other=data\n"+tc.decl+"\nfunc main(){"+tc.body+"}\n")
			rejectTable(t, dir)
		})
	}
}

func TestPrivateFrozenLibrary(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", tableSource)
	if out, err := build(t, dir, "-ownership", "./leaf"); err != nil {
		t.Fatalf("building private table: %v %s", err, out)
	}
	for _, decl := range []string{
		"var Exposed=alias",
		"func Change(){alias.rows[0].step=0}",
		"func Other() int{return lookup(nil)}",
		"func init(){alias=data}",
	} {
		write(t, dir, "leaf/leaf.go", tableSource+"\n"+decl)
		if out, err := build(t, dir, "./leaf"); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership", "./leaf"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("accepted %q: %v %s", decl, err, out)
		}
	}
}

func TestFrozenRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type row struct{a,b int}
var rows=[]row{{1,2},{3,4}}
var alias=rows
var other=[]int{0,1,3}
func work(c chan int){
	x:=0
	for i,r:=range alias{
		r.a++
		x+=r.a*rows[i].b+other[i+1]
	}
	for _,v:=range other{x+=v}
	c<-x
}
func main(){
	c:=make(chan int)
	go work(c)
	go work(c)
	x:=<-c
	y:=<-c
	if x==28 && y==28 && rows[0].a==1 && alias[1].a==3 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFrozenInitializerOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Run())}`)
	const source = `package leaf
var codes=[]byte{1:11,4:32}
func initial()int {println(31);return int(codes[4])}
var value=initial()
func Run()int{return int(codes[1])+value}`
	write(t, dir, "leaf/leaf.go", source)
	checkProfiles(t, dir, "31\n43\n")
	for _, body := range []string{"codes[1]=9", "v:=codes;v[1]=9", "p:=&codes[1];*p=9", "codes=nil"} {
		write(t, dir, "leaf/leaf.go", strings.Replace(source, "println(31)", body, 1))
		rejectProfiles(t, dir)
	}
}
