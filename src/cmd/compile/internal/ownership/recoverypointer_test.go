// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// A deferred argument names a particular allocation. A capture in the
// very same handler can read a different allocation after a replacement.
// Replay the registrations independently of the compiler's cleanup flags.
func TestRecoveryPointerOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell(v int)*int{p:=new(int);*p=v;return p}
func fail(){panic(1)}
func run(mask int)(v int){
    p:=cell(1)
    defer func(saved *int){
        if recover()!=nil{v=v*10+9}
        v=v*100+*saved*10+*p
    }(p)
    if mask&1!=0{p=cell(2)}
    if mask&2!=0{
        defer func(saved *int){
            if recover()!=nil{v=v*10+8}
            v=v*100+*saved*10+*p
        }(p)
    }
    if mask&4!=0{for range 2{p=cell(*p+1)}}
    if mask&8!=0{defer fail()}
    if mask&16!=0{panic(2)}
    return
}
func main(){for i:=range 32{println(run(i))}}`)
	var want strings.Builder
	for mask := range 32 {
		second := 1 + mask&1
		current := second
		if mask&4 != 0 {
			current += 2
		}
		failed := mask&24 != 0
		v := 0
		if mask&2 != 0 {
			if failed {
				v = 8
				failed = false
			}
			v = 100*v + 10*second + current
		}
		if failed {
			v = 9
		}
		fmt.Fprintln(&want, 100*v+10+current)
	}
	checkProfiles(t, dir, want.String())
}

func TestRecoveryPointer(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"original mutation", `func main(){p:=new(int);defer func(){if *p==1{println("ok")}}();defer func(x *int){recover();*x++}(p);panic(1)}`},
		{"parameter", `func run(p *int){defer func(saved *int){if recover()!=nil{*saved=7}}(p);panic(2)}
func main(){p:=new(int);run(p);if *p==7{println("ok")}}`},
		{"shared", `func main(){p:=new(3);defer func(a,b *int){if recover()!=nil && *a+*b==6{println("ok")}}(p,p);panic(1)}`},
		{"parallel", `func main(){p:=new(3);q:=new(7);defer func(a,b *int){if recover()!=nil{*a,*b=*b,*a;if *a==7 && *b==3{println("ok")}}}(p,q);panic(1)}`},
		{"ordinary", `func main(){p:=new(3);defer func(a *int){if recover()==nil && *a==3{println("ok")}}(p)}`},
		{"worker", `func run()(v int){
    p:=new(41)
    defer func(x *int){if recover()!=nil{v=*x+1}}(p)
    panic(1)
}
func worker(c chan int){v:=run();c<-v}
func main(){c:=make(chan int);go worker(c);if <-c==42{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecoveryPointerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", "p:=new(int);defer func(a,b *int){recover();*a=*b}(p,p)"},
		{"two writes", "p:=new(int);defer func(a,b *int){recover();*a,*b=3,4}(p,p)"},
		{"nil", "defer func(a *int){recover();*a++}(nil)"},
		{"uninitialized", "var p *int;defer func(a *int){recover();*a++}(p)"},
		{"new", "defer func(a *int){recover();*a++}(new(int))"},
		{"call", "defer func(a *int){recover();*a++}(fresh())"},
		{"address", "var i int;defer func(a *int){recover();*a++}(&i)"},
		{"short lifetime", "defer func(){recover()}();if true{p:=fresh();defer func(a *int){recover();*a++}(p)}"},
		{"loop", "p:=fresh();for range 2{defer func(a *int){recover();*a++}(p)}"},
		{"escape", "p:=fresh();defer func(a *int){recover();go use(a)}(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func fresh()*int{return new(int)}
func use(p *int){println(*p)}
func main(){`+tc.body+`;panic(1)}`)
			rejectProfiles(t, dir)
		})
	}
}

// A slice argument retains the original header and the underlying data.
// Map entries remain mutable after copying the handle at registration.
func TestRecoveryContainers(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"slice", `func main(){
 b:=make([]byte,2,4)
 defer func(a []byte){if recover()!=nil && len(a)==2 && cap(a)==4 && a[0]==7{println("ok")}}(b)
 b[0]=7
 b=b[:1]
 panic(2)
}`},
		{"map", `func main(){
 m:=make(map[int]int)
 m[1]=2
 defer func(a map[int]int){if recover()!=nil && a[1]==42{println("ok")}}(m)
 m[1]=42
 panic(1)
}`},
		{"mixed", `func value()(result int){
 b:=[]int{1,2}
 m:=make(map[int]int)
 p:=new(20)
 defer func(a []int,table map[int]int,saved *int){
    if recover()!=nil && len(a)==2{result=*saved+a[0]+table[a[1]]}
 }(b,m,p)
 m[2]=21
 panic(1)
}
func main(){if value()==42{println("ok")}}`},
		{"forward", `func update(b []int,m map[int]int){
    defer func(a []int,table map[int]int){if recover()!=nil && len(a)>0{a[0]++;table[1]=a[0]}}(b,m)
    panic(1)
}
func main(){a:=[]int{41};m:=make(map[int]int);update(a,m);if a[0]==42 && m[1]==42{println("ok")}}`},
		{"conditional", `func calc(b []byte,use bool)(n int){
    defer func(){if recover()!=nil{n=2}}()
    if use{defer func(a []byte){if recover()!=nil && len(a)>0{n=int(a[0])}}(b)}
    panic(1)
}
func main(){a:=[]byte{40};if calc(a,true)+calc(a,false)==42{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecoveryContainerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", "a:=[]int{1};defer func(x,y []int){recover();if len(x)>0 && len(y)>0{x[0]=y[0]}}(a,a)"},
		{"header growth", "a:=[]int{1};defer func(x []int){recover();println(len(x))}(a);for range a{a=append(a,4)}"},
		{"subslice", "a:=[]int{1};defer func(x []int){recover()}(a[:])"},
		{"temporary", "defer func(x []int){recover()}([]int{1})"},
		{"map overlap", "m:=make(map[int]int);defer func(a,b map[int]int){recover();a[1]=b[1]}(m,m)"},
		{"map scope", "defer func(){recover()}();{m:=make(map[int]int);if len(m)==0{defer func(a map[int]int){recover()}(m)}}"},
		{"map literal", "defer func(a map[int]int){recover()}(make(map[int]int))"},
		{"slice scope", "defer func(){recover()}();{a:=make([]int,1);if len(a)>0{defer func(x []int){recover()}(a)}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+";panic(1)}")
			rejectProfiles(t, dir)
		})
	}
}
