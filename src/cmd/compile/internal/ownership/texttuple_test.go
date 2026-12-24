// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const textTupleLibrary = "package leaf" + textTupleFunctions
const textTupleFunctions = `
func RelayPair(s string)(string,bool){return Pair(s,2)}
func Pair(s string,n int)(text string,ok bool){
	if n==0{return "",false}
	if n==1{return s,true}
	return s+"!",true
}
func Middle(s string)(int,string,bool){return 1,s+"+",true}
func Last(b []byte)(bool,string){return true,string(b)}
`

func TestTextTuple(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"order", `
func run(s string,n int){
	text,ok:=leaf.Pair(s,n)
	println(text,ok)
	x,y,z:=leaf.Middle(text)
	println(x,y,z)
}
func main(){run("a",0);run("b",1);run("c",2)}
`, " false\n1 + true\nb true\n1 b+ true\nc! true\n1 c!+ true\n"},
		{"forward", `
func relay(s string) (string,bool){return more(s)}
func more(s string) (string,bool){return leaf.Pair(s,2)}
func first(s string) string {t,_:=relay(s);return t}
func main(){x:=first("ok");println(x)}
`, "ok!\n"},
		{"snapshot", `
func main(){
	b:=[]byte("source")
	ok,s:=leaf.Last(b)
	b[0]='!'
	if len(s)==0{return}
	v:=s[1:]
	println(ok,s,v)
}
`, "true source ource\n"},
		{"discard", `
func main(){
	leaf.Pair("abc",2)
	_,ok:=leaf.Pair("abc",1)
	a,_,b:=leaf.Middle("a")
	println(ok,a,b)
}
`, "true 1 true\n"},
		{"loop", `
func main(){
	for i:=0;i<3;i++{
		s,ok:=leaf.Pair("go",i)
		if !ok{continue}
		println(s)
	}
}
`, "go\ngo!\n"},
		{"unwind", `
func main(){
	defer func(){println(recover()!=nil)}()
	s,ok:=leaf.Pair("bad",2)
	if ok && s=="bad!"{panic(1)}
}
`, "true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textTupleLibrary)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestTextTupleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"replace", `func main(){s,ok:=leaf.Pair("a",2); s="b";println(s,ok)}`},
		{"reuse", `func main(){s:="";s,ok:=leaf.Pair("a",2);println(s,ok)}`},
		{"alias", `func main(){s,ok:=leaf.Pair("a",2);p:=&s;*p="new";println(s,ok)}`},
		{"view", `func bad()(string,bool){s,ok:=leaf.Pair("a",2);return s[1:],ok}
func main(){s,ok:=bad();println(s,ok)}`},
		{"late", `func main(){defer leaf.Pair("a",2)}`},
		{"capture", `func main(){s,ok:=leaf.Pair("a",2);f:=func(){println(s)};f();println(ok)}`},
		{"short", `func main(){var t string; {s,_:=leaf.Pair("a",2); t=s[1:]};println(t)}`},
		{"launch", `func main(){go leaf.Pair("a",2)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textTupleLibrary)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("ownership: %v %s", err, out)
			}
		})
	}
}
