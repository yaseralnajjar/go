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

// Observe the original owners after the last use of both aliases.
// Rotate a scalar among the bindings and reverse the two addresses.
// Encoding both final values separately makes a swapped store visible.
func TestBorrowDecls(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\nfunc update(p,q *int,v int){*p+=v;*q*=3}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, pair := range []struct{ init, first, second, result string }{
		{"x:=new(10);y:=new(20)", "x", "y", "*x*100+*y"},
		{"x:=10;y:=20", "&x", "&y", "x*100+y"},
		{"var x [4]int;i,j:=n&1,2+(n&1);x[i]=10;x[j]=20", "&x[i]", "&x[j]", "x[i]*100+x[j]"},
		{"x:=new(10);y:=20", "x", "&y", "*x*100+y"},
	} {
		for _, order := range [][2]string{{pair.first, pair.second}, {pair.second, pair.first}} {
			for _, decl := range []string{"p,q,v:=%s,%s,n", "p,v,q:=%s,n,%s", "v,p,q:=n,%s,%s"} {
				for _, use := range []string{"update(p,q,v)", "*p,*q=*q+v,*p", "if v&1==0{*p+=v}else{*q+=v}"} {
					body := pair.init + ";" + fmt.Sprintf(decl, order[0], order[1]) + ";" + use + ";return " + pair.result
					id := len(cases)
					cases = append(cases, body)
					fmt.Fprintf(&src, "//go:noinline\nfunc f%d(n int)int{%s}\n", id, body)
					fmt.Fprintf(&main, "println(f%[1]d(-1),f%[1]d(0),f%[1]d(1),f%[1]d(2))\n", id)
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
