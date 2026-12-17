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
