// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestNamedErrorOutput(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"guard", `err=negative(i);if err!=nil{if err.Error()!="negative"{v=-1};return};v=i;return`},
		{"after exit", `err=negative(i);if err==nil{v=i;return};if err.Error()!="negative"{v=-1};return`},
		{"compound", `err=negative(i);if err==nil || err.Error()!="negative"{v=i};return`},
		{"implicit zero", `if i<0{err=errors.New("negative");return};v=i;return`},
		{"multiple", `if i<0{v,err=0,errors.New("negative");return};v,err=i,nil;return`},
		{"direct", `if i<0{return 0,errors.New("negative")};return i,nil`},
		{"reset", `err=errors.New("negative");if i>=0{err=nil;v=i};return`},
		{"explicit", `v=i;if i<0{v=0;err=errors.New("negative")};return v,err`},
		{"forward", `if i==0{return};v,err=read(i);if err!=nil{v=0};return`},
		{"single", `err=negative(i);if err==nil{v=i};return`},
		{"binding", `n,e:=pick(i);v,err=n,e;return`},
		{"loop", `for j:=range 2{if j==0{err=errors.New("other")}else if i<0{err=errors.New("negative")}else{err=nil;v=i}};return`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+`
func negative(i int)(err error){if i<0{err=errors.New("negative")};return}
func pick(i int)(int,error){if i<0{return 0,errors.New("negative")};return i,nil}
func value(i int)(v int,err error){`+tc.body+`}
func main(){
    for k:=range 5{
        i:=k-2
        n,e:=value(i)
        if i<0{
            if n!=0||e==nil||e.Error()!="negative"{return}
        }else if e!=nil||n!=i{return}
    }
    println("pass")
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestNamedErrorImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "errors"
func Read(i int)(v int,err error){
    if i<0{v=7;err=errors.New("");return}
    v=i
    return
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Read(i int)(v int,err error){v,err=leaf.Read(i);if err!=nil{v++};return}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func main(){
    a,e:=mid.Read(-1)
    if a!=8||e==nil||e.Error()!=""{return}
    b,f:=mid.Read(42)
    if b==42&&f==nil{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestNamedErrorReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"backedge", `err=errors.New("x");if err!=nil{for range 2{if err.Error()!="x"{return};err=nil}};return`},
		{"else assignment", `err=errors.New("x");if err==nil{return}else{err=nil};if err.Error()!="x"{return};return`},
		{"later assignment", `err=errors.New("x");if err==nil{return};err=nil;if err.Error()!="x"{return};return`},
		{"multiple assignment", `err=errors.New("x");if err!=nil{_,err=read(2);if err.Error()!="x"{return}};return`},
		{"overwritten proof", `err=errors.New("x");if err!=nil{err=nil;if err.Error()=="x"{return}};return`},
		{"borrow", `p:=&err;*p=errors.New("");return`},
		{"capture", `defer func(){err=errors.New("")}();return`},
		{"dynamic", `err=errors.New(text);return`},
		{"alias", `err=errors.New("x");x:=err;return x`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+"func f(text string)(err error){"+tc.body+`}
func main(){e:=f("");if e!=nil{return}}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

// A recovered assignment must expose the last complete result. This
// includes a non-nil error with an empty message and an implicit nil.
func TestNamedErrorCommit(t *testing.T) {
	for _, tc := range []struct{ name, before, commit, check string }{
		{"assignment", `n,err=3,errors.New("before")`, `n,err=a[i],nil;return`, `a!=13||e==nil||e.Error()!="before"`},
		{"return", `n,err=3,errors.New("before")`, `return a[i],nil`, `a!=13||e==nil||e.Error()!="before"`},
		{"empty", `err=errors.New("")`, `n,err=a[i],nil;return`, `a!=10||e==nil||e.Error()!=""`},
		{"implicit nil", ``, `n,err=a[i],nil;return`, `a!=10||e!=nil`},
		{"explicit panic", `n,err=3,errors.New("before")`, `if i==2{panic(1)};return a[i],nil`, `a!=13||e==nil||e.Error()!="before"`},
		{"after commit", `n,err=3,errors.New("before")`, `n,err=a[1],nil;if i==2{panic(1)};return`, `a!=18||e!=nil`},
		{"multiple writes", `err=errors.New("first");err=nil;err=errors.New("last")`, `n,err=a[i],nil;return`, `a!=10||e==nil||e.Error()!="last"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+`
func pick(i int)(n int,err error){
    defer func(){if recover()!=nil{n+=10}}()
    `+tc.before+`
    a:=[2]int{7,8}
    `+tc.commit+`
}
func main(){
    a,e:=pick(2)
    if `+tc.check+`{return}
    b,f:=pick(1)
    if b==8&&f==nil{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestTrailingError(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Split(x int)(a int,b int,c bool,err error){
 if x==0{return}
 a,b,c,err=x,x+1,true,io.EOF
 return
}`)
	write(t, dir, "main.go", `package main
import ("io"; "example.org/check/leaf")
var calls int
func run(x int)(int,int,bool,error){
 calls++
 return leaf.Split(x)
}
func main(){
 a,b,c,e:=run(3)
 println(a,b,c,e==io.EOF)
 a,b,c,e=run(0)
 println(a,b,c,e==nil)
 _,b,_,_=run(7)
 x,y,_,e:=run(11)
 run(1)
 println(b,x,y,e==io.EOF,calls)
}`)
	checkProfiles(t, dir, "3 4 true true\n0 0 false true\n8 11 12 true 5\n")
}

func TestTrailingErrorReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"captured", "a,b,e:=split();f:=func()bool{return e==nil};println(a,b,f())"},
		{"address", "a,b,e:=split();p:=&e;println(a,b,*p==nil)"},
		{"unguarded", "a,b,e:=split();println(a,b,e.Error())"},
		{"indirect", "f:=split;p:=&f;a,b,e:=(*p)();println(a,b,e==nil)"},
		{"escaping", "a,b,e:=split();saved=e;println(a,b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			decl := ""
			if tc.name == "escaping" {
				decl = "var saved error"
			}
			write(t, dir, "main.go", `package main
func split()(int,int,error){return 1,2,nil}
`+decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
