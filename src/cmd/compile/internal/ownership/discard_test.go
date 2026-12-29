// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestDiscardFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func touch(p *int,i int)bool{
 *p++
 if i==0{panic(i)}
 return false
}
func read(s string,i int)byte{return s[i]}
func check(mode int)(n int){
 defer func(){if recover()!=nil{n+=10}}()
 if mode==0{
  touch(&n,0)
 }else if mode==1{
  for i:=range 3{
   touch(&n,1-i)
  }
 }else if mode==2{
  read("go",mode)
 }else{
  read("go",0)
  touch(&n,1)
 }
 n+=20
 return
}
func main(){
 if check(0)==11&&check(1)==12&&check(2)==10&&check(3)==21{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestDiscardTupleFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func step(p *int,stop int)(int,bool){
 *p++
 if *p==stop{panic(stop)}
 return *p,true
}
func divide(x int)(int,int){return 5/x,4}
func run(stop int)(n int){
 defer func(){if recover()!=nil{n+=10}}()
 for range 4{step(&n,stop)}
 divide(stop)
 return n+20
}
func main(){if run(2)==12&&run(0)==14&&run(5)==24{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDiscardOwner(t *testing.T) {
	const prefix = `package main
func cell(n int)*int{p:=new(int);*p=n;switch *p{case 0:println("0");case 1:println("1");case 2:println("2");case 3:println("3")};return p}
func text()string{a:=[]byte{65,66};println("made");return string(a)}
func fixed()[]int{return make([]int,4)}
func clone(a []int)[]int{return append([]int{},a...)}
`
	for _, tc := range []struct{ name, body, want string }{
		{"calls", `cell(1);cell(2)`, "1\n2\n"},
		{"blank", `_=cell(1);_=cell(2)`, "1\n2\n"},
		{"branch", `for i:=range 4 {if i==0{continue};if i==2{_=cell(i)}else{cell(i)}}`, "1\n2\n3\n"},
		{"string", `text();_=text()`, "made\nmade\n"},
		{"fixed", `fixed();_=fixed();println("fixed")`, "fixed\n"},
		{"clone", `a:=[]int{1,2};clone(a);_=clone(a);if a[1]==2{println("2")}`, "2\n"},
		{"mixed", `for i:=range 2{fixed();cell(i);_=text()}`, "0\nmade\n1\nmade\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestDiscardOwnerFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingFactory)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func cell(n int)*int{p:=new(int);*p=n;if n==0{panic(1)};return p}
func run(fail int)(n int){
 defer func(){if recover()!=nil{n+=10}}()
 cell(1-fail)
 n++
 _=cell(2-fail)
 n++
 leaf.Cell(3-fail)
 n++
 _=leaf.Cell(4-fail)
 n++
 return
}
func main(){if run(0)==4 && run(1)==10 && run(2)==11 && run(3)==12 && run(4)==13{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestImmediateOwners(t *testing.T) {
	const pre = `package main
func fresh(n int)*int{p:=new(int);*p=n;return p}
func printValue(p *int){if *p==42{println("pass")}}
func read(p *int)int{return *p}
func take(a,b *int)int{return *a*10+*b}
func makeText()string{b:=[]byte{65,66};return string(b)}
func length(s string)int{return len(s)}
func fixed()[]byte{return make([]byte,42)}
func size(s []byte)int{return len(s)}
func clone(a []byte)[]byte{return append([]byte{},a...)}
func next(p *int)*int{*p++;q:=new(int);*q=*p;return q}
`
	for _, tc := range []struct{ name, body string }{
		{"index", `func main(){n:=fixed()[41];if n==0{println("pass")}}`},
		{"snapshot", `func readText(i int)(n byte){defer func(){if recover()!=nil{n=33}}();n=makeText()[i];return};func main(){if readText(1)==66 && readText(2)==33{println("pass")}}`},
		{"laterEffect", `func use(a *int,b *int)int{*b++;return *a*10+*b};func main(){v:=0;n:=use(next(&v),&v);if n==12 && v==2{println("pass")}}`},
		{"dereference", `func main(){n:=*fresh(42);if n==42{println("pass")}}`},
		{"length", `func main(){n:=len(makeText());if n==2{println("pass")}}`},
		{"capacity", `func main(){n:=cap(fixed());if n==42{println("pass")}}`},
		{"statement", `func main(){printValue(fresh(42))}`},
		{"value", `func main(){n:=read(fresh(42));if n==42{println("pass")}}`},
		{"assignment", `func main(){n:=0;for range 42{n=read(fresh(n+1))};if n==42{println("pass")}}`},
		{"return", `func pair()int{return take(fresh(4),fresh(2))};func main(){if pair()==42{println("pass")}}`},
		{"order", `func main(){v:=0;n:=take(next(&v),next(&v));if n==12 && v==2{println("pass")}}`},
		{"string", `func main(){n:=length(makeText());if n==2{println("pass")}}`},
		{"fixed", `func main(){n:=size(fixed());if n==42{println("pass")}}`},
		{"clone", `func main(){b:=[]byte{1,2};n:=size(clone(b));if n==2{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pre+tc.body)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestFrameFault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func mark(n *int){*n=*n*10+1}
func read(i int64, j uint64, d int, op int)(n int){
	n=7
	defer func(){if recover()!=nil{n+=100}}()
	defer mark(&n)
	s:=leaf.New()
	s[6]=12
	switch op{
	case 0:n=int(s[i])
	case 1:s[j]=0;n=int(s[6])
	case 2:n/=d
	case 3:n<<=i
	case 4:if s[j]>0 {n=15}
	case 5:return int(s[j])
	case 6:n=int(s[i])+int(s[j])/d
	}
	return
}
func main(){
	if read(6,0,0,0)!=121||read(0,6,0,1)!=1||read(0,0,2,2)!=31{return}
	if read(0,0,0,3)!=71||read(0,6,0,4)!=151||read(0,6,0,5)!=121||read(6,6,6,6)!=141{return}
	if read(-1,0,0,0)!=171||read(0,7,0,1)!=171||read(0,0,0,2)!=171||read(-1,0,0,3)!=171{return}
	if read(0,^uint64(0),0,4)!=171||read(0,7,0,5)!=171||read(6,7,1,6)!=171||read(6,6,0,6)!=171{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestTemporaryMake(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func Fill(s []byte, n byte) int {
	if s == nil { return -1 }
	if len(s) == 0 { return cap(s) }
	s[0] += n
	return int(s[0]) + len(s) + cap(s)
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Buffer []byte
func main() {
	println(leaf.Fill(make([]byte,0), 0),leaf.Fill(make([]byte,0,7), 0))
	println(leaf.Fill(make(Buffer,5,13), 24))
	x := leaf.Fill(make([]byte,3),make([]byte,4)[3])
	println(x)
	for range 3 { println(leaf.Fill(make([]byte,1),40)) }
}`)
	checkProfiles(t, dir, "0 7\n42\n6\n42\n42\n42\n")
}

func TestRejectTemporaryMake(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"borrowed result", "v:=view(make([]byte,3));println(len(v))"},
		{"deferred", "defer use(make([]byte,3))"},
		{"capacity only", "use(make([]byte,0,1));println(make([]byte,0,1)[0])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func view(s []byte) []byte { return s }
func use(s []byte) { println(len(s)) }
func main() {`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
