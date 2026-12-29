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
		{"early return", `func show(k string) {
 p:=leaf.Lookup(k)
 if nil==p {println("-");return}
 println(p.Name,p.Number)
}
func main(){show("z");show("c")}`, "-\nc 7\n"},
		{"arguments", `func show(a,b bool){println(a,b)}
func check(k string) {
 p:=leaf.Lookup(k)
 show(p!=nil&&p.Active,p==nil||!p.Active)
 println(!(nil==p||!p.Active))
}
func main(){check("c");check("a");check("-")}`, "true false\ntrue\nfalse true\nfalse\nfalse true\nfalse\n"},
		{"short circuit", `func active(k string)bool{p:=leaf.Lookup(k);return p!=nil && p.Active}
func main(){println(active("c"),active("a"),active("-"))}`, "true false false\n"},
		{"negated", `func show(k string){if p:=leaf.Lookup(k);!(nil==p||!p.Active){println(p.Name)}}
func main(){show("c");show("a");show("z")}`, "c\n"},
		{"match", `func main(){println(leaf.Lookup("a")!=nil,nil==leaf.Lookup("b"),leaf.Lookup("z")!=nil)}`, "true true false\n"},
		{"join", `func show(k string, test bool){
 p:=leaf.Lookup(k)
 if test {if p==nil{return}} else if !(p!=nil){return}
 println(p.Name)
}
func main(){show("c",true);show("z",true);show("a",false);show("z",false)}`, "c\na\n"},
		{"iteration", `func main(){for i:=range 4{k:="z";if i&1==0{k="c"};p:=leaf.Lookup(k);if p==nil{continue};println(p.Number)}}`, "7\n7\n"},
		{"both", `func show(x,y string) {
 a:=leaf.Lookup(x)
 b:=leaf.Lookup(y)
 if a!=nil&&b!=nil&&b.Active{println(a.Name,b.Name)}
}
func main(){show("a","c");show("","c");show("c","");show("a","a")}`, "a c\n"},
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

func TestRowLookupNil(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"unguarded", `p:=leaf.Lookup("c");println(p.Name)`},
		{"sibling", `p:=leaf.Lookup("z");println(p!=nil&&p.Active,p.Name)`},
		{"other operand", `p:=leaf.Lookup("z");println(p!=nil,p.Active)`},
		{"nested argument", `p:=leaf.Lookup("z");println(!(nil!=p||p.Active))`},
		{"mixed argument", `p:=leaf.Lookup("z");q:=leaf.Lookup("a");println((q!=nil||p!=nil)&&p.Active)`},
		{"wrong edge", `p:=leaf.Lookup("z");if p!=nil{return};println(p.Name)`},
		{"same target", `p:=leaf.Lookup("z");if p!=nil{};println(p.Name)`},
		{"different results", `p:=leaf.Lookup("z");if leaf.Lookup("a")!=nil{println(p.Name)}`},
		{"shadow", `p:=leaf.Lookup("z");if p:=leaf.Lookup("a");p==nil{return};println(p.Name)`},
		{"or", `p:=leaf.Lookup("z");if p!=nil||p.Active{println("bad")}`},
		{"and", `p:=leaf.Lookup("z");if p==nil&&p.Active{println("bad")}`},
		{"before", `p:=leaf.Lookup("z");if p.Active&&p!=nil{println("bad")}`},
		{"partial", `p:=leaf.Lookup("z");q:=leaf.Lookup("c");if q!=nil||p!=nil{println(p.Name)}`},
		{"backedge", `for i:=range 3{p:=leaf.Lookup("z");if i==0&&p==nil{continue};println(p.Name)}`},
		{"fallthrough", `p:=leaf.Lookup("z");switch{case p==nil:fallthrough;default:println(p.Name)}`},
		{"else", `p:=leaf.Lookup("z");if p!=nil{}else{println(p.Name)}`},
		{"nested", `p:=leaf.Lookup("z");if !(p!=nil&&p.Active){println(p.Name)}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", rowSearch)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tt.body+`}`)
			rejectProfilesWith(t, d, "lookup may return nil")
		})
	}
}

func TestRowLookupReject(t *testing.T) {
	const guard = `if p:=leaf.Lookup("a");p!=nil`
	for _, tt := range []struct{ name, body string }{
		{"changed", `p:=leaf.Lookup("a");if p==nil{return};p=leaf.Lookup("z");println(p.Name)`},
		{"pointer alias", `p:=leaf.Lookup("a");q:=&p;if p!=nil{*q=nil;println(p.Name)}`},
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
		{"indirect", `f:=leaf.Lookup;fp:=&f;if p:=(*fp)("a");p!=nil{println(p.Name)}`},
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

// A known slice length is local to the defining package. A fixed
// array carries its length in its type, even in an importing package.
func TestRowLookupStaticBounds(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
type Row struct{Name string; Active bool}
var Rules=[]Row{0:{"a",true},3:{"d",true}}
var Fixed=[...]Row{{Name:"x"},{Name:"y"}}
var Labels=[]string{2:"ok"}
func First()*Row{return &Rules[0]}
func Last()*Row{return &Rules[3]}
func Other()*Row{return &Fixed[1]}
func Label()string{return Labels[2]}`)
	write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){
 a:=leaf.First()
 b:=leaf.Last()
 c:=leaf.Other()
 if a!=nil&&b!=nil&&c!=nil{println(a.Name,b.Name,c.Name,leaf.Label())}
}`)
	checkProfiles(t, d, "a d y ok\n")
}

// A dynamic initializer may observe earlier immutable headers. It
// cannot invalidate the proof of their length.
func TestRowLookupInitializationOrder(t *testing.T) {
	d := setup(t)
	write(t, d, "main.go", `package main
type Row struct{Name string}
var rows=[]Row{{"x"}}
func mark()int{println(1);return 1}
var total=mark()
func get(i int)*Row{return &rows[0]}
func main(){p:=get(total);if p!=nil{println(p.Name)}}`)
	checkProfiles(t, d, "1\nx\n")
}

func TestRowLookupStaticBoundsReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, expr string }{
		{"at end", `var rows=[]Row{{"x"}}`, `&rows[1]`},
		{"nil", `var rows []Row`, `&rows[0]`},
		{"empty", `var rows=[]Row{}`, `&rows[0]`},
		{"sparse", `var rows=[]Row{3:{"x"}}`, `&rows[4]`},
		{"variable", `var rows=[]Row{{"x"}}`, `&rows[i]`},
		{"negative", `var rows=[]Row{{"x"}}`, `&rows[-i]`},
		{"array", `var rows=[1]Row{{"x"}}`, `&rows[i]`},
		{"other header", `var rows=[]Row{{"x"}};var other=[]Row{{"x"},{"y"}}`, `&rows[len(other)-1]`},
		{"earlier initializer", `func mark()int{println(1);return 1};var total=mark();var rows=[]Row{{"x"}}`, `&rows[0]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
type Row struct{Name string}
`+tc.decl+`
func get(i int)*Row{return `+tc.expr+`}
func main(){p:=get(1);if p!=nil{println(p.Name)}}`)
			rejectProfilesWith(t, d, "record table requires a proven index")
		})
	}
}

func TestRowLookupArrayAddress(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"field", `p:=&rows[0].Name;*p="y"`},
		{"element", `p:=&rows[0];p.Name="y"`},
		{"array", `p:=&rows;p[0].Name="y"`},
		{"slice", `s:=rows[:];s[0].Name="y"`},
		{"copy", `a:=rows;println(a[0].Name)`},
		{"closure", `f:=func(){rows[0].Name="y"};f()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
type Row struct{Name string}
var rows=[1]Row{{"x"}}
func get()*Row{return &rows[0]}
func main(){found:=get();if found!=nil{println(found.Name)};`+tc.body+`}`)
			rejectProfiles(t, d)
		})
	}
}
