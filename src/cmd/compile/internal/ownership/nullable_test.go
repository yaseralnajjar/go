// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestNullableSlot(t *testing.T) {
	const handler = `defer func(){if recover()!=nil{println("caught")}}();`
	for _, tc := range []struct{ name, body, want string }{
		{"read", handler + "println(*p)", "1\ncaught\n-1\n"},
		{"store", handler + "*p=42;println(*p)", "42\ncaught\n42\n"},
		{"update", handler + "*p+=1;println(*p)", "2\ncaught\n0\n"},
		{"divide", handler + "*p/=n;println(*p)", "1\ncaught\n1\n"},
		{"shift", handler + "*p<<=n;println(*p)", "2\ncaught\ncaught\n"},
		{"divisor", handler + "println(42/ *p)", "42\ncaught\n-42\n"},
		{"argument", handler + "println(*p,step(&n))", "step/1 2\nstep/caught\nstep/-1 0\n"},
		{"logical", handler + "if n!=-1&&*p==1{println(42)}", "42\ncaught\n"},
		{"short circuit", handler + "if n==0||*p==1{println(1)}", "1\n1\n"},
		{"else", `if p==nil{println("nil")}else{println(*p)}`, "1\nnil\n-1\n"},
		{"negated", "if !(p==nil){println(*p)}", "1\n-1\n"},
		{"reversed", "if nil!=p{println(*p)}", "1\n-1\n"},
		{"conjunction", "if p!=nil&&*p>0{println(*p)}", "1\n"},
		{"disjunction", "if p==nil||*p<0{return};println(*p)", "1\n"},
		{"early", "if p==nil{return};println(*p)", "1\n-1\n"},
		{"checked write", "if p!=nil{*p=42;println(*p)}", "42\n42\n"},
		{"both alternatives", "if (n==1&&p!=nil)||(n!=1&&nil!=p){println(*p)}", "1\n-1\n"},
		{"switch", "switch {case p==nil:println(0);default:println(*p)}", "1\n0\n-1\n"},
		{"switch store", "switch {case p==nil:return;default:*p+=5;println(*p)}", "6\n4\n"},
		{"loop", "for i:=0;p!=nil&&i<2;i++{println(*p)}", "1\n1\n-1\n-1\n"},
		{"overwrite", "p=fresh(n+1);println(*p)", "2\n1\n0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func fresh(n int)*int{p:=new(int);*p=n;return p}
//go:noinline
func step(i *int)int{*i++;print("step/");return *i}
//go:noinline
func run(n int){
 var p *int
 if n!=0{p=fresh(n)}
 `+tc.body+`
}
func main(){run(1);run(0);run(-1)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// The implicit fault may propagate through a private helper. No
// allocation is needed to represent a slot that stays empty.
func TestNullableSlotPropagation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func read()int{var p *int;return *p}
func main(){
 defer func(){if recover()!=nil{println("caught")}}()
 println(read())
}`)
	checkProfiles(t, dir, "caught\n")
}

func TestNullableSlotReject(t *testing.T) {
	const guard = `defer func(){if recover()!=nil{println("caught")}}();`
	const moved = "expected a live owner or borrowed parameter"
	for _, tc := range []struct{ name, body, want string }{
		{"unprotected", "if n!=0{p=fresh(n)};println(*p)", "pointer binding may be nil"},
		{"wrong branch", "if n!=0{p=fresh(n)};if p==nil{println(*p)}", "pointer binding may be nil"},
		{"or", "if n!=0{p=fresh(n)};if p!=nil||*p>0{println(1)}", "pointer binding may be nil"},
		{"join", "if n!=0{p=fresh(n)};if p!=nil{println(*p)};println(*p)", "pointer binding may be nil"},
		{"partial alternatives", "if n!=0{p=fresh(n)};if n==0||p!=nil{println(*p)}", "pointer binding may be nil"},
		{"fallthrough", "if n!=0{p=fresh(n)};switch{case p==nil:fallthrough;default:println(*p)}", "pointer binding may be nil"},
		{"optional loop", "if n!=0{p=fresh(n)};for i:=0;p!=nil&&i<2;i++{};println(*p)", "pointer binding may be nil"},
		{"sibling", "if n!=0{p=fresh(n)};println(p!=nil&&*p==1,*p)", "pointer binding may be nil"},
		{"move", guard + "p=fresh(n);q:=fresh(9);q=p;println(*p,*q)", moved},
		{"conditional move", guard + "p=fresh(n);q:=fresh(9);if n>0{q=p};println(*p,*q)", moved},
		{"send", guard + "p=fresh(n);c:=make(chan *int,1);c<-p;println(*p)", moved},
		{"test after send", guard + "p=fresh(n);c:=make(chan *int,1);c<-p;if p!=nil{println(*p)}", "nil test requires"},
		{"transferred copy", guard + "p=fresh(n);q:=p;c:=make(chan *int,1);c<-q;println(*p)", moved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func fresh(n int)*int{p:=new(int);*p=n;return p}
func run(n int){
 var p *int
 `+tc.body+`
}
func main(){run(1);run(0)}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}
