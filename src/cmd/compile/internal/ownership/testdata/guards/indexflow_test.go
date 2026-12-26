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

// Distinguish the selected element from the element named by the
// current index. Exercise both sides of each branch with equal and
// distinct initial indices.
func TestArrayIndexFlow(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\ntype row struct{a,b int}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, binding := range []struct{ init, bind, cells string }{
		{"x:=[2]int{3,5}", "p:=&x[i]", "x[0]*100+x[1]"},
		{"x:=[2]int{3,5}", "q:=&x[i];p:=q", "x[0]*100+x[1]"},
		{"x:=[2]int{3,5}", "k:=1-i;p:=&x[k]", "x[1-i]*100+x[i]"},
		{"var x [2]row;x[0].b=3;x[1].b=5", "q:=&x[i];p:=&q.b", "x[0].b*100+x[1].b"},
	} {
		for _, before := range []string{"i=n&1", "if flag{i=j}", "i,j=j,i", "i=1-i"} {
			for _, change := range []string{"i=0", "i=1", "i=1-i", "i,j=j,i", "if flag{i=j}else{i=1-i}"} {
				for _, form := range []string{
					"%[1]s;%[2]s;%[3]s;*p+=7",
					"%[1]s;%[2]s;*p+=2;%[3]s;*p+=5",
					"for range 3{%[1]s;%[2]s;%[3]s;*p+=7;flag=!flag}",
				} {
					id := len(cases)
					body := binding.init + ";i,j:=n&1,(n>>1)&1;" + fmt.Sprintf(form, before, binding.bind, change) + ";return (" + binding.cells + ")*4+2*i+j"
					cases = append(cases, body)
					fmt.Fprintf(&src, "//go:noinline\nfunc f%d(n int,flag bool)int{%s}\n", id, body)
					fmt.Fprintf(&main, "for n:=0;n<4;n++{print(f%d(n,false),\" \",f%d(n,true),\" \")};println()\n", id, id)
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
