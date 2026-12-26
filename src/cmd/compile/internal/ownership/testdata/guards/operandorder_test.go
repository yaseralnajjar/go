// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package guards

import (
	"fmt"
	"strings"
	"testing"
)

// Compare observable calls, the result left after a failed assignment,
// and both outcomes of short-circuit expressions with ordinary Go.
func TestOperandOrder(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func step(p *int,k int)int{*p+=k;print("s",*p,"/");return *p}
func fail(p *int,k int)int{*p+=k;print("f",*p,"/");if *p==1{panic(1)};return *p}
`)
	main.WriteString("func main(){\n")
	var cases []string
	add := func(body string) {
		id := len(cases)
		fmt.Fprintf(&src, `func f%d(n int)(x int){
 x=13
 defer func(){if recover()!=nil{print("panic/")}}()
 p:=new(n)
 _=*p
 a:=[3]int{7,0,9}
 _=a
 %s
}
`, id, body)
		for _, n := range []int{-3, -2, -1, 0, 1, 2, 3, 65} {
			fmt.Fprintf(&main, "println(f%d(%d))\n", id, n)
			cases = append(cases, fmt.Sprintf("%s, n=%d", body, n))
		}
	}
	for _, expr := range []string{"42/ *p", "42%step(p,1)", "42/(42/n)", "42/a[n]", "a[42/n]", "a[*p]", "a[step(p,1)]", "42/step(p,1)", "42/fail(p,1)", "a[fail(p,1)]", "1<<step(p,1)", "8>> *p", "step(p,1)/n", "42/(n+step(&n,1))", "a[step(p,1)]/fail(p,2)"} {
		for _, format := range []string{
			"return %s",
			"return *p+%s+step(p,2)",
			"x+=%s;return",
			"x,n=step(p,2),%s;return x+n",
			"x,n=%s,step(&n,1);return x+n",
			"if n>=0&&%s>0{return 2};return 1",
			"if %s>0||n<0&&step(p,2)>0{return 2};return 1",
			"b:=!(n<0||(%s>0&&step(p,2)>0));if b{return *p};return 3",
		} {
			add(fmt.Sprintf(format, expr))
		}
	}
	for _, op := range []string{"/=", "%=", "<<=", ">>="} {
		for _, expr := range []string{"step(p,1)", "*p", "a[n]", "step(&x,n)", "fail(p,1)", "step(p,1)+step(p,2)"} {
			add("x" + op + expr + ";return")
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
