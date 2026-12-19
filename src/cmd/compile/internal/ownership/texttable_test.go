// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const textCatalog = `package leaf
type Label string
var Words=[]string{"zero","one","two"}
var Names=[...]string{"A",3:"D"}
var aliases=[]Label{1:"alpha",3:"beta"}
var Missing []string
var Blank [3]string
func Read(i int)string{
	if i>=0&&i<len(Words){return Words[i]}
	return ""
}
func Alias() Label{
	for _,x:=range aliases{if len(x)==4{return x}}
	return ""
}
func Total()int{
	n:=0
	for i,v:=range Words{if Words[i]==v{n+=len(v)}}
	return n
}`

func TestTextTable(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"import", `func main(){if leaf.Read(-1)==""&&leaf.Read(0)=="zero"&&leaf.Read(3)==""&&leaf.Names[2]==""&&leaf.Names[3]=="D"{println("ok")}}`},
		{"named", `func main(){if leaf.Alias()=="beta"&&leaf.Total()==10{println("ok")}}`},
		{"zero", `func main(){if leaf.Blank[0]==""&&len(leaf.Missing)==0&&cap(leaf.Missing)==0{println("ok")}}`},
		{"array range", `func main(){n:=0;for i,w:=range leaf.Names{if w==leaf.Names[i]{n+=len(w)}};if n==2{println("ok")}}`},
		{"iteration", `func get()string{for _,w:=range leaf.Words{if w=="two"{return w}};return ""}
		func main(){if get()=="two"{println("ok")}}`},
		{"worker", `func work(c chan int){n:=len(leaf.Names[3]);for _,w:=range leaf.Words{n+=len(w)};c<-n}
		func main(){c:=make(chan int);go work(c);n:=<-c;if n==11{println("ok")}}`},
		{"shadow", `func main(){for _,w:=range leaf.Words{if w=="one"{w="ok";println(w)}};if leaf.Read(1)!="one"{println("changed")}}`},
		{"init", `var amount int
		func init(){for _,w:=range leaf.Words{amount+=len(w)}}
		func main(){if amount==10{println("ok")}}`},
		{"bytes", `var parts=[]string{"a\x00b",2:"\xff"}
		func main(){if len(parts)==3&&len(parts[0])==3&&len(parts[1])==0&&len(parts[2])==1&&leaf.Total()==10{println("ok")}}`},
		{"dynamic owner", `func get(i int)string{if i<0{return "x"};return leaf.Names[3]+leaf.Read(i)}
		func main(){s:=get(1);if s=="Done"{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textCatalog)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestTextTableReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"slice element", "leaf.Words[0]=\"bad\""},
		{"array element", "leaf.Names[2]=\"bad\""},
		{"slice header", "leaf.Words=nil"},
		{"array", "leaf.Names=[4]string{}"},
		{"swap", "leaf.Words[0],leaf.Words[1]=leaf.Words[1],leaf.Words[0]"},
		{"compound", "leaf.Words[0]+=\"!\""},
		{"clear", "clear(leaf.Words)"},
		{"append", "leaf.Words=append(leaf.Words,\"bad\")"},
		{"copy", "copy(leaf.Words,[]string{\"bad\"})"},
		{"address", "p:=&leaf.Words[0];*p=\"bad\""},
		{"alias", "a:=leaf.Words;a[0]=\"bad\""},
		{"slice", "a:=leaf.Names[:];a[0]=\"bad\""},
		{"range target", "for _,leaf.Words[0]=range leaf.Names{}"},
		{"worker", "go func(){leaf.Words[0]=\"bad\"}()"},
		{"negative", "i:=-1;println(leaf.Words[i])"},
		{"past end", "println(leaf.Words[len(leaf.Words)])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textCatalog)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestTextTableDefinitionReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"call", `func makeWord()string{return "red"}
		var names=[]string{makeWord()}`},
		{"mutable input", `var bytes=[]byte{'a'}
		var names=[1]string{string(bytes)}`},
		{"alias", `var first=[]string{"one"}
		var names=first`},
		{"computed length", `var names=make([]string,1)`},
		{"init overwrite", `var names=[]string{"red"}
		func init(){names[0]="blue"}`},
		{"pointer", `var names=[...]string{"red"}
		var ptr=&names[0]`},
		{"init alias", `var names=[]string{"one"}
		func init(){a:=names;a[0]="two"}`},
		{"range overwrite", `var names=[]string{"one"}
		func init(){for i:=range names{names[i]="two"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){for _,s:=range names{println(s)}}")
			rejectProfiles(t, dir)
		})
	}
}

func TestTextTableBounds(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"both", "if i>=0&&i<len(names){return names[i]}", true},
		{"reverse", "if len(names)>i&&0<=i{return names[i]}", true},
		{"constant", "if len(names)>2{return names[2]}", true},
		{"no lower bound", "if i<len(names){return names[i]}", false},
		{"no upper bound", "if i>=0{return names[i]}", false},
		{"inclusive", "if i>=0&&i<=len(names){return names[i]}", false},
		{"other header", "if i>=0&&i<len(more){return names[i]}", false},
		{"reassigned", "if i>=0&&i<len(names){i=len(names);return names[i]}", false},
		{"disjunction", "if i>=0||i<len(names){return names[i]}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type label string
var names=[]label{"zero","one","ok"}
var more=[]label{"zero","one","ok","three"}
//go:noinline
func lookup(i int)label{`+tc.body+`;return ""}
func main(){if lookup(2)=="ok"{println("ok")}}`)
			if tc.ok {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

func TestTextTableCall(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"local", `func count(a []string)int{n:=0;for _,s:=range a{n+=len(s)};return n}
		func main(){if count(leaf.Words)==10{println("ok")}}`},
		{"imported", `func main(){if leaf.Count(leaf.Words)==10{println("ok")}}`},
		{"two arguments", `func same(a,b []string)bool{return len(a)==len(b)}
		func main(){if same(leaf.Words,leaf.Words){println("ok")}}`},
		{"join", `import "strings"
		func main(){s:=strings.Join(leaf.Words,"-");if s=="zero-one-two"{println("ok")}}`},
		{"worker", `func work(c chan int){c<-leaf.Count(leaf.Words)}
		func main(){c:=make(chan int);go work(c);if <-c==10{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textCatalog+`
			func Count(a []string)int{n:=0;for _,w:=range a{n+=len(w)};return n}`)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestTextTableCallReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"mutate", `func set(a []string){if len(a)>0{a[0]="bad"}}
		func main(){set(leaf.Words)}`},
		{"alias", `func set(a,b []string){if len(a)>0&&len(b)>0{b[0]=a[0]}}
		func main(){set(leaf.Words,leaf.Words)}`},
		{"transitive", `func grow(a []string){a=append(a,"bad")}
		func forward(a []string){grow(a)}
		func main(){forward(leaf.Words)}`},
		{"store", `var saved []string
		func keep(a []string){saved=a}
		func main(){keep(leaf.Words)}`},
		{"defer", `func read(a []string){println(len(a))}
		func main(){defer read(leaf.Words)}`},
		{"return", `func save()[]string{return leaf.Words}
		func main(){p:=save();println(len(p))}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textCatalog)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			rejectProfiles(t, dir)
		})
	}
}

func TestTextTableViews(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `a:=leaf.Words; if len(a)>1 && a[1]=="one"{println("ok")}`},
		{"suffix", `if len(leaf.Words)>1 { a:=leaf.Words[1:]; b:=a[:]; if len(b)==2 && b[0]=="one"{println("ok")} }`},
		{"capacity", `if len(leaf.Words)>=3{a:=leaf.Words[1:2:2];if cap(a)==1&&len(a)==1&&a[0]=="one"{println("ok")}}`},
		{"range", `if len(leaf.Words)>1 {n:=0;for _,v:=range leaf.Words[1:]{n+=len(v)};if n==6{println("ok")}}`},
		{"call", `if len(leaf.Words)>1 {if leaf.Count(leaf.Words[1:])==6{println("ok")}}`},
		{"local", `if len(leaf.Words)>1 {a:=leaf.Words[1:];if total(a)==6{println("ok")}}`},
		{"chain", `a:=leaf.Words;if len(a)>1{b:=a[1:]; c:=b; if leaf.Count(c)==6{println("ok")}}`},
		{"empty", `a:=leaf.Missing[:]; if len(a)==0&&cap(a)==0{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textCatalog+`
func Count(a []string)int{n:=0;for _,v:=range a{n+=len(v)};return n}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func total(a []string)int{n:=0;for _,v:=range a{n+=len(v)};return n}
func main(){`+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestTextTableViewsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"store", `a:=leaf.Words[:];if len(a)>0{a[0]="bad"}`},
		{"header", `a:=leaf.Words; a=nil;println(len(a))`},
		{"pointer", `a:=leaf.Words[:];if len(a)>0{p:=&a[0];*p="bad"}`},
		{"chain", `a:=leaf.Words;b:=a[:];c:=b;clear(c)`},
		{"growth", `a:=leaf.Words[:0];a=append(a,"bad");println(len(a))`},
		{"unchecked suffix", `a:=leaf.Words[1:];println(len(a))`},
		{"unchecked range", `for _,v:=range leaf.Words[1:]{println(v)}`},
		{"unchecked maximum", `a:=leaf.Words[:0:1];println(cap(a))`},
		{"call", `set(leaf.Words[:])`},
		{"call alias", `a:=leaf.Words;b:=a[:];set(b)`},
		{"closure", `a:=leaf.Words;go func(){clear(a)}()`},
		{"copy", `a:=leaf.Words;b:=a[:];copy(b,[]string{"bad"})`},
		{"overwrite", `a:=leaf.Words;b:=a[:];for _,b[0]=range a{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textCatalog)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func set(a []string){if len(a)>0{a[0]="bad"}}
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
