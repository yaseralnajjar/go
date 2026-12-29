// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestFunctionFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy before write", "f:=inc;g:=f;f=dec;return g(20)+f(22)"},
		{"same target", "var f func(int)int;if n>0{f=inc}else{g:=inc;f=g};return f(41)"},
		{"different calls", "f:=inc;if n>0{f=dec;return f(43)};return f(41)"},
		{"loop header", "f:=inc;g:=inc;v:=40;for range 2{v=f(v);f,g=g,f};return v"},
		{"loop reset", "f:=dec;v:=40;for range 2{f=inc;v=f(v);f=dec};return v"},
		{"swap", "f,g:=inc,dec;f,g=g,f;return f(23)+g(19)"},
		{"callback", "f:=inc;return twice(f,40)"},
		{"shadow", "f:=inc;if n>0{f:=dec;return f(43)};return f(41)"},
		{"borrowed result", "f:=tail;p:=make([]byte,131073);p[1]=42;q:=f(p);return int(q[0])"},
		{"owned result", "f:=fresh;p:=f(42);return *p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(n int)int{return n+1}
func dec(n int)int{return n-1}
func twice(f func(int)int,n int)int{return f(f(n))}
func tail(s []byte)[]byte{if len(s)>0{return s[1:]};return s}
func fresh(n int)*int{p:=new(int);*p=n;return p}
func run(n int)int{`+tc.body+`}
func main(){if run(-1)==42&&run(1)==42{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectFunctionFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"branch", "f:=inc;if n>0{f=dec};return f(41)"},
		{"nil", "var f func(int)int;if n>0{f=inc};return f(41)"},
		{"zero trips", "var f func(int)int;for range n{f=inc};return f(41)"},
		{"backedge", "f:=inc;v:=40;for range 2{v=f(v);f=dec};return v"},
		{"swap backedge", "f,g:=inc,dec;v:=40;for range 2{v=f(v);f,g=g,f};return v"},
		{"captured", "f:=inc;g:=func(){f=dec};g();return f(41)"},
		{"address", "f:=inc;p:=&f;*p=dec;return f(41)"},
		{"call effect", "f:=inc;f=other();return f(41)"},
		{"break", "f:=inc;for range 2{if n>0{f=nil;break}};return f(41)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(n int)int{return n+1}
func dec(n int)int{return n-1}
func other()func(int)int{println("effect");return dec}
func run(n int)int{`+tc.body+`}
func main(){println(run(1))}`)
			rejectProfiles(t, dir)
		})
	}
}

// Resolve before specialization, unwind planning and worker analysis so
// each direct call still has to satisfy the original target's contract.
func TestFunctionFlowEffects(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"worker transfer", `func work(p *int, out chan<- *int){*p+=2;out<-p}
func main(){
	out:=make(chan *int)
	p:=new(40)
	send:=work
	go send(p,out)
	q:=<-out
	if *q==42{println("ok")}
}`},
		{"recursive unwind", `func walk(n int){if n==0{panic(1)};walk(n-1)}
func main(){
	defer func(){if recover()!=nil{println("ok")}}()
	f:=walk
	g:=f
	g(512)
	println("bad")
}`},
		{"imported reader", `import "io"
type reader int
func(reader)Read(p []byte)(int,error){return copy(p,"abc"),nil}
func main(){
	read:=io.ReadFull
	b:=make([]byte,5)
	n,err:=read(reader(0),b)
	if n==5&&err==nil&&b[3]=='a'&&b[4]=='b'{println("ok")}
}`},
		{"generic callback", `import "slices"
func cmp(a,b int)int{return a-b}
func main(){a:=[]int{12,42,16};f:=cmp;f=cmp;if slices.MaxFunc(a,f)==42{println("ok")}}`},
		{"imported callback", `import "example.org/check/leaf"
func main(){f:=leaf.Inc;apply:=leaf.Apply;g:=f;if apply(g,41)==42{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func inc(x int)int{return x+1}
var Inc=inc
func Apply(f func(int)int,x int)int{return f(x)}`)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// Resolving a single target must preserve the calling convention of
// factory results, borrowed captures, error tuples and unwind signals.
func TestResolvedFunctionResults(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"counter", `func counter(x int)func()int{return func()int{x++;return x}}
func main(){c:=counter;f:=c(1);println(f());println(f())}`, "2\n3\n"},
		{"borrow", `import "example.org/check/leaf"
func cell()*int{return new(int)}
func main(){p:=cell();alias:=leaf.Bind;f:=alias(p);f();println(*p)}`, "1\n"},
		{"closure", `func main(){f:=func()(int,bool){return 1,true};n,b:=f();println(n,b)}`, "1 true\n"},
		{"forward", `import "io"
func read(n int)(int,error){if n==0{return 0,io.EOF};return n,nil}
func wrap(n int)(int,error){f:=read;return f(n)}
func main(){n,e:=wrap(2);m,f:=wrap(0);println(n,e==nil,m,f==io.EOF)}`, "2 true 0 true\n"},
		{"trailing", `func split()(int,int,error){return 1,2,nil}
func main(){f:=split;a,b,e:=f();println(a,b,e==nil)}`, "1 2 true\n"},
		{"unwind", `func pair()(int,int){panic(1)}
func main(){defer func(){if recover()!=nil{println("caught")}}();f:=pair;_,_=f();println("bad")}`, "caught\n"},
		{"imported unwind", `import "example.org/check/leaf"
func main(){f:=leaf.Read;defer func(){if recover()!=nil{println("caught")}}();n,e:=f(-1);println(n,e==nil)}`, "caught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Bind(p *int)func(){return func(){*p++}}
func Read(n int)(int,error){if n<0{panic(1)};return n,nil}`)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRejectFunctionFlowEffects(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"overlap", `func pair(a,b []byte){if len(a)>0&&len(b)>0{a[0]=1;b[0]=2}}
func choose(a,b []byte)[]byte{return b}
func main(){a:=make([]byte,1);b:=make([]byte,1);f:=choose;v:=f(a,b);pair(v,b)}`},
		{"worker use after transfer", `func work(p *int,out chan<- *int){*p+=2;out<-p}
func main(){out:=make(chan *int);p:=new(40);send:=work;go send(p,out);println(*p);q:=<-out;println(*q)}`},
		{"invalid read count", `import "io"
type reader int
func(reader)Read(p []byte)(int,error){return -1,nil}
func main(){read:=io.ReadFull;p:=make([]byte,3);read(reader(1),p)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			rejectProfiles(t, dir)
		})
	}
}

func TestCallbackCopyFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"parameter", "g:=f;return g(n)"},
		{"branch", "var g func(int)int;if n<0{g=f}else{h:=f;g=h};return g(n)"},
		{"loop", "g,h:=f,f;for range 2{g,h=h,g};return h(n)"},
		{"forward", "g:=f;return invoke(g,n)"},
		{"static", "g:=f;return Add(g(n-1))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func inc(x int)int{return x+1}
var Add=inc
func invoke(f func(int)int,n int)int{return f(n)}
func Apply(f func(int)int,n int)int{`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next(x int)int{return x+1}
func main(){
	p:=new(2)
	a:=leaf.Apply(next,41)
	b:=leaf.Apply(func(x int)int{*p++;return x+*p},39)
	if a==42&&b==42&&*p==3{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectCallbackCopyFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overwritten", "g:=f;f=nil;return g(n)"},
		{"nil edge", "g:=f;if n>0{g=nil};return g(n)"},
		{"changed target", "g:=f;if n>0{g=other};return g(n)"},
		{"alias", "p:=&f;g:=f;*p=other;return g(n)"},
		{"capture", "g:=f;h:=func()int{return g(n)};return h()"},
		{"delayed", "g:=f;defer g(n);return n"},
		{"concurrent", "g:=f;go g(n);return n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func other(x int)int{return x-1}
func Apply(f func(int)int,n int)int{`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next(x int)int{return x+1}
func main(){println(leaf.Apply(next,41))}`)
			rejectProfiles(t, dir)
		})
	}
}
