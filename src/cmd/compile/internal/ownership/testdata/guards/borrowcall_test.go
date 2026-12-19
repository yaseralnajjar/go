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

// Each reader needs both the original name and a copy. Test the
// writer before and after the reader in source order. Both arms are
// executed, including in a loop with one fresh binding per iteration.
func TestBorrowCalls(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
type pair struct{a,b int}
func load(p *int)int{return *p}
func sum(p,q *int)int{return *p+*q}
func change(p *int){*p+=7}
func relay(p *int){change(p)}
func scale[T ~int](p *T){*p*=3}
`)
	main.WriteString("func main(){\n")
	var cases []string
	for _, binding := range []struct{ init, bind, value string }{
		{"x:=13;p:=&x", "q:=p;r:=q", "x"},
		{"var x pair;x.b=13;p:=&x.b", "q:=p;r:=q", "x.b"},
		{"var x [2]int;x[1]=13;p:=&x[1]", "q:=p;r:=q", "x[1]"},
		{"var x pair;x.b=13;p:=&x", "q:=&p.b;r:=q", "x.b"},
		{"var x [2]int;x[1]=13;p:=&x", "q:=&p[1];r:=q", "x[1]"},
		{"p:=new(13)", "r:=p", "*p"},
		{"p:=new(13)", "q:=p;r:=q", "*p"},
		{"p:=new(13)", "q:=p;u:=q;r:=u", "*p"},
		{"p:=new(pair);p.b=13", "q:=p;r:=&q.b", "p.b"},
		{"p:=new([2]int);p[1]=13", "q:=p;r:=&q[1]", "p[1]"},
	} {
		for _, read := range []string{"*r", "load(r)", "sum(r,r)"} {
			both := binding.value + "+" + read
			for _, writer := range []string{"change(r)", "relay(r)", "scale(r)"} {
				for _, form := range []string{
					"%[1]s;if flag{return %[2]s};%[3]s;return %[4]s",
					"%[1]s;if !flag{%[3]s;return %[4]s};return %[2]s",
					"%[1]s;n:=0;if flag{n=%[2]s}else{%[3]s;n=*r};return n+%[4]s",
					"%[1]s;switch{case flag:return %[2]s;default:%[3]s};return %[4]s",
					"n:=0;for range 4{%[1]s;if flag{n+=%[2]s}else{%[3]s};flag=!flag};return n+%[4]s",
				} {
					id := len(cases)
					body := binding.init + ";" + fmt.Sprintf(form, binding.bind, both, writer, binding.value)
					cases = append(cases, body)
					fmt.Fprintf(&src, "//go:noinline\nfunc f%d(flag bool)int{%s}\n", id, body)
					fmt.Fprintf(&main, "println(f%d(true),f%d(false))\n", id, id)
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// The last direct use of a name can precede the last use of a pointer
// derived from it. Vary which copy stays live and which call reads it.
// Write through the original name once both reads have finished.
func TestSiblingCalls(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
type pair struct{left,right int}
func load(p *int)int{return *p}
func relay(p *int)int{return load(p)}
func sum(p,q *int)int{return *p+*q}
func generic[T ~int](p *T)T{return *p}
`)
	main.WriteString("func main(){\n")
	var cases []string
	for _, root := range []string{
		"p:=new(n)",
		"x:=new(n);p:=x",
		"x:=new(pair);x.left=n;p:=&x.left",
		"x:=new([2]int);x[1]=n;p:=&x[1]",
		"x:=make([]int,2);x[1]=n;p:=&x[1]",
	} {
		for _, bind := range []string{
			"a,b:=p,p",
			"a:=p;b:=p",
			"q:=p;a:=q;b:=p",
			"a:=p;q:=p;b:=q",
			"q:=p;a,b:=q,q",
		} {
			for _, read := range []string{
				"load(a)+*b",
				"sum(b,a)",
				"generic(a)+relay(b)",
				"sum(b,b)+generic(a)",
			} {
				id := len(cases)
				body := root + ";" + bind + ";v:=" + read + ";*p=n+5;return v*100+*p"
				cases = append(cases, body)
				fmt.Fprintf(&src, "//go:noinline\nfunc f%d(n int)int{%s}\n", id, body)
				fmt.Fprintf(&main, "println(f%[1]d(-7),f%[1]d(0),f%[1]d(21))\n", id)
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
