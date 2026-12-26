// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestCallback(t *testing.T) {
	for _, tc := range []struct{ name, extra, body string }{
		{"plain", `func twice(i int,f func(int)int)int{return f(f(i))}
func inc(i int)int{return i+1}`, `if twice(1,inc)!=3||twice(2,func(i int)int{return i*2})!=8{return}`},
		{"capture", `func twice(i int,f func(int)int)int{return f(f(i))}`, `a:=4;b:=6;if twice(1,func(i int)int{return i+a})!=9||twice(1,func(i int)int{return i*b})!=36{return}`},
		{"search", `import "sort"
func goal(i int)bool{return i>=17}`, `v:=23;if sort.Search(20,goal)!=17||sort.Search(64,func(i int)bool{return i>=v})!=23{return}`},
		{"find", `import "sort"`, `v:=71;i,found:=sort.Find(100,func(i int)int{return v-i});if !found||i!=71{return}`},
		{"runes", `import "strings"`, `v:='π';if strings.IndexFunc("百π",func(r rune)bool{return r==v})!=3{return}`},
		{"slice", `import "sort"`, `b:=make([]int,8);for i:=range b{b[i]=2*i};x:=7;if sort.Search(len(b),func(i int)bool{return i>=0&&i<len(b)&&b[i]>=x})!=4{return}`},
		{"forward", `func inner(f func(int)int,n int)int{return f(n)}
func outer(n int,g func(int)int)int{return inner(g,n)+inner(g,n)}`, `v:=6;if outer(7,func(i int)int{return i+v})!=26{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.extra+"\nfunc main(){"+tc.body+";println(\"pass\")}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestCallbackImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Twice(n int, f func(int)int)int{return f(f(n))}
func Apply(f func(int)int, n int)int{return f(n)}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Across(f func(int)int, n int)int{return leaf.Twice(leaf.Apply(f,n),f)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func dbl(n int)int{return 2*n}
func test(input int)bool{
	x:=11
	p:=new(int)
	*p=input
	a:=relay.Across(dbl,2)
	b:=relay.Across(func(n int)int{return n+x},4)
	c:=relay.Across(func(n int)int{*p++;return n+*p},1)
	d:=relay.Across(dbl,3)
	return a==16&&b==37&&c==7+3*input&&d==24&&*p==input+3
}
func main(){for i:=range 1000{if !test(i){return}};println("pass")}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCallbackUTF8(t *testing.T) {
	for _, pkg := range []string{"strings", "bytes"} {
		input := "data:=s"
		if pkg == "bytes" {
			input = "buf:=make([]byte,32);n:=copy(buf,s);if n<0||n>len(buf){return false};data:=buf[:n]"
		}
		t.Run(pkg, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import search "`+pkg+`"
func bad(r rune)bool{return r=='�'}
func check(s string,a,b int)bool{
	`+input+`
	v:='�'
	return search.IndexFunc(data,bad)==a&&search.LastIndexFunc(data,func(r rune)bool{return r==v})==b
}
func main(){
	if check("",-1,-1)&&check("π😀",-1,-1)&&check("X\xff三\xfeY",1,5)&&check("🌍�",4,4)&&check("\xe2\x82",0,1){println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestCallbackRejections(t *testing.T) {
	const apply = "func Apply(f func(int)int,n int)int{return f(n)}"
	for _, tc := range []struct{ name, library, body string }{
		{"nil", apply, "_=leaf.Apply(nil,1)"},
		{"reassigned", apply, "f:=inc;f=nil;_=leaf.Apply(f,1)"},
		{"aliasLocal", apply, "f:=inc;g:=&f;_=leaf.Apply(f,1);_=(*g)(3)"},
		{"compareLocal", apply, "f:=inc;_=leaf.Apply(f,1);_=f==nil"},
		{"deferLocal", apply, "f:=inc;fp:=&f;_=leaf.Apply((*fp),1);defer (*fp)(2)"},
		{"goLocal", apply, "f:=inc;_=leaf.Apply(f,1);go f(2)"},
		{"captureLocal", apply, "f:=inc;_=leaf.Apply(f,1);_=leaf.Apply(func(n int)int{return f(n)},1)"},
		{"orderLocal", apply, "x:=2;f:=func(i int)int{x++;return i};_=x+leaf.Apply(f,1)"},
		{"rebindLocal", apply, "p:=new(int);f:=func(i int)int{return *p+i};p=new(int);_=leaf.Apply(f,1)"},
		{"defer", apply, "defer leaf.Apply(inc,1)"},
		{"go", apply, "go leaf.Apply(inc,1)"},
		{"alias", apply, "a:=leaf.Apply;fp:=&a;_=(*fp)(inc,1)"},
		{"unordered", apply, "x:=0;_=x+leaf.Apply(func(n int)int{x++;return n+x},1)"},
		{"sliceOrder", apply, "b:=make([]int,1);_=b[0]+leaf.Apply(func(n int)int{if len(b)>0{b[0]++};return n},1)"},
		{"pointerOrder", apply, "p:=new(int);_=*p+leaf.Apply(func(n int)int{*p++;return n},1)"},
		{"rebind", apply, "p:=new(int);_=leaf.Apply(func(n int)int{p=new(int);return *p},1)"},
		{"address", apply, "x:=0;_=leaf.Apply(func(n int)int{_= &x;return n+x},1)"},
		{"nested", apply, "x:=0;_=leaf.Apply(func(n int)int{return func()int{return n+x}()},1)"},
		{"return", "func Apply(f func(int)int,n int)func(int)int{return f}", "_=leaf.Apply(inc,1)"},
		{"stored", "func Apply(f func(int)int,n int)int{g:=f;gp:=&g;return (*gp)(n)}", "_=leaf.Apply(inc,1)"},
		{"delayed", "func Apply(f func(int)int,n int)int{defer f(n);return n}", "_=leaf.Apply(inc,1)"},
		{"spawn", "func Apply(f func(int)int,n int)int{go f(n);return n}", "_=leaf.Apply(inc,1)"},
		{"overwrite", "func Apply(f func(int)int,n int)int{f=nil;return f(n)}", "_=leaf.Apply(inc,1)"},
		{"compare", "func Apply(f func(int)int,n int)int{if f==nil{return 0};return f(n)}", "_=leaf.Apply(inc,1)"},
		{"sameSource", "func Apply(f func(int)int,p *int)int{*p++;return f(*p)}", "p:=new(int);_=leaf.Apply(func(n int)int{*p++;return n+*p},p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.library)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func inc(i int)int{return i+1}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestCallbackMutation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Apply(f func(int)int,n int)int{return f(f(n))}
func Relay(f func(int)int,n int)int{return Apply(f,n)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(k int)bool{
	x:=1
	y:=2
	a:=leaf.Relay(func(i int)int{x++;return i+x+k},3)
	b:=leaf.Apply(func(i int)int{y+=x;return i+y},a)
	c:=leaf.Apply(func(i int)int{x++;return i+x},b)
	return a==8+2*k && b==a+13 && c==b+9 && x==5 && y==8
}
func main(){
	for i:=range 1000 {if !check(i){return}}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCallbackSequence(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sort"
func check(limit int)bool{
	count:=0
	history:=0
	found:=sort.Search(8,func(i int)bool{count++;history=10*history+i;return i>=limit})
	return found==5&&count==3&&history==465
}
func main(){if check(5){println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCallbackCapture(t *testing.T) {
	const lib = `package leaf
func Twice(n int, f func(int)int)int{return f(f(n))}
func Apply(n int, f func(int)int)int{return Twice(n,f)}
`
	for _, tc := range []struct{ name, body, want string }{
		{"aggregate", `
 a:=state{x:1,y:4}
 v:=leaf.Apply(0,func(n int)int{a.x+=a.y;return n+a.x})
 println(v,a.x,a.y)`, "14 9 4\n"},
		{"array", `
 a:=[2]int{1,4}
 v:=leaf.Apply(0,func(n int)int{a[0]+=a[1];return n+a[0]})
 println(v,a[0],a[1])`, "14 9 4\n"},
		{"list", `
 b:=make([]int,2)
 b[0]=1
 b[1]=4
 v:=leaf.Apply(0,func(n int)int{if len(b)<2{return -1};b[0]+=b[1];return n+b[0]})
 println(v,b[0],b[1])`, "14 9 4\n"},
		{"two", `
 x:=1
 y:=4
 v:=leaf.Apply(0,func(n int)int{x,y=y,x;return n+x})
 println(v,x,y)`, "5 1 4\n"},
		{"iterations", `
 sum:=0
 for i:=range 4{
  x:=i
  sum+=leaf.Apply(0,func(n int)int{x++;return n+x})
 }
 println(sum)`, "24\n"},
		{"shortCircuit", `
 x:=1
 if x==1&&leaf.Apply(0,func(n int)int{x++;return n+x})==5&&x==3{println(x)}`, "3\n"},
		{"updated", `
 x:=1
 a:=leaf.Apply(0,func(n int)int{return x+n})
 x=2
 b:=leaf.Apply(0,func(n int)int{return x+n})
 println(a,b,x)`, "2 4 2\n"},
		{"sibling", `
 x:=1
 z:=leaf.Apply(0,func(n int)int{x++;return n+x})+leaf.Apply(0,func(n int)int{x++;return n+x})
 println(z,x)`, "14 5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", lib)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type state struct{x,y int}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestCallbackLoanConflict(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"owner", `p:=new(int);_=leaf.Use(p,func(n int)int{*p++;return n+*p})`},
		{"element", `b:=make([]int,2);_=leaf.Use(&b[1],func(n int)int{if len(b)>1{b[1]++};return n})`},
		{"view", `b:=make([]int,2);q:=b[1:];_=leaf.Use(&b[1],func(n int)int{if len(q)>0{q[0]++};return n})`},
		{"mutableHeader", `b:=make([]int,2);_=leaf.Apply(func(n int)int{b=b[1:];return len(b)})`},
		{"pointerMove", `p:=new(int);q:=p;_=leaf.Apply(func(n int)int{*p++;return n+*p});println(*q)`},
		{"fieldOrder", `a:=state{1,2};_=a.x+leaf.Apply(func(n int)int{a.x++;return n})`},
		{"indexOrder", `a:=[2]int{1,2};_=leaf.Apply(func(n int)int{a[0]++;return n})+a[0]`},
		{"repeated", `x:=1;_=leaf.Apply(func(n int)int{x++;return n});_=x+leaf.Apply(func(n int)int{x++;return n})`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Use(p *int,f func(int)int)int{*p++;return f(*p)}
func Apply(f func(int)int)int{return f(1)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type state struct{x,y int}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestCallbackLocal(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Apply(f func(int)int,n int)int{return f(n)}`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"sort")
func inc(n int)int{return n+1}
func first(b []int,x int)int{
 f:=func(i int)bool{return b[i]>=x}
 i:=sort.Search(len(b),f)
 j:=sort.Search(len(b),f)
 return i+j
}
func main(){
 a:=inc
 x:=3
 f:=func(n int)int{x++;return x+n}
 i:=leaf.Apply(f,2)
 j:=f(3)
 k:=leaf.Apply(f,1)
 println(leaf.Apply(a,1),a(2),i,j,k,x,first([]int{2,4,6},5),first(nil,1))
}`)
	checkProfiles(t, dir, "2 3 6 8 7 6 4 0\n")
}

func TestCallbackLocalBoundReject(t *testing.T) {
	for _, tc := range []struct{ name, other string }{
		{"extra", "_=f(len(a))"},
		{"unrelated", "_=sort.Search(len(b),f)"},
		{"long", "_=sort.Search(len(a)+1,f)"},
		{"swapped", "_=sort.Search(len(b),func(i int)bool{return a[i]>0})"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sort"
func probe(a,b []int){
 f:=func(i int)bool{return a[i]>len(b)}
 _=sort.Search(len(a),f)
 `+tc.other+`
}
func main(){probe([]int{2},[]int{3,4})}`)
			rejectProfiles(t, dir)
		})
	}
}
