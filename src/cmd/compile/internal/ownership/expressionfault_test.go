// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"testing"
)

func TestExpressionFault(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"decoder", `
func decode(b []byte)(v uint32){
 v=3
 defer func(){if recover()!=nil{v++}}()
 return uint32(b[0])<<24|uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3])
}
func main(){
 b:=make([]byte,4)
 b[0]=12;b[1]=23;b[2]=34;b[3]=45
 if decode(b)!=0x0c17222d{return}
 for i:=range 4{if decode(b[:i])!=4{return}}
 println("pass")
}`},
		{"arithmetic", `
func eval(s []int,i int8,j uint64,d int,n int8)(v int){
 v=19
 defer func(){if recover()!=nil{v++}}()
 v+=((s[i]+s[j])/d)<<n
 return
}
func main(){
 a:=make([]int,2)
 a[0]=40;a[1]=6
 if eval(a,0,1,2,1)!=65||eval(a,0,1,1,100)!=19{return}
 if eval(a,0,1,0,2)!=20||eval(a,-1,1,0,-1)!=20||eval(a,0,^uint64(0),1,1)!=20||eval(a,0,1,2,-128)!=20{return}
 println("pass")
}`},
		{"helper", `
func inner(s string,i,j int)int{return int(s[i])+int(s[j])}
func eval(s string,i,j int)(v int){
 defer func(){if recover()!=nil{v=9}}()
 v=inner(s,i,j)
 return
}
func main(){if eval("AZ",0,1)==155&&eval("AZ",0,2)==9&&eval("",0,1)==9{println("pass")}}`},
		{"store", `
func set(a []int,i,j,d int)(v int){
 defer func(){if recover()!=nil{v=7}}()
 a[i]=1+a[j]/d
 return 5
}
func main(){
 a:=make([]int,2);a[0]=9;a[1]=42
 if set(a,0,2,1)!=7||a[0]!=9||set(a,0,1,0)!=7||a[0]!=9||set(a,-1,1,2)!=7||a[0]!=9{return}
 if set(a,0,1,2)==5&&a[0]==22{println("pass")}
}`},
		{"simultaneous", `
func run(s string,i int)(a,b int){
 a,b=3,5
 defer func(){if recover()!=nil{a++;b++}}()
 a,b=int(s[0]),int(s[i])
 return
}
func main(){
 a,b:=run("AB",1);if a!=65||b!=66{return}
 a,b=run("AB",2);if a==4&&b==6{println("pass")}
}`},
		{"return", `
func run(s string,i int)(a,b int){
 a,b=3,5
 defer func(){if recover()!=nil{a++;b++}}()
 return int(s[0]),int(s[i])
}
func main(){
 a,b:=run("AB",1);if a!=65||b!=66{return}
 a,b=run("AB",2);if a==4&&b==6{println("pass")}
}`},
		{"condition", `
func run(s string,i int)(v int){
 defer func(){if recover()!=nil{v++}}()
 if v=6;s[i]==s[0]{v++}
 return
}
func main(){if run("AB",1)==6&&run("",0)==7&&run("AA",1)==7{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestSliceFault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func two(a []int, i int8, j uint64)(r int) {
 defer func(){if recover()!=nil{r=-1}}()
 b:=a[i:j]
 return len(b)*10+cap(b)
}
func three(a []int,i,j,k int)(r int){
 defer func(){if recover()!=nil{r=-1}}()
 b:=a[i:j:k]
 return len(b)*10+cap(b)
}
func suffix(a []int,i int)(r int){
 defer func(){if recover()!=nil{r=-1}}()
 b:=a[i:]
 return len(b)*10+cap(b)
}
func resize(i int)(r int){
 a:=make([]int,1,4)
 r=3
 defer func(){if recover()!=nil{r=-1}}()
 a=a[:i]
 return len(a)
}
func main(){
 a:=make([]int,2,5)
 if two(a,1,5)!=44||two(a,0,0)!=5||two(a,5,5)!=0||two(a,-1,1)!=-1||two(a,2,1)!=-1||two(a,1,^uint64(0))!=-1{return}
 if three(a,1,3,4)!=23||three(a,5,5,5)!=0||three(a,0,1,6)!=-1||three(a,1,4,2)!=-1||three(a,1,0,4)!=-1||three(a,0,0,-1)!=-1||three(a,-1,1,2)!=-1||three(a,0,-1,3)!=-1{return}
 if suffix(a,1)!=14||suffix(a,2)!=3||suffix(a,3)!=-1||suffix(a,-1)!=-1{return}
 if resize(4)!=4||resize(0)!=0||resize(5)!=-1||resize(-1)!=-1{return}
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestLogicalFault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func test(s string,i int,d int,skip bool)(v int){
 defer func(){if recover()!=nil{v=8}}()
 if skip || s[i]=='A' && (d==0||42/d>0){v=7}
 return
}
func second(skip bool,d int)(v int){
 defer func(){if recover()!=nil{v=8}}()
 hit:=skip || 42/d==21
 if hit {v=7}
 return
}
func leaf(skip bool,s string,i int)bool{return skip || s[i]=='A'}
func guarded(skip bool,s string,i int)(v int){
 defer func(){if recover()!=nil{v=8}}()
 ok:=leaf(skip,s,i)
 if ok {v=7}
 return
}
func main(){
 if test("",0,0,true)!=7||test("",0,0,false)!=8||test("A",0,0,false)!=7||test("B",0,0,false)!=0||test("A",0,-1,false)!=0{return}
 if second(true,0)!=7||second(false,0)!=8||second(false,2)!=7||second(false,3)!=0{return}
 if guarded(true,"",1)!=7||guarded(false,"",1)!=8||guarded(false,"A",0)!=7||guarded(false,"B",0)!=0{return}
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestExpressionOffset(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pair(s string,i int)(v int){
 defer func(){if recover()!=nil{v=-1}}()
 return int(s[i])<<8 | int(s[i+1])
}
func last(s string)(v byte){
 defer func(){if recover()!=nil{v='!'}}()
 return s[len(s)-1]
}
func calc(n,d int)(v int){
 v=4
 defer func(){if recover()!=nil{v=77}}()
 v/=(d-1)
 return (v+n)<<(d+1)
}
func window(s []int,i int8)(v int){
 defer func(){if recover()!=nil{v=-1}}()
 b:=s[i-1:i+1:i+2]
 return len(b)+cap(b)
}
func main(){
 if pair("ABC",1)!=0x4243||pair("ABC",2)!=-1||pair("ABC",-1)!=-1||pair("ABC",1<<63-1)!=-1{return}
 if last("")!='!'||last("hi")!='i'{return}
 if calc(1,2)!=40||calc(1,1)!=77||calc(1,-2)!=77{return}
 s:=make([]int,2,4)
 if window(s,2)!=5||window(s,3)!=-1||window(s,0)!=-1||window(s,127)!=-1||window(s,-128)!=-1{return}
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestExpressionOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func advance(i *int)bool{*i++;return *i==2}
func run(s string,i int)(v int){
 defer func(){if recover()!=nil{v=i+10}}()
 if advance(&i) || s[i]=='B'{return i}
 return 0
}
func main(){
 if run("AB",0)==1&&run("",1)==2&&run("",2)==13{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

// These operations used to be rejected even with a handler. The call
// changes the index or dividend before the ordinary read. A failing
// operation retains the mutation but never reaches the next statement.
func TestOperandOrder(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"bound call", "b:=a[:step(&i)];_=len(b)", "0\n1\npanic 5\n"},
		{"length", "n:=len(a[:step(&i)]);_=n", "0\n1\npanic 5\n"},
		{"index call", "_=a[step(&i)]", "0\n1\npanic 5\n"},
		{"denominator call", "_=i/step(&i)", "panic 0\n1\n5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func step(i *int)int{*i++;return *i}
func run(i int){
 defer func(){if recover()!=nil{println("panic",i)}}()
 a:=make([]int,2)
 _=len(a)
 `+tc.body+`
 println(i)
}
func main(){run(-1);run(0);run(4)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestOperandOrderReject(t *testing.T) {
	const recoverFirst = "defer func(){if recover()!=nil{println(1)}}();"
	for _, tc := range []struct{ name, body, want string }{
		{"unprotected index", "_ = a[leaf.Next(p)]", "runtime.panicBounds"},
		{"late store divisor", "a[0],a[1]=*p,6/n;println(a[1])", "runtime.panicdivide"},
		{"late store index", "a[0],a[n]=*p,6;println(a[0])", "runtime.panicBounds"},
		{"moved store divisor", recoverFirst + "c:=make(chan *int,1);c<-p;a[0],a[1]=5,n/ *p", "expected a live owner or borrowed parameter"},
		{"moved store index", recoverFirst + "c:=make(chan *int,1);c<-p;a[0],a[*p]=5,n", "expected a live owner or borrowed parameter"},
		{"unprotected divisor", "_ = n/leaf.Next(p)", "runtime.panicdivide"},
		{"late handler", "_ = n/leaf.Next(p);defer func(){recover()}()", "runtime.panicdivide"},
		{"moved divisor", recoverFirst + "c:=make(chan *int,1);c<-p;_ = n/ *p", "expected a live owner or borrowed parameter"},
		{"moved index", recoverFirst + "c:=make(chan *int,1);c<-p;_ = a[*p]", "expected a live owner or borrowed parameter"},
		{"overwrite live loan", recoverFirst + "q:=p;_ = n/leaf.Next(p);println(leaf.Next(q))", "overlapping exclusive borrows in call"},
		{"aliased calls", recoverFirst + "x,y:=p,p;_ = leaf.Next(x)/leaf.Next(y);println(*x,*y)", "overlapping exclusive borrows in call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func run(n int){
 a:=[2]int{7,9}
 _=a
 p:=leaf.Cell(n)
 `+tc.body+`
}
func main(){run(-1)}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// The first store may commit before a later bounds failure. The
// caller can still inspect the slice after the callee recovers.
func TestOrderedStore(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"write and read", "a[i]=step(&i)", "0 0\n0 1\npanic 0 0\n"},
		{"interleaved stores", "a[0],a[i]=5,6", "panic 5 0\n6 0\npanic 5 0\n"},
		{"changing index", "i,a[i]=1,7", "panic 0 0\n7 0\npanic 0 0\n"},
		{"loaded index", "p:=new(i);a[*p]=step(p)", "0 0\n0 1\npanic 0 0\n"},
		{"late division", "a[0],a[i]=5,6/i", "panic 5 0\npanic 5 0\npanic 5 0\n"},
		{"early bounds", "i,a[0]=5,a[i]", "panic 0 0\n0 0\npanic 0 0\n"},
		{"late shift", "a[0],a[1]=5,1<<i", "panic 5 0\n5 1\n5 16\n"},
		{"addressed divisor", "a[0],a[1]=step(&i),6/i", "panic 0 0\n1 6\n5 1\n"},
		{"late index", "a[0],a[1/i]=5,7", "panic 5 0\npanic 5 0\n7 0\n"},
		{"earlier index write", "i,a[1/i]=5,7", "panic 0 0\npanic 0 0\n7 0\n"},
		{"narrow shift", "a[i]<<=int8(i-1)", "panic 0 0\npanic 0 0\npanic 0 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func step(i *int)int{*i++;return *i}
func run(a []int,i int){
 defer func(){if recover()!=nil{print("panic ")}}()
 `+tc.body+`
}
func test(i int){
 a:=make([]int,2)
 run(a,i)
 println(a[0],a[1])
}
func main(){test(-1);test(0);test(4)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// An effectful bound may still fail. Reject the operation without a
// handler and reject a moved source even when a handler is present.
func TestExpressionFaultReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"bound call", "b:=a[:step(&i)];_=len(b)", "runtime.panicBounds"},
		{"argument bound call", "use(a[:step(&i)])", "runtime.panicBounds"},
		{"measured bound", "println(len(a[:step(&i)]))", "runtime.panicBounds"},
		{"late handler", "use(a[:step(&i)]);defer func(){recover()}()", "runtime.panicBounds"},
		{"moved bound", "defer func(){recover()}();p:=new(int);c:=make(chan *int,1);c<-p;use(a[*p:step(&i)])", "expected a live owner or borrowed parameter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func step(i *int)int{*i++;return *i}
//go:noinline
func use(a []int){if len(a)>2{println("bad")}}
func run(i int){
 a:=make([]int,2)
 `+tc.body+`
}
func main(){run(4)}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// These loop keys do not provide a static bound. With a handler the
// dynamic check must precede the call on every iteration. Without a
// handler the same invalid argument still has no supported unwind path.
func TestArgumentFaultRange(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"range key written", "for j:=range 2{j=i;use(a[:j])}", "caught\n"},
		{"range too long", "for j:=range 4{use(a[:j])}", "0\n1\n2\ncaught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			program := func(handler string) {
				write(t, dir, "main.go", `package main
//go:noinline
func use(a []int){println(len(a))}
func run(i int){
 `+handler+`
 a:=make([]int,2)
 `+tc.body+`
}
func main(){run(4)}`)
			}
			program(`defer func(){if recover()!=nil{println("caught")}}()`)
			checkProfiles(t, dir, tc.want)
			program("")
			rejectProfiles(t, dir)
		})
	}
}

// A recovered fault leaves both named results at their pre-statement
// values. Calls in the operand list still run before a left-hand fault.
func TestOperandOrderCommit(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"assign", "x,y=step(&n),42/n;return"},
		{"return", "return step(&n),42/n"},
		{"inverted", "return 42/n,step(&n)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func step(p *int)int{*p++;print("step/");return *p}
func run(n int)(x,y int){
 x,y=3,5
 defer func(){if recover()!=nil{print("panic/")}}()
 `+tc.body+`
}
func main(){
 x,y:=run(-1)
 println(x,y)
 x,y=run(0)
 println(x+y)
}`)
			checkProfiles(t, dir, "step/panic/3 5\nstep/43\n")
		})
	}
}

// A later index or division can fail before the assignment commits.
// It must not hide an earlier fallible call, even inside a logical arm.
func TestCallsBeforeFault(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"index", "return mark(x)+mark(2)+a[i]", "1\n2\n7\n3\n2\ncaught 8\n-1\ncaught 8\n0\n2\ncaught 8\n"},
		{"division", "return mark(x)+9/(i-2)", "1\n-8\n3\ncaught 8\n-1\ncaught 8\n0\ncaught 8\n"},
		{"logical", "if x!=0&&mark(x)+a[i]>0{return 1};return 0", "1\n1\n3\ncaught 8\n-1\ncaught 8\n0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func mark(x int)int{println(x);if x<0{panic(99)};return x}
func blend(a []int,x,i int)int{`+tc.body+`}
func run(x,i int){
	y:=8
	defer func(){if recover()!=nil{println("caught",y)}}()
	y=blend([]int{3,4},x,i)
	println(y)
}
func main(){run(1,1);run(3,2);run(-1,2);run(0,2)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}
