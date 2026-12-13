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
