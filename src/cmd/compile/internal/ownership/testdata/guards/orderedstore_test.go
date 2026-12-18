// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package guards

import (
	"fmt"
	"strings"
	"testing"
)

// Observe the exact prefix of writes across a recovered bounds or
// arithmetic fault. Distinct digits also reveal repeated or skipped calls.
func TestOrderedStore(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func step(p *int,k int)int{*p+=k;print("s",*p,"/");return *p}
func fail(p *int,k int)int{*p+=k;print("f",*p,"/");if *p==1{panic(1)};return *p}
`)
	main.WriteString("func main(){\n")
	var cases []string
	add := func(body string) {
		id := len(cases)
		fmt.Fprintf(&src, `func f%d(a []int,i int)(x int){
 x=19
 defer func(){if recover()!=nil{print("panic/")}}()
 %s
 return x
}
func run%d(i int){
 a:=[]int{7,9,11}
 x:=f%d(a,i)
 println(x,a[0],a[1],a[2])
}
`, id, body, id, id)
		for _, i := range []int{-3, -2, -1, 0, 1, 2, 3, 65} {
			fmt.Fprintf(&main, "run%d(%d)\n", id, i)
			cases = append(cases, fmt.Sprintf("%s, i=%d", body, i))
		}
	}
	for _, index := range []string{"i", "step(&i,1)", "fail(&i,1)", "1/i"} {
		dst := "a[" + index + "]"
		add(dst + "++")
		for _, op := range []string{"=", "+=", "*=", "/=", "%=", "<<=", ">>="} {
			for _, rhs := range []string{"i-1", "step(&i,1)", "fail(&i,2)", "42/step(&i,1)", "a[step(&i,1)]"} {
				add(dst + op + rhs)
			}
		}
	}
	for _, dst := range []string{"a[i]", "a[step(&i,1)]", "a[fail(&i,2)]"} {
		for _, other := range []string{"a[0]", "a[i]", "i", "x", "_"} {
			add(dst + "," + other + "=step(&i,1),i")
			add(other + "," + dst + "=i+1,fail(&i,1)")
		}
	}
	for _, body := range []string{
		"a[0],a[i]=5,6",
		"a[i],a[0]=a[0],a[i]",
		"a[0],a[1]=1,a[i]",
		"a[i],a[i]=a[2],a[1]",
		"a[step(&i,1)],a[i]=a[i],a[0]",
		"a[i],a[step(&i,1)]=a[fail(&i,1)],a[0]",
		"a[0],a[i],a[2]=i,a[0],a[i]",
		"i,a[i],x=2,i,step(&i,1)",
		"a[0],a[i],a[i]=1,2,3",
		"x,a[i],a[i]=a[0],1,2",
	} {
		add(body)
	}
	// Reads through a slice, writes to a named result with a defer,
	// and writes to the index variable need different snapshots.
	for _, dst := range []string{"a[0],x", "a[0],a[1]", "x,a[1]", "i,a[1]", "_,a[1]", "a[0],a[1],x"} {
		values := "=5,"
		if strings.Count(dst, ",") == 2 {
			values = "=5,7,"
		}
		for _, rhs := range []string{
			"42/i", "a[i-1]", "42%(-i)", "1<<(i-1)", "a[i-1]+3", "a[42/i]",
			"42/step(&i,1)", "42/(step(&i,1)-1)", "step(&i,1)/i", "a[step(&i,1)]/i", "42/a[i]",
		} {
			add(dst + values + rhs)
		}
	}
	for _, index := range []string{"1/i", "a[i]", "a[step(&i,1)]", "a[i]-7", "i<<(i-1)"} {
		for _, first := range []string{"a[0]", "x", "i", "_"} {
			add(first + ",a[" + index + "]=1,2")
			add(first + ",a[" + index + "]=1,42/step(&i,1)")
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
