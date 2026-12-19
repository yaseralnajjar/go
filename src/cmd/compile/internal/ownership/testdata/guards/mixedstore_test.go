// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package guards

import (
	"fmt"
	"strings"
	"testing"
)

// Observe the old and new generations, including between repeated
// writes. A call on either side of a guard can change its inputs.
func TestMixedStore(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func cell(n int)*int{ print("c",n,"/");return new(n) }
func step(p *int)int{ *p++;print("s",*p,"/");return *p }
func pair(x,y int)*int{ print("b",x,"/",y,"/");return new(x+y) }
func bad(i int)*int{p:=cell(21);if i==0{panic(1)};return p}
func num(i int)int{ print("n",i,"/"); if i==0{panic(2)};return i }
func show(b bool,i int){print(b,"/",i,"/")}
`)
	main.WriteString("func main(){\n")
	var cases []string
	id := 0
	add := func(body string) {
		fmt.Fprintf(&src, `func run%d(i int){
 p,q:=cell(7),cell(11)
 n:=19
 a:=[3]int{5,6,7}
 _=a
 defer func(){if recover()!=nil{print("panic/")};println(*p,*q,n)}()
 %s
}
`, id, body)
		for _, i := range []int{-2, -1, 0, 1, 2, 3, 65} {
			fmt.Fprintf(&main, "run%d(%d)\n", id, i)
			cases = append(cases, fmt.Sprintf("%s, i=%d", body, i))
		}
		id++
	}
	for _, expr := range []string{
		"*p+1", "n+1", "42/i", "a[i]", "*p/i", "*q/i", "42/step(&i)", "step(p)/i", "*p+step(p)", "num(i)+*p", "42/(i/2)", "a[42/i]", "a[step(&i)]", "42/(i+n)", "step(&n)+n", "n+42/i", "*q/a[i]", "i+step(&i)", "1<<i", "42%i",
	} {
		add("p,n=cell(2)," + expr)
		add("n,p=" + expr + ",cell(2)")
		add("p,n,q=cell(2)," + expr + ",cell(3)")
		add("p,n,p=cell(2)," + expr + ",cell(3)")
		add("p,q,n=q,p," + expr)
		add("p,b:=cell(2)," + expr + ";n=b")
		add("p,b,c:=cell(2)," + expr + ",cell(3);n=b+*c")
		add("b,p,c:=cell(2),cell(3)," + expr + ";n=*b+c")
		add("p,b,c:=cell(2)," + expr + ",p;n=b+*c")
	}
	for _, body := range []string{
		"p,b:=new(*p),42/i;n=b", "p,b:=new(int),42/i;n=b",
		"p,b,q:=cell(2),42/i,p;n=b", "n,b,c:=5,42/i,cell(2);n+=b+*c",
		"n,b,p:=5,42/i,cell(2);n+=b", "n,p,b:=5,cell(2),42/i;n+=b",
		"p,b,c,d:=cell(2),42/i,cell(3),42/(i-1);n=b+*c+d",
		"p,b,c,d:=cell(2),42/i,p,42/(i-1);n=b+*c+d",
		"p,n=bad(i),42/i", "n,p=42/i,bad(i)", "n,p,q=42/i,q,p",
		"p,n,q=cell(1),*q+num(i),bad(i)", "p,n,q=q,*p/i,p",
		"p,n=cell(*p+1),*p+step(p)", "p,n=new(*p+3),*p+1",
		"p,n=new(i),step(&i)+*p", "n,p=step(&i)+2,new(42/i)",
		"p,n=new(n),step(&n)+1", "p,n,q=new(i),step(&i)+1,new(i)",
		"p,n,q,n=cell(2),42/i,cell(3),*p+*q",
		"p,n,q,n=cell(2),42/i,cell(3),a[i]",
		"n,p,q,n=42/i,q,p,*p+*q", "n,p,n=i+1,cell(2),42/i",
	} {
		add(body)
	}
	// A logical operand occupies one place among the calls. A failing
	// arm must skip later factories and stores. A skipped arm must
	// leave all later operands, including their effects, in place.
	for _, cond := range []string{
		"i==0||num(i)>0", "i!=0&&42/i>0", "i==0&&num(i)>0", "i>=0&&a[i]>0",
		"i==0||a[step(&i)]>0", "i<=0||42/(i-1)>0", "i==0||!(i<0&&num(i+1)>0)",
		"i==0||step(&i)>0", "n==0||42/i>0", "i==0||step(p)>0", "n>0&&i>0",
		"42/i>0&&step(&i)>0", "42/step(&i)>0||step(&n)>0",
		"i!=0&&42/i+step(&i)>0", "i==0||step(&i)>0&&num(i-1)>0",
	} {
		add("n,y,b:=5,42/i," + cond + ";show(b,y)")
		add("n,b,y:=5," + cond + ",42/i;show(b,y)")
		add("p,b,q:=cell(1)," + cond + ",cell(2);print(b)")
		add("b,p,q:=" + cond + ",cell(1),cell(2);print(b)")
		add("p,q,b:=cell(1),cell(2)," + cond + ";print(b)")
		add("p,b,n:=cell(1)," + cond + ",42/i;print(b)")
		add("n,b:=step(&i)," + cond + ";print(b)")
		add("show(" + cond + ",step(&i))")
		add("show(" + cond + ",42/i)")
	}
	// A guard in one factory must observe all its argument calls,
	// but no call belonging to a later factory.
	for _, rhs := range []string{
		"cell(num(i))", "cell(42/num(i))", "cell(num(i)/i)", "cell(a[num(i)])",
		"pair(42/i,step(&i))", "pair(42/i,num(i))", "pair(42/num(i),step(&i))",
		"pair(*p,num(step(p)))", "cell(num(42/i))", "cell(num(i)+num(i-1))",
	} {
		add("p=" + rhs)
		add("p,q=cell(3)," + rhs)
		add("p,n=" + rhs + ",0")
		add("p,q=" + rhs + ",cell(step(&i))")
		add("p,q=q," + rhs)
		add("p,n,q=cell(2),*p+1," + rhs)
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// Neither p nor q is captured. A read of q does not by itself require
// saving the division before the move. The divisor may be updated by a
// call, and a later check must never read from a retired pointer slot.
func TestMixedStoreMove(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func cell(n int)*int{return new(n)}
func step(p *int)int{*p++;return *p}
`)
	main.WriteString("func main(){\n")
	var cases []string
	for id, body := range []string{
		"p,n=q,*q/i", "p,n=q,42/(*q-i)", "p,n=q,(*q+step(q))/i",
		"p,n=q,*q+*q/i", "p,n=q,*q/(i-*q)", "p,n=q,*q<<i",
		"p,n=q,*p/i", "p,n=q,42/i", "p,n=q,*q+1",
		"for j:=range 2{p,n=cell(j),*p/i}",
		"if i<2{p,n=cell(2),42/i}",
		"p,n=cell(2),42/i;p,n=cell(3),42/(i-1)",
	} {
		fmt.Fprintf(&src, `func f%d(i int){
 p,q:=cell(7),cell(11)
 n:=19
 _=*q
 defer func(){if recover()!=nil{println("panic")}}()
 %s
 println(*p,n)
}
`, id, body)
		for _, i := range []int{-1, 0, 1, 2, 11, 12} {
			fmt.Fprintf(&main, "f%d(%d)\n", id, i)
			cases = append(cases, fmt.Sprintf("%s, i=%d", body, i))
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// A deferred read of p observes exactly the stores preceding a failure.
// No handler reads a slot while its entry generation is in transit.
func TestMixedStoreGroups(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
func cell(x int)*int{print("c",x,"/");return new(x)}
func step(p *int)int{*p++;print("s",*p,"/");return *p}
`)
	main.WriteString("func main(){\n")
	var cases []string
	id := 0
	add := func(stmt, observe string) {
		fmt.Fprintf(&src, `func f%d(i int){
 p,q,r,s:=cell(7),cell(11),cell(13),cell(17)
 n,m:=19,23
 defer func(){if recover()!=nil{print("panic/")};println(%s,n,m)}()
 %s
 print(*p,"/",*q,"/",*r,"/",*s,"/")
}
`, id, observe, stmt)
		for _, i := range []int{-2, -1, 0, 1, 2, 3, 11, 65} {
			fmt.Fprintf(&main, "f%d(%d)\n", id, i)
			cases = append(cases, fmt.Sprintf("%s observe %s, i=%d", stmt, observe, i))
		}
		id++
	}
	for _, expr := range []string{"42/i", "42%i", "*q/i", "*p/i", "42/(i-*q)", "*q<<i", "(*q+step(q))/i", "42/step(&i)"} {
		add("p,n,q=q,"+expr+",p", "*p")
		add("p,n,q=q,"+expr+",cell(3)", "*p")
		add("p,n,q=cell(2),"+expr+",p", "*p,*q")
		add("p,n,p,q=q,"+expr+",cell(2),p", "*p")
		add("p,n,q,r=q,"+expr+",r,p", "*p")
		add("p,q,n,r,s=r,s,"+expr+",p,q", "*p,*q")
		add("p,n,q,m,r=q,"+expr+",r,42/(i-1),p", "*p")
		add("p,n,q,m,r=cell(2),"+expr+",p,42/(i-1),q", "*p,*q,*r")
		add("p,n,q,r=cell(2),"+expr+",r,q", "*p,*q,*r")
	}
	add("if i<=1{p,n,q=q,42/i,p}", "*p")
	add("for k:=range 2{p,n,q=q,42/(i-k),p}", "*p")
	add("p,n,q=q,42/i,p;p,m,q=q,42/(i-1),p", "*p")
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
