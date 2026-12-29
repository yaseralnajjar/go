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
func Both(s string)(string,int,string){return s+"a",1,s+"bb"}
func Twice(s string)(string,string){x:=s+"!"; y:=x; return x,y}
func Read(s string)(string,string,error){return s,s+"!",nil}
func Named(s string, ok bool)(a,b string,err error){
	if !ok{return}
	a,b=Twice(s)
	a=a+"?"
	return
}
func Branch(s string, n int)(a,b string,err error){
	for i:=0;i<n;i++{
		if i&1==0{
			a,b=Twice(s)
		}else{
			a=a+"?"
		}
	}
	return
}
func Format(s string,n int)string{
	var value string
	for range n{
		if value==""{value=s}else{value=value+"!"}
	}
	return value
}
func Fields(s string)(key,value string){
	if len(s)>1{return s[:1],s[1:]}
	return s,""
}
func Parts(s string)(string,string,string,string){
	if len(s)==0{return "","","",""}
	return s,s[:1],s[1:],s
}
func ThroughLocal(x string)string{
	s:=x+x
	_=len(s)
	var t string
	t=s
	return t
}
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
		{"siblings", `
func relay(s string)(string,int,string){return leaf.Both(s)}
func main(){
	a,n,b:=relay("go")
	c,d:=leaf.Twice(b)
	println(a,n,b,c,d)
}`, "goa 1 gobb gobb! gobb!\n"},
		{"error", `
func relay(s string)(string,string,error){return leaf.Read(s)}
func main(){
	a,b,err:=relay("go")
	println(a,b,err==nil)
}`, "go go! true\n"},
		{"views", `
func show(s string){
	key,val:=leaf.Fields(s)
	all,x,y,last:=leaf.Parts(s)
	println(key,val,all,x,y,last)
}
func main(){s:="a";t:=s+s;show(t);show(s);show("")}
`, "a a aa a a aa\na  a a  a\n     \n"},
		{"branch", `
func main(){
	for i:=0;i<4;i++{
		a,b,err:=leaf.Branch("go",i)
		println(i,a,b,err==nil)
	}
}`, "0   true\n1 go! go! true\n2 go!? go! true\n3 go! go! true\n"},
		{"local", `
func main(){println(leaf.Format("abc",0),leaf.Format("abc",1),leaf.Format("abc",3))}
`, " abc abc!!\n"},
		{"named", `
func main(){
	a,b,err:=leaf.Named("go",true)
	println(a,b,err==nil)
	c,d,failure:=leaf.Named("go",false)
	println(len(c),len(d),failure==nil)
}`, "go!? go! true\n0 0 true\n"},
		{"discard siblings", `
func main(){
	for range 2{
		_,_,s:=leaf.Both("ok")
		x,_,_:=leaf.Read(s)
		println(x)
	}
	leaf.Read("unused")
}`, "okbb\nokbb\n"},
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
		{"last view escapes", `func main(){var out string;{s:="a";v:=s+s;_,_,_,last:=leaf.Parts(v);out=last};println(out)}`},
		{"last view reused", `func main(){t:="";s:="a";v:=s+s;k,t:=leaf.Fields(v);println(k,t)}`},
		{"join borrow", `func stale(s string,b bool)(a string,ok bool){
			a=s+"!"
			v:=a[:]
			if b{a=s+"?"}
			println(v)
			return a,true
		}
		func main(){s,b:=leaf.Pair("a",2);x,ok:=stale(s,b);println(x,ok)}`},
		{"named capture", `func escape(s string)(a,b string,err error){a,b=leaf.Twice(s);defer func(){a=b}();return}
func main(){a,b,err:=escape("x");println(a,b,err==nil)}`},
		{"overwrite sibling", `func main(){a,b:=leaf.Twice("x");b=a;println(a,b)}`},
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

func TestTextHeader(t *testing.T) {
	dir := setup(t)
	write(t, dir, "header/header.go", `package header

import (
	"errors"
	"strings"
)

var ErrSeparator = errors.New("missing header separator")

func Split(line string) (string, string, error) {
	key, value, ok := strings.Cut(line, ":")
	if !ok {
		return "", "", ErrSeparator
	}
	return strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value), nil
}
`)
	write(t, dir, "main.go", `package main

import "example.org/check/header"

func show(line string) {
	key, value, err := header.Split(line)
	if err != nil {
		println(err == header.ErrSeparator, err.Error())
		return
	}
	println(key, value)
}

func main() {
	show("Content-Type: application/json ")
	show("bad")
	show("Date: 12:00")
}
`)
	checkProfiles(t, dir, "content-type application/json\ntrue missing header separator\ndate 12:00\n")
}

func TestTextTupleComposition(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"named bounds", `
func key(s string)(key,value string,err error){
 raw,_,ok:=strings.Cut(s,":")
 if !ok{return "","",nil}
 key=strings.TrimSpace(strings.ToLower(raw))
 value=strings.TrimSpace(s[len(raw):])
 return
}
func main(){for range 32{a,b,e:=key(" KEY :val ");if a!="key"||b!=":val"||e!=nil{return}};println("ok")}
`, "ok\n"},
		{"rebind", `
func parts(s string)bool{
 a,r:=fields(s)
 if a=="" {return false}
 var ok bool
 if r,ok=strings.CutPrefix(r,"/");!ok{return false}
 b,r:=fields(r)
 return b!="" && r==""
}
func fields(s string)(string,string){
 for i:=range len(s){if s[i]=='/'{return s[:i],s[i:]}}
 return s,""
}
func main(){s:=strings.ToLower("A/B");println(parts(s),parts("a/"),parts("a/b/c"))}
`, "true false false\n"},
		{"call order", `
func mark(s string)string{print("A");return strings.ToLower(s)}
func delim()string{print("B");return ":"}
func main(){x,y,ok:=strings.Cut(strings.TrimSpace(mark(" ID:ABC ")),delim());println(x,y,ok)}
`, "ABid abc true\n"},
		{"alternative exits", `
func head(s string)(string,string){
 if len(s)>0{return s[:1],s[1:]};return s,""
}
func parse(s string,b bool)(a,r string) {
 if b{return head(s)}
 return strings.ToLower(s),"done"
}
func main(){a,r:=parse("ABC",true);c,d:=parse("ABC",false);println(a,r,c,d)}
`, "A BC abc done\n"},
		{"initializer", `
func field(s string)(key,value string,err error) {
 var ok bool
 if value,ok=strings.CutPrefix(s,";");!ok{return "","",nil}
 key,value,_=strings.Cut(value,"=")
 key=strings.ToLower(key)
 return key,value,nil
}
func main(){key,value,err:=field(";ID=Alpha");println(key,value,err==nil)}
`, "id Alpha true\n"},
		{"short declaration", `
func parse(s string)(key,value string,err error){
 key,tail,ok:=strings.Cut(s,":")
 if !ok{return "","",nil}
 value=strings.ToUpper(tail)
 return key,value,nil
}
func main(){a,b,e:=parse("K:abc");println(a,b,e==nil)}
`, "K ABC true\n"},
		{"return view", `
func normalize(s string)string{return strings.TrimSpace(strings.ToLower(s))}
func main(){println(normalize(" TEST "))}
`, "test\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"strings\"\n"+tc.body)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// Sharing a root does not imply either sibling bounds the other.
func TestTextTupleSiblingBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func crop(s string)int{a,b,_:=strings.Cut(s,":");return len(a[len(b):])}
func main(){println(crop("a:abcdef"))}
`)
	rejectProfiles(t, dir)
}

// The scalar between two views and the lowered error pair do not
// borrow storage. Both data headers refer to argument one.
const textViewLibrary = `package leaf

func Split(n int, s string) (string, int, string, error) {
	if n < 0 || n > len(s) { return "", 0, s, nil }
	return s[:n], n, s[n:], nil
}

func Next(s string) (string, error) {
	if len(s) == 0 { return "", nil }
	return s[1:], nil
}

func Choose(a, b string, first bool) (string, error) {
	if first { return a, nil }
	return b, nil
}
`

func TestTextViewTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", textViewLibrary)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Cut(s string) (string, int, string, error) { return leaf.Split(1, s) }
`)
	write(t, dir, "main.go", `package main

import (
	"example.org/check/leaf"
	"example.org/check/relay"
)

func consume(s string) {
	initial := s
	for len(s)>0 {
		head,n,tail,err := relay.Cut(s)
		if err!=nil { return }
		s=tail
		println(head,n,len(s),initial)
	}
}

func replace(s string) {
	initial,n,rest,err := leaf.Split(1,s)
	alias := rest
	s+="!"
	println(initial,n,rest,alias,s,err==nil)
}

func keep(s string) {
	dst:=s+"!"
	next:=s+s
	_,_,tail,err:=leaf.Split(1,next)
	dst=next
	println(dst,tail,err==nil)
}

func main(){
	a:="ab"
	b:=a+a
	consume(b)
	replace(b)
	keep(b)
	x,n,y,e:=leaf.Split(2,a+a)
	println(x,n,y,e==nil)
	leaf.Split(1,b)
	_,m,_,err:=leaf.Split(2,b)
	println(m,err==nil)
	p,ok:=leaf.Choose(a,b,false)
	println(p,ok==nil)
}`)
	checkProfiles(t, dir, "a 1 3 abab\nb 1 2 abab\na 1 1 abab\nb 1 0 abab\na 1 bab bab abab! true\nabababab bababab true\nab 2 ab true\n2 true\nabab true\n")
}

func TestTextViewBounds(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"old length", "if len(s)>0{t,e:=leaf.Next(s);if e==nil{s=t;println(s[0])}}"},
		{"intervening write", "if len(s)>0{t,e:=leaf.Next(s);if e==nil{t=\"\";s=t;println(s[0])}}"},
		{"different source", "if len(s)>0{t,e:=leaf.Next(other);if e==nil{s=t;println(s[0])}}"},
		{"other projection", "if len(s)>0{h,_,t,e:=leaf.Split(1,s);if e==nil && len(h)>0{s=t;println(s[0])}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", textViewLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func f(s,other string){`+tc.body+`}
func main(){f("x","")}`)
			rejectProfiles(t, dir)
		})
	}
}
