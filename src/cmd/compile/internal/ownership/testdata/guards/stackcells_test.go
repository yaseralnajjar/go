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

// Write both arguments. Distinct fields remain disjoint when the
// indices coincide. The saved pointer must retain its original address
// even if the caller changes the index before selecting the other field.
func TestStackCells(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
type row struct{pad byte; a,b int; tail uint16}
type table struct{head int; rows [2]row}
func update(p,q *int){*p+=5;*q*=3}
func generic[T ~int](p,q *T){*p+=7;*q*=2}
`)
	main.WriteString("func main(){\n")
	var cases []string
	for _, fields := range [][2]string{{"a", "b"}, {"b", "a"}} {
		for _, first := range []string{"p:=&x.rows[i].%s", "r:=&x.rows[i];p:=&r.%s", "v:=&x.rows[i].%s;p:=v"} {
			for _, change := range []string{"i=j", "i=1-i", "i,j=j,i", "if j==1{i=0}"} {
				for _, second := range []string{"q:=&x.rows[i].%s", "s:=&x.rows[i];q:=&s.%s", "w:=&x.rows[i].%s;q:=w"} {
					for _, call := range []string{"update(p,q)", "generic(q,p)"} {
						body := fmt.Sprintf("var x table;x.rows[0].a=1;x.rows[0].b=2;x.rows[1].a=3;x.rows[1].b=4;i,j:=n&1,(n>>1)&1;"+first+";"+change+";"+second+";"+call+";return j*100000000+x.rows[0].a*1000000+x.rows[0].b*10000+x.rows[1].a*100+x.rows[1].b", fields[0], fields[1])
						id := len(cases)
						cases = append(cases, body)
						fmt.Fprintf(&src, "//go:noinline\nfunc f%d(n int)int{%s}\n", id, body)
						fmt.Fprintf(&main, "println(f%[1]d(0),f%[1]d(1),f%[1]d(2),f%[1]d(3))\n", id)
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
