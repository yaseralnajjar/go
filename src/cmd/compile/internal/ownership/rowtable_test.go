// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

const rowLibrary = `package leaf
type Row struct { Name string; Value int; Enabled bool }
type List []Row
var Rows = List{{Name:"alpha",Value:40},2:{Name:"beta",Value:2,Enabled:true}}
var Fixed = [...]Row{{Name:"alpha",Value:40},2:{Name:"beta",Value:2,Enabled:true}}
var Empty []Row
func Lookup(name string) int {
	for _, r:=range Rows {
		if r.Name==name {return r.Value}
	}
	return -1
}
func At(i int) string {
	if i<0||i>=len(Rows){return "-"}
	return Rows[i].Name
}
`

func TestRowTable(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"lookup", `func main(){println(leaf.Lookup("beta"),leaf.Lookup("none"),leaf.At(-1),leaf.At(0),leaf.At(1),leaf.At(3))}`, "2 -1 - alpha  -\n"},
		{"bounds", `func main(){if len(leaf.Rows)>2{println(leaf.Rows[2].Name,leaf.Rows[2].Enabled,leaf.Fixed[0].Value,len(leaf.Empty),cap(leaf.Rows))}}`, "beta true 40 0 3\n"},
		{"index", `func main(){s:=0;for i:=range leaf.Rows{s+=leaf.Rows[i].Value};println(s)}`, "42\n"},
		{"copy", `func main(){for _,r:=range leaf.Rows{if r.Enabled{r.Value++;r.Name="other";println(r.Name,r.Value)}};println(leaf.At(2),leaf.Lookup("beta"))}`, "other 3\nbeta 2\n"},
		{"array", `func main(){for _,r:=range leaf.Fixed{if r.Enabled{println(r.Name,r.Value)}}}`, "beta 2\n"},
		{"worker", `func sum(c chan int){n:=0;for _,r:=range leaf.Rows{n+=r.Value};c<-n}
func main(){c:=make(chan int);go sum(c);println(<-c)}`, "42\n"},
		{"early", `func find()string{for _,r:=range leaf.Rows{if r.Value>0{return r.Name}};return ""}
func main(){println(find())}`, "alpha\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", rowLibrary)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
`+tc.code)
			checkProfiles(t, d, tc.want)
		})
	}
}

func TestRowTableReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"header", "leaf.Rows=nil"},
		{"header address", "p:=&leaf.Rows;println(len(*p))"},
		{"alias", "a:=leaf.Rows;println(len(a))"},
		{"slice", "a:=leaf.Rows[:];println(len(a))"},
		{"row", "leaf.Rows[0]=leaf.Row{}"},
		{"field", `leaf.Rows[1].Name="other"`},
		{"update", "leaf.Rows[1].Value++"},
		{"tuple", `leaf.Rows[0].Name,leaf.Rows[2].Value="x",1`},
		{"address", "p:=&leaf.Rows[0].Value;*p=1"},
		{"pointer", `p:=&leaf.Rows[0];p.Name="other"`},
		{"array", `leaf.Fixed[0].Name="other"`},
		{"copy address", "for _,r:=range leaf.Rows{q:=&r;println(q.Name)}"},
		{"dynamic copy", `for _,r:=range leaf.Rows{b:=[]byte("new");s:=string(b);r.Name=s;println(r.Name)}`},
		{"unbounded", "println(leaf.Empty[0].Name)"},
		{"clear", "clear(leaf.Rows)"},
		{"append", "leaf.Rows=append(leaf.Rows,leaf.Row{})"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", rowLibrary)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+`}`)
			rejectProfiles(t, d)
		})
	}
}

func TestRowTableDefinitionReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"call", `func mark()string{println("mark");return "text"};var Rows=[]Row{{Name:mark()}}`},
		{"init", `var Rows=[]Row{{Name:"text"}};func init(){Rows[0].Name="other"}`},
		{"callback", `var Rows=[]struct{Name string;Call func()}{{Name:"text",Call:func(){}}}`},
		{"pointer", `var Rows=[]struct{Name string;Value *int}{{Name:"text",Value:new(int)}}`},
		{"map", `var Rows=[]struct{Name string;Value map[int]int}{{Name:"text"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", `package leaf
type Row struct{Name string}
`+tc.decl)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){println(len(leaf.Rows))}`)
			rejectProfiles(t, d)
		})
	}
}

const functionTable = `package leaf
type Rule struct {Name string; Test func(string)bool; Version int}
func ok(k string)bool{return k=="ok"}
var Rules=[]Rule{{"old",ok,1},{"new",func(k string)bool{return k=="new"||k=="alt"},3},{Name:"none"}}
var Fixed=[...]Rule{{"copy",ok,4}}
`

func TestRowTableFunctions(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", functionTable)
	write(t, d, "main.go", `package main
import "example.org/check/leaf"
func sum(c chan int) {
 v:=0
 for _,r:=range leaf.Rules{v+=r.Version}
 c<-v
}
func main(){
 c:=make(chan int)
 go sum(c)
 println(<-c)
 for i:=range leaf.Rules {println(leaf.Rules[i].Name)}
 println(leaf.Fixed[0].Version)
}`)
	checkProfiles(t, d, "4\nold\nnew\nnone\n4\n")
}

func TestRowTableFunctionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"call", `if leaf.Fixed[0].Test("ok"){println(1)}`},
		{"copy", `for _,r:=range leaf.Rules{f:=r.Test;println(f("ok"))}`},
		{"borrow", `p:=&leaf.Fixed[0].Test;println((*p)("ok"))`},
		{"write", `leaf.Fixed[0].Test=nil`},
		{"iteration", `for _,r:=range leaf.Rules{r.Test=nil}`},
		{"method", `for _,r:=range leaf.Rules{println(r.Check())}`},
		{"local method", `println(leaf.CheckFirst())`},
		{"tuple", `leaf.Fixed[0].Test,leaf.Fixed[0].Name=nil,"x"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			decl := functionTable
			want := "function field of a read-only table"
			if tc.name == "method" || tc.name == "local method" {
				decl += `func (r Rule)Check()bool{return r.Test(r.Name)}
`
				// An importer requests a method name, so selectFunctions
				// omits receivers with no callable ownership contract.
				// A local call retains the exact declaration.
				if tc.name == "method" {
					want = "range copy requires a direct field access"
				} else {
					decl += `func CheckFirst()bool{return Fixed[0].Check()}`
					want = "unsupported function declaration"
				}
			}
			write(t, d, "leaf/leaf.go", decl)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+`}`)
			rejectProfilesWith(t, d, want)
		})
	}
}

func TestRowTableFunctionSourceReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"bound", `type T int;func(t T)check(s string)bool{return t==1};var Bad=[]Rule{{Test:T(1).check}}`},
		{"capture", `func capture(x string)func(string)bool{return func(k string)bool{return k==x}};var Bad=[]Rule{{Test:capture("x")}}`},
		{"variable", `var f=ok;var Bad=[]Rule{{Test:f}}`},
		{"side effect", `func initRule()func(string)bool{println("init");return ok};var Bad=[]Rule{{Test:initRule()}}`},
		{"mutation", `var Bad=[]Rule{{Test:ok}};func init(){Bad[0].Test=nil}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", functionTable+tc.decl)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){println(len(leaf.Bad))}`)
			rejectProfiles(t, d)
		})
	}
}

func TestRowTableSettings(t *testing.T) {
	d := setup(t)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, d, append(flags, "cmd/compile/internal/ownership/testdata/settings")...); err != nil {
			t.Fatalf("build %q: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(d, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %q: %v\n%s", flags, err, out)
		}
	}
}
