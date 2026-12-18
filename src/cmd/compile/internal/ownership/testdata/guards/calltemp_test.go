// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && amd64

package guards

import (
	"fmt"
	"strings"
	"testing"
)

// Calls in a temporary's initializer must stay in source order. Each
// argument updates the same counter, but its result has private storage.
// Observe both the order and the final counter on each control path.
func TestCallTemps(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
type pair struct{ a,b int }
func tick(p *int)int{*p++;return *p}
func take(a,b *int)int{*a+=7;return *a*100+*b}
func sum(p *pair)int{return p.a*10+p.b}
func first(a *[2]int)int{return a[0]}
func get[T ~int](p *T)T{return *p}
`)
	main.WriteString("func main(){\n")
	var cases []string
	args := []string{
		"new(int)",
		"new(tick(p))",
		"new(get(new(tick(p))))",
		"new(sum(&pair{b:tick(p),a:tick(p)}))",
		"new(first(new([2]int{1:tick(p),0:tick(p)})))",
	}
	for _, a := range args {
		for _, b := range args {
			for _, form := range []string{
				"v=%s",
				"if n>0{v=%s}",
				"if n<0||%s>100{v=*p}",
				"for range 3{v+=%s}",
			} {
				id := len(cases)
				body := "p:=new(n);v:=0;" + fmt.Sprintf(form, "take("+a+","+b+")") + ";return 100*v+*p"
				cases = append(cases, body)
				fmt.Fprintf(&src, "//go:noinline\nfunc f%d(n int)int{%s}\n", id, body)
				fmt.Fprintf(&main, "println(f%[1]d(-3),f%[1]d(0),f%[1]d(4))\n", id)
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// Print the side effects as well as the result. A panic must stop at
// exactly the same argument in ordinary and ownership builds.
func TestCallTempOrder(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func step(p *int, digit, fail int)int{
 *p = *p*10+digit
 print(*p,"/")
 if digit==fail{panic(1)}
 return *p
}
func pair(a,b *int)int{return *a*10000+*b}
func mix(a int,b *int)int{return a*10000+*b}
func reverse(a *int,b int)int{return *a*10000+b}
func first(a *bool,b *int)int{if *a{return *b};return -*b}
func last(a *int,b *bool)int{if *b{return *a};return -*a}
`)
	main.WriteString("func main(){\n")
	var cases []string
	add := func(expr string) {
		id := len(cases)
		fmt.Fprintf(&src, `func f%d(n int){
 defer func(){if recover()!=nil{println("panic")}}()
 p:=new(1)
 x:=%s
 println(x,*p)
}
`, id, expr)
		for n := range 5 {
			fmt.Fprintf(&main, "f%d(%d)\n", id, n)
			cases = append(cases, fmt.Sprintf("%s, n=%d", expr, n))
		}
	}
	first := []string{
		"new(int)",
		"new(*p)",
		"new(step(p,1,n))",
		"new(step(p,1,n)+step(p,2,n))",
		"new(pair(new(step(p,1,n)),new(step(p,2,n))))",
	}
	last := []string{
		"new(*p)",
		"new(step(p,3,n))",
		"new(step(p,3,n)+1)",
		"new(pair(new(step(p,3,n)),new(step(p,4,n))))",
	}
	for _, a := range first {
		for _, b := range last {
			add("pair(" + a + "," + b + ")")
		}
		for _, b := range []string{"step(p,4,n)", "*p+step(p,4,n)", "step(p,3,n)+step(p,4,n)"} {
			add("reverse(" + a + "," + b + ")")
		}
	}
	for _, b := range last {
		for _, a := range []string{"*p", "step(p,1,n)", "*p+step(p,1,n)", "step(p,1,n)+step(p,2,n)"} {
			add("mix(" + a + "," + b + ")")
		}
	}
	// Short circuiting in a fresh argument must finish before
	// evaluating the next initializer.
	for _, test := range []string{
		"n!=0&&42/n>0", "n==0||step(p,1,n)>0", "n!=2&&step(p,2,n)>0",
		"step(p,1,n)>0&&step(p,2,n)>0", "n>0&&42/(n-1)>0",
		"n==1||*p==1&&step(p,2,n)>0", "step(p,1,n)>0||step(p,2,n)>0",
	} {
		for _, value := range []string{"*p", "step(p,3,n)", "42/n"} {
			add("first(new(" + test + "),new(" + value + "))")
			add("last(new(" + value + "),new(" + test + "))")
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// The initializer in new(step(p,1)) runs before an ordinary division,
// even if the division is the first argument. A division inside another
// new must run at its own initializer instead. Include the side effects
// and the call itself in each trace so a skipped call is observable.
func TestCallArgumentFaults(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func step(p *int,d int)int{
 *p+=d
 print("step",*p,"/")
 return *p
}
func mix(v int,p *int)int{print("call/");return v*100+*p}
func rev(p *int,v int)int{print("call/");return v*100+*p}
func sum(v,w int)int{print("call/");return v*100+w}
`)
	main.WriteString("func main(){\n")
	var cases []string
	add := func(expr string) {
		id := len(cases)
		fmt.Fprintf(&src, `func f%d(n int){
 defer func(){if recover()!=nil{println("recover")}}()
 p:=new(n)
 a:=[3]int{3,5,7}
 _=a
 v:=%s
 println(v,*p,n)
}
`, id, expr)
		for _, n := range []int{-2, -1, 0, 1, 2, 3, 65} {
			fmt.Fprintf(&main, "f%d(%d)\n", id, n)
			cases = append(cases, fmt.Sprintf("%s, n=%d", expr, n))
		}
	}
	for _, value := range []string{
		"60/n", "60/ *p", "60% *p", "1<<n", "32>> *p",
		"a[n]", "a[*p]", "a[n]+step(p,2)",
		"step(p,2)+60/n", "60/step(p,2)", "60/(step(p,2)+*p)",
		"60/(12/n)", "60/a[n]", "a[step(p,2)]",
	} {
		for _, arg := range []string{"new(step(p,1))", "new(step(&n,1))", "new(*p)"} {
			add("mix(" + value + "," + arg + ")")
			add("rev(" + arg + "," + value + ")")
		}
		add("sum(" + value + ",step(p,1))")
		add("rev(new(" + value + "),step(p,1))")
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
