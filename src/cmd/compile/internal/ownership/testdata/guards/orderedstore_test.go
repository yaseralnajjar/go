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

// A defer that only reads i can capture a copy. A later assignment or
// address use makes the variable shared, which can move a check ahead
// of the first store. Lifting the handler must preserve that distinction.
func TestStoreCaptureOrder(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func touch(p *int){ *p+=0 }
`)
	main.WriteString("func main(){\n")
	var cases []string
	id := 0
	for _, tc := range []struct{ before, handler, after, tail string }{
		{},
		{before: "i=0"},
		{after: "i=0"},
		{tail: "i++"},
		{before: "touch(&i)"},
		{handler: "i++"},
		{before: "defer func(){ print(i,\"/\") }()"},
	} {
		for _, body := range []string{"a[0],x=5,42/i", "a[0],a[1/i]=5,1", "a[0],a[1]=5,42/i", "a[0],x=5,a[i]", "x,a[1]=5,42/i"} {
			fmt.Fprintf(&src, `func f%d(a []int,i int)(x int){
 x=19
 %s
 defer func(){if recover()!=nil{%s;print("panic/",i,"/")}}()
 %s
 %s
 %s
 return x
}
func run%d(i int){
 a:=[]int{7,9}
 x:=f%d(a,i)
 println(x,a[0],a[1])
}
`, id, tc.before, tc.handler, tc.after, body, tc.tail, id, id)
			for _, i := range []int{-1, 0, 1, 2} {
				fmt.Fprintf(&main, "run%d(%d)\n", id, i)
				cases = append(cases, fmt.Sprintf("%+v %s, i=%d", tc, body, i))
			}
			id++
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// A defer may observe a named assignment before a later, independent
// arithmetic check. A read that aliases that first write is saved before
// either store. The same distinction applies to a redeclaration.
func TestNamedStoreOrder(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func step(p *int)int{ *p++;print("step/",*p,"/");return *p }
func fail(i int)int{ print("call/");if i==0{panic(1)};return i }
`)
	main.WriteString("func main(){\n")
	var cases []string
	id := 0
	add := func(body string) {
		fmt.Fprintf(&src, `func run%d(i int){
 x,y,z:=7,11,13
 a:=[3]int{4,5,6}
 _=a
 defer func(){if recover()!=nil{print("panic/")};println(x,y,z)}()
 %s
}
`, id, body)
		for _, i := range []int{-7, -2, -1, 0, 1, 2, 3, 65} {
			fmt.Fprintf(&main, "run%d(%d)\n", id, i)
			cases = append(cases, fmt.Sprintf("%s, i=%d", body, i))
		}
		id++
	}
	for _, expr := range []string{
		"42/i", "1<<i", "1%i", "42/(i/2)", "42/(i+x)", "x/i", "a[i]",
		"42/step(&i)", "step(&i)/i", "42/a[i]", "42/(step(&x)+i)",
		"fail(i)", "42/fail(i)", "42/i+fail(i)", "a[step(&i)]",
	} {
		add("x,y=5," + expr)
		add("x,x=5," + expr)
		add("x,_=5," + expr)
		add("x,y,z=5," + expr + ",x+y")
		add("x,b:=5," + expr + ";z=b")
		add("x,b,c:=5,6," + expr + ";z=b+c")
		add("x,b,y:=5," + expr + ",x;z=b")
	}
	// A different kind of value in the same assignment must not
	// cause all guards to run before the first write.
	for _, value := range []string{"a", `"ok"`, "1.0/float64(i)"} {
		add("x,y,b:=5,42/i," + value + ";_=b")
		add("x,y,_=5,42/i," + value)
	}
	for _, expr := range []string{"42/i", "x/i", "42/step(&i)", "a[i]", "1<<i"} {
		as := "x,y=5," + expr
		add("if " + as + ";x==5{z++}")
		add("switch " + as + ";x{case 5:z++}")
		add("for " + as + ";x==5;{z++;break}")
		add("for j:=0;j==0;" + as + "{j++;continue}")
		add("for j:=0;j==0;" + as + "{j++;break}")
	}
	for _, body := range []string{
		"x,y,a=5,42/i,a",
		"u:=0.0;x,y,u=5,42/i,1.0/float64(i);_=u",
		"x,y,z=5,42/i,int(1.0/float64(i))",
		"ptrs:=[]*int{new(4),new(6)};x,y,z=5,42/i,*ptrs[0]",
		"ptrs:=[]*int{new(4),new(6)};x,y,z=5,42/i,*ptrs[1]",
		"if x,y,z=5,42/i,x;x==5{z++}",
		"x,i=5,42/i", "i,y=0,42/i", "x,y=step(&i),42/i",
		"x,y,z=5,6,42/i", "x,b,c:=5,42/i,step(&x);z=b+c",
		"x,b,c:=5,step(&x),42/i;z=b+c", "x,b,c:=5,42/i,fail(i);z=b+c",
		"x,b,c:=5,42/i,a[step(&i)];z=b+c", "x,b,y:=5,42/i,42/(x+i);z=b",
	} {
		add(body)
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
