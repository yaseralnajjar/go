// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strconv"
	"strings"
	"testing"
)

func TestJoinBorrowedStrings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Join(parts []string) string {return strings.Join(parts,"/")}
func Pack(parts ...string) string {return Join(parts)}
func Size(parts []string) int {
	n:=0
	for _,part:=range parts{
		copied:=part
		n+=len(copied)
	}
	return n
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"strings";"strconv")
func main(){
	x:=strconv.Itoa(36)
	y:=strconv.Itoa(17)
	parts:=[]string{"prefix",x,y,""}
	a:=leaf.Join(parts)
	b:=leaf.Pack("prefix",x,y,"")
	c:=strings.Join([]string{x,"done"},"/")
	d:=strings.Join(nil,"-")
	empty:=leaf.Pack()
	single:=strings.Join([]string{a},"!")
	if a!="prefix/36/17/"||b!=a||c!="36/done"||d!=""||empty!=""||single!=a{return}
	if leaf.Size(parts)!=10||len(parts)!=4||cap(parts)!=4{return}
	if len(a)<2{return}
	tail:=a[2:]
	data:=[]string{tail,tail,y,"\x00","\xff"}
	sep:=strconv.Itoa(0)
	all:=strings.Join(data,sep)
	if all!="efix/36/17/0efix/36/17/0170\x000\xff"{return}
	if leaf.Size(data)==26{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestListRetention(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("strconv";"strings")
func main(){
	for i:=range 1000{
		a:=strconv.Itoa(i)
		b:=strconv.Itoa(i+1)
		parts:=[]string{a,b}
		// Other snapshots turn over while the list remains live.
		for j:=range 10{
			c:=strconv.Itoa(j)
			if len(c)!=1{return}
		}
		row:=strings.Join(parts,"-")
		if i==999 && row!="999-1000"{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectListEscape(t *testing.T) {
	for _, tc := range []struct{ name, extra, body string }{
		{"unproven index", "func read(ss []string)string{return ss[0]}", "println(read(parts))"},
		{"past end", "", "println(len(parts[1]))"},
		{"element assignment", "", "var s string;s=parts[0];println(s)"},
		{"element defer", "", "defer println(parts[0])"},
		{"mutate", "", "parts[0]=x"},
		{"element address", "", "p:=&parts[0];println(*p)"},
		{"replace", "", "parts=[]string{x}"},
		{"append", "", "parts=append(parts,x)"},
		{"view write", "", "other:=parts[:];other[0]=x;use(other)"},
		{"view defer", "", "defer use(parts[:])"},
		{"view escape", "func tail(a []string)[]string{return a[:]}", "use(tail(parts))"},
		{"view range", "", "other:=parts[:2];use(other)"},
		{"view address", "", "other:=parts[:];p:=&other[0];println(*p)"},
		{"alias reassigned", "", "other:=parts;other=parts;use(other)"},
		{"alias capture", "", "other:=parts;f:=func(){use(other)};f()"},
		{"captured", "", "f:=func(){use(parts)};f()"},
		{"delayed", "", "defer use(parts)"},
		{"delayed literal", "", "defer use([]string{x})"},
		{"write through call", "func change(ss []string){ss[0]=\"x\"}", "change(parts)"},
		{"return", "func first(ss []string)string{for _,s:=range ss{return s};return \"\"}", "println(first(parts))"},
		{"indirect return", "func hold(x string)string{return x};func first(ss []string)string{for _,s:=range ss{t:=s;return hold(t)};return \"\"}", "println(first(parts))"},
		{"outer variable", "", "var s string;for _,s=range parts{};println(s)"},
		{"reassign value", "", "for _,v:=range parts{v=x;println(v)}"},
		{"element capture", "", "for _,v:=range parts{f:=func(){println(v)};f()}"},
		{"keyed", "", "use([]string{2:x})"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func use(ss []string){for _,s:=range ss{println(s)}}
`+tc.extra+`
func main(){
	x:="value"
	parts:=[]string{x}
	use(parts)
	`+tc.body+"\n}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestListIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Last(ss []string)string{
	if len(ss)==0{return ""}
	return ss[len(ss)-1]
}
func Bytes(ss []string)int{
	n:=0
	for i:=range ss{n+=len(ss[i])}
	return n
}
func Read(ss []string,i int)string{
	if 0<=i && i<len(ss){return ss[i]}
	return ""
}`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf"; "strconv"; "strings")
func main(){
	a:=strconv.Itoa(42)
	b:=strconv.Itoa(37)
	list:=[]string{a,"",b}
	if list[0]!="42" || leaf.Bytes(list)!=4{return}
	first:=list[0]
	last:=leaf.Last(list)
	only:=strings.Join([]string{b},".")
	miss:=leaf.Read(list,-1)
	hit:=leaf.Read(list,2)
	if first=="42" && last=="37" && only==last && miss=="" && hit=="37"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestJoinLong(t *testing.T) {
	dir := setup(t)
	data := strings.Repeat("A\xff\x00", 3200)
	write(t, dir, "main.go", `package main
import "strings"
func main(){
	const data=`+strconv.Quote(data)+`
	parts:=[]string{data,"",data}
	row:=strings.Join(parts,"/")
	if row==data+"//"+data{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestNilStringList(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func nilPack(xs ...string)bool{return xs==nil}
func main(){
	var a []string
	b:=[]string{}
	c:=[]string(nil)
	x:=strings.Join(a,",")
	y:=strings.Join(b,"/")
	z:=strings.Join(c," ")
	if !nilPack() || nilPack(b...) || nilPack([]string{}...) || nil!=a || b==nil || c!=nil{return}
	if x=="" && y=="" && z=="" {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringListView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Tail(a []string,i int)string{
 if 0<=i&&i<=len(a){return strings.Join(a[i:],"/")}
 return ""
}`)
	write(t, dir, "main.go", `package main
import("strings";"strconv";"example.org/check/leaf")
func main(){
 for i:=range 128{
  x:=strconv.Itoa(i)
  y:=strconv.Itoa(i+1)
  parts:=[]string{"prefix",x,"tail",y}
  alias:=parts
  first:=alias[1:2:4]
  second:=first[1:3]
  for j:=range 16{q:=strconv.Itoa(j);if len(q)<1{return}}
  b:=leaf.Tail(second,0)
  c:=strings.Join(first,":")
  d:=strings.Join(alias[1:4],":")
  if i==127&&(b!="tail/128"||c!="127"||d!="127:tail:128"){return}
  if len(first)!=1||cap(first)!=3||len(second)!=2{return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
