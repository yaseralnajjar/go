// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const checkedGenericFactory = `package main
type count int
//go:noinline
func cell[T ~int|~int64|~uint8](v T) *T {
	p:=new(v)
	if v==0{panic(1)}
	return p
}
`

// The concrete wrapper for a direct shape call is unreachable. The
// handler need only dominate the call in the enclosing non-generic
// frame. A successful owner is distinct from the nil failure result.
func TestGenericUnwind(t *testing.T) {
	for _, tc := range []struct{ name, defs, ok string }{
		{"replace after move", `func use(n int)(r int){
			defer func(){if recover()!=nil{r=-1}}()
			p:=cell(1)
			q:=p
			p=cell(n)
			return *p+*q
		}`, "use(41)==42 && use(0)==-1"},
		{"no result", `func require[T ~int](v T){if v==0{panic(1)}}
		func use(n int)(r int){
			defer func(){if recover()!=nil{r=-1}}()
			require(n)
			return n
		}`, "use(42)==42 && use(0)==-1"},
		{"multiple results", `func split[T ~int](v T)(T,T){if v==0{panic(1)};return v/10,v%10}
		func use(n int)(r int){
			defer func(){if recover()!=nil{r=-1}}()
			a,b:=split(n)
			return a*10+b
		}`, "use(42)==42 && use(0)==-1"},
		{"nested dictionary", `func increment[T ~int](v T)*T{
			p:=cell(v)
			*p++
			return p
		}
		func use(n count)(r count){
			defer func(){if recover()!=nil{r=-1}}()
			p:=increment(n)
			return *p
		}`, "use(41)==42 && use(0)==-1"},
		{"mixed tuple", `type small uint8
		func split[A ~int,B ~uint8](v A,w B)(A,bool,B){
			if v==0{panic(1)}
			return v+1,true,w+1
		}
		func use(n count)(r count){
			defer func(){if recover()!=nil{r=-1}}()
			a,ok,b:=split(n,small(1))
			if !ok{return 0}
			return a+count(b)
		}`, "use(39)==42 && use(0)==-1"},
		{"uncommitted", `func split[T ~int](v T)(T,T){
			if v==0{panic(1)}
			return v,v+1
		}
		func use(n count)(a,b count){
			a,b=12,34
			defer func(){recover()}()
			a,b=split(n)
			return
		}
		func check()bool{
			a,b:=use(41)
			c,d:=use(0)
			return a==41 && b==42 && c==12 && d==34
		}`, "check()"},
		{"forward tuple", `func split[T ~int](v T)(T,T){if v==0{panic(1)};return v,v+1}
		func use(n count)(a,b count){
			defer func(){if recover()!=nil{a=-1;b=-2}}()
			return split(n)
		}
		func check()bool{
			a,b:=use(41)
			c,d:=use(0)
			return a==41 && b==42 && c== -1 && d== -2
		}`, "check()"},
		{"discard tuple", `func split[T ~int](v T)(T,T){if v==0{panic(1)};return v,v+1}
		func use(n count)(r count){
			defer func(){if recover()!=nil{r=-1}}()
			split(n)
			return 42
		}`, "use(8)==42 && use(0)==-1"},
		{"indexed", `func value[T ~int](v T,i int)*T{
			a:=[2]T{v,2}
			return new(a[i])
		}
		func use(i int)(r int){
			defer func(){if recover()!=nil{r=-1}}()
			p:=value(42,i)
			return *p
		}`, "use(0)==42 && use(1)==2 && use(-1)==-1 && use(2)==-1"},
		{"named", `func use(v count)(r count){
			defer func(){if recover()!=nil{r=13}}()
			p:=cell(v)
			return *p
		}`, "use(42)==42 && use(0)==13"},
		{"two widths", `func use(x uint8,y int64)(r int64){
			defer func(){if recover()!=nil{r=-1}}()
			a,b:=cell(x),cell(y)
			return int64(*a)+*b
		}`, "use(40,2)==42 && use(0,42)==-1 && use(42,0)==-1"},
		{"caller", `func checked[T ~int](n T)T{
			if n<0{panic(1)}
			return n
		}
		func step(v count)count{return checked(v)+1}
		func use(v count)(r count){
			defer func(){if recover()!=nil{r=0}}()
			return step(v)
		}`, "use(41)==42 && use(-1)==0"},
		{"implicit", `func div[T ~int](n T)T{return 84/n}
		func use(n count)(r count){
			defer func(){if recover()!=nil{r=-1}}()
			return div(n)
		}`, "use(2)==42 && use(0)==-1"},
		{"parallel", `func use(x,y int)(r int){
			defer func(){if recover()!=nil{r=-1}}()
			a,b:=cell(4),cell(5)
			a,b=cell(x),cell(y)
			return *a+*b
		}`, "use(40,2)==42 && use(0,2)==-1 && use(40,0)==-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", checkedGenericFactory+tc.defs+"\nfunc main(){if "+tc.ok+"{println(\"ok\")}}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestGenericUnwindReject(t *testing.T) {
	const protected = `
func checked(n int){
	defer func(){recover()}()
	p:=cell(n)
	println(*p)
}
`
	for _, tc := range []struct{ name, decl, body string }{
		{"discarded result", `func split[T ~int](v T)(T,T){panic(1)}`, "f:=split[int];_,_=f(0)"},
		{"indirect no result", `func check[T ~int](v T){panic(1)}`, "f:=check[int];f(0)"},
		{"unprotected", "", "p:=cell(0);println(*p)"},
		{"escaped", "", "f:=cell[int];p:=f(0);println(*p)"},
		{"defer", "", "defer cell(0)"},
		{"earlier call", "", "p:=cell(0);defer func(){recover()}();println(*p)"},
		{"goroutine", "", "go cell(0)"},
		{"stale loan", "", "defer func(){recover()}();p:=cell(1);q:=p;p=cell(*p);println(*q,*p)"},
		{"nil success", `func bad[T ~int](n T)*T{if n==1{panic(1)};return nil}`, "defer func(){recover()}();p:=bad(0);println(*p)"},
		{"stack", `func bad[T ~int](n T)*T{if n==1{panic(1)};return &n}`, "defer func(){recover()}();p:=bad(0);println(*p)"},
		{"alias", `func bad[T ~int](p *T)*T{if *p==0{panic(1)};return p}`, "defer func(){recover()}();p:=cell(1);q:=bad(p);println(*p,*q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", checkedGenericFactory+protected+tc.decl+"\nfunc main(){checked(1);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
