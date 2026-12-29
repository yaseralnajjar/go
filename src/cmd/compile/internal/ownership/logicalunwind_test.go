// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const logicalStep = `
func step(i int)bool {
	println(i)
	if i==9{panic(i)}
	return i>0
}
func tick(i int)int{println(i);return i}
`

func TestLogicalUnwind(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"skip right", "ok=step(0)&&step(9)", "0\nfalse\n"},
		{"skip or", "ok=step(1)||step(9)", "1\ntrue\n"},
		{"left failure", "ok=step(9)&&step(1)", "9\nhandled\nfalse\n"},
		{"right failure", "ok=step(1)&&step(9)", "1\n9\nhandled\nfalse\n"},
		{"right or", "ok=step(0)||step(9)", "0\n9\nhandled\nfalse\n"},
		{"preserve", "ok=true;ok=step(1)&&step(9)", "1\n9\nhandled\ntrue\n"},
		{"nested", "ok=step(0)&&step(9)||step(2)&&step(3)", "0\n2\n3\ntrue\n"},
		{"early", "ok=step(1)&&(step(9)||step(3))", "1\n9\nhandled\nfalse\n"},
		{"return", "return step(1)&&(step(0)||step(2))", "1\n0\n2\ntrue\n"},
		{"guard", "if step(1)||step(9){ok=true}", "1\ntrue\n"},
		{"guard failure", "if step(0)||step(9){ok=true}", "0\n9\nhandled\nfalse\n"},
		{"nested argument", "ok=step(1)&&step(tick(9))", "1\n9\n9\nhandled\nfalse\n"},
		{"discard", "_=step(0)&&step(9)", "0\nfalse\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
`+logicalStep+`
func run()(ok bool){
	defer func(){if recover()!=nil{println("handled")}}()
	`+tc.body+`
	return
}
func main(){println(run())}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestLogicalUnwindImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingValues)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Read(active bool,n int)bool{return active && leaf.Next(n)>1}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/mid";"example.org/check/leaf")
func check(active bool,n int)(ok bool){
	defer func(){if recover()!=nil{println("failed")}}()
	ok=mid.Read(active,n)||active&&leaf.Next(n)>0
	return
}
func main(){
	println(check(false,0))
	println(check(true,1))
	println(check(true,0))
}`)
	checkProfiles(t, dir, "false\ntrue\nfailed\nfalse\n")
}

func TestLogicalUnwindSkipped(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingValues)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func falseVar()bool{return false}
func fail()int{panic(1)}
func main(){
	defer func(){if recover()!=nil{println("caught")}}()
	_=falseVar() && fail()==0
	n:=1
	_=n==0 && leaf.Next(1)>0
	_=n==0 && leaf.Next(0)>0
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestLogicalUnwindOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type count int
var seen int
func verify[T ~int](v T) T {
	seen=10*seen+1
	if v<0{panic(1)}
	return v
}
func mark(x int)int{seen=10*seen+x;return x}
func run(n count)(ok bool){
	defer println("last")
	defer func(){if recover()!=nil{println("caught")}}()
	defer println("first")
	ok=true
	ok=!(mark(2)==2 && !(count(mark(3))+verify(n)==3 && mark(4)>0))
	return
}
func main(){
	println(run(-1),seen)
	seen=0
	println(run(0),seen)
	seen=0
	println(run(1),seen)
}`)
	checkProfiles(t, dir, "first\ncaught\nlast\ntrue 231\nfirst\nlast\ntrue 2314\nfirst\nlast\nfalse 231\n")
}

func TestLogicalUnwindNested(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func div(i int)int{return 12/i}
func hit(i int)bool{return !(i<0 || !(div(i)>1 && div(i-1)>1))}
func run(i int)(v int){
	defer func(){if recover()!=nil{v=-1}}()
	if !(i<0||!hit(i)){return 3}
	return
}
func main(){println(run(-1),run(0),run(1),run(2),run(7))}`)
	checkProfiles(t, dir, "0 -1 -1 3 0\n")
}

func TestLogicalUnwindLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingValues)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
var calls,posts int
func next(i,stop int)bool{
	calls=calls*10+i+1
	if i==stop{panic(1)}
	return i<4
}
func advance(i int)int{posts++;return i+1}
func run(stop,limit int)(v int){
	calls=0
	posts=0
	defer func(){if recover()!=nil{v+=100}}()
Outer:
	for i:=0;i<limit && next(i,stop);i=advance(i) {
		if i==1{continue Outer}
		v++
		if i==2{break Outer}
	}
	return
}
func imported(stop int)(v int){
	defer func(){if recover()!=nil{v+=10}}()
	for ; v<4 && leaf.Next(stop-v)>0; v++ {}
	return
}
func quotient(i int)int{return 12/i}
func implicit(stop int)(v int){
	defer func(){if recover()!=nil{v+=10}}()
	for quotient(stop-v)>0 {v++}
	return
}
func direct(stop int)(v int){
	defer func(){if recover()!=nil{v+=10}}()
	for next(v,stop){v++}
	return
}
func main(){
	if run(0,0)!=0||calls!=0||posts!=0{return}
	if run(0,5)!=100||calls!=1||posts!=0{return}
	if run(1,5)!=101||calls!=12||posts!=1{return}
	if run(2,5)!=101||calls!=123||posts!=2{return}
	if run(3,5)!=2||calls!=123||posts!=2{return}
	if run(2,2)!=1||calls!=12||posts!=2{return}
	if imported(2)!=12||imported(4)!=4||imported(-1)!=0{return}
	if implicit(3)!=13||implicit(-1)!=0{return}
	if direct(3)!=13||direct(5)!=4{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}
