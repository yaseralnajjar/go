// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestRecoverBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(i int8)(out int){
	s:=make([]int,2)
	s[1]=12
	out=31
	defer func(){if recover()!=nil{out++}}()
	out=s[i]
	return
}
func wide(i uint64)(v int){
	var a [4]int
	a[3]=7
	defer func(){if recover()!=nil{v=9}}()
	return a[i]
}
func part(s string,i,j int)(v string){
	defer func(){if recover()!=nil{println("caught")}}()
	return s[i:j]
}
func main(){
	if read(1)!=12||read(-1)!=32||read(2)!=32||read(127)!=32{return}
	if wide(3)!=7||wide(^uint64(0))!=9||wide(4)!=9{return}
	if part("abc",0,3)!="abc"||part("abc",1,1)!=""{return}
	if part("abc",-1,2)!=""||part("abc",1,-1)!=""||part("abc",2,1)!=""||part("abc",0,4)!=""{return}
	defer func(){if recover()!=nil{println("pass")}}()
	s:=make([]int,1)
	i:=2
	_=s[i]
	println("bad")
}`)
	checkProfiles(t, dir, "caught\ncaught\ncaught\ncaught\npass\n")
}

func TestExtentScope(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"after guard", "if len(s)>0{s[0]=1};_=s[0]"},
		{"other branch", "if len(s)>0{s[0]=1}else{_=s[0]}"},
		{"not enough", "if len(s)>=1{_=s[1]}"},
		{"wrong name", "if len(t)>0{_=s[0]}"},
		{"conditional append", "var a []int;if len(t)>0{a=append(a,1)};_=a[0]"},
		{"capacity not length", "a:=make([]int,1,2);b:=a[:1];_=b[1]"},
		{"reduced capacity", "a:=make([]int,2);b:=a[:1:1];_=b[1]"},
		{"narrowed slice", "a:=make([]int,2);b:=a[1:];_=b[1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func f(s,t []int){`+tc.body+`}
func main(){var x,y []int;f(x,y)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestRecoverStoreAndArithmetic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Count int8
func store(s []int,i int64,x int)(ok bool){
	defer func(){if recover()!=nil{ok=false}}()
	ok=true
	s[i]=x
	return
}
func set(i uint64)(v int) {
	var a [2]int
	defer func(){if recover()!=nil{v=13}}()
	a[i]=42
	return a[0]
}
func div(x,y int64)(z int64) {
	z=11
	defer func(){if recover()!=nil{z++}}()
	z=x/y
	return
}
func rem(x,y uint8)(z uint8) {
	defer func(){if recover()!=nil{z=89}}()
	return x%y
}
func update(x int,n int)(z int) {
	z=x
	defer func(){if recover()!=nil{z++}}()
	z/=n
	z<<=n
	return
}
func left(n Count)(z int32) {
	defer func(){if recover()!=nil{z=17}}()
	return 2<<n
}
func right(x int16,n int64)(z int16) {
	defer func(){if recover()!=nil{z=18}}()
	return x>>n
}
func main(){
	s:=make([]int,2)
	if !store(s,1,4)||store(s,-1,5)||store(s,2,6)||s[0]!=0||s[1]!=4{return}
	if set(0)!=42||set(1)!=0||set(^uint64(0))!=13{return}
	if div(16,3)!=5||div(9,0)!=12||div(-1<<63,-1)!=-1<<63{return}
	if rem(8,3)!=2||rem(8,0)!=89{return}
	if update(8,0)!=9||update(8,2)!=16||update(8,-1)!=-7{return}
	if left(-128)!=17||left(2)!=8||left(32)!=0||left(127)!=0{return}
	if right(-100,-1)!=18||right(-100,3)!=-13||right(-100,1<<62)!=-1{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}
