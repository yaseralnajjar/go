// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestOwnedPointerSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item struct{a,b int}
func bump(p *item){p.a++}
func main(){
	var list []*item
	for i:=range 65536{
		p:=new(item)
		p.a=i
		p.b=i+3
		list=append(list,p)
	}
	for i:=range list{
		bump(list[i])
		list[i].b++
	}
	sum:=0
	for i,p:=range list{
		if p.a!=i+1||p.b!=i+4{return}
		sum+=p.a
	}
	if sum==2147516416&&len(list)==65536{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"after move", "p:=new(int);s=append(s,p);*p=1"},
		{"second transfer", "p:=new(int);s=append(s,p);s=append(s,p)"},
		{"nil entry", "s=append(s,nil)"},
		{"stack", "v:=3;p:=&v;s=append(s,p)"},
		{"borrowed", "p:=new(int);s=append(s,p);for _,q:=range s{s=append(s,q)}"},
		{"copy header", "p:=new(int);s=append(s,p);t:=s;_=len(t)"},
		{"duplicate prefix", "p:=new(int);s=append(s,p);s=append(s,s...)"},
		{"reslice", "p:=new(int);s=append(s,p);s=s[1:]"},
		{"regrow", "s=append(s,new(int));s=s[:0];s=s[:1]"},
		{"stale prefix", "s=append(s,new(int));s=s[:0];_=*s[0]"},
		{"live suffix", "s=append(s,new(int));p:=s[0];s=s[:0];_=*p"},
		{"use after reappend", "s=append(s,new(int));p:=s[0];s=s[:0];s=append(s,new(int));_=*p"},
		{"deferred suffix", "s=append(s,new(int));defer read(s[0]);s=s[:0]"},
		{"conditional cut", "s=append(s,new(int));if *s[0]==0{s=s[:0]};_=*s[0]"},
		{"prefix backedge", "s=append(s,new(int));for range 2{_=*s[0];s=s[:0]}"},
		{"range prefix", "s=append(s,new(int));for i:=range s{s=s[:0];_=*s[i]}"},
		{"negative suffix", "s=append(s,new(int));s=s[:len(s)-2]"},
		{"third index", "s=append(s,new(int));s=s[:0:0]"},
		{"slot address", "p:=new(int);s=append(s,p);q:=&s[0];_=**q"},
		{"overwrite out of range", "p:=new(int);s=append(s,p);s[1]=new(int)"},
		{"overwrite before append", "s[0]=new(int)"},
		{"overwrite nil", "p:=new(int);s=append(s,p);s[0]=nil"},
		{"overwrite from self", "p:=new(int);s=append(s,p);s[0]=s[0]"},
		{"overwrite from stack", "p:=new(int);s=append(s,p);x:=1;s[0]=&x"},
		{"overwrite moved", "p:=new(int);s=append(s,p);s[0]=p"},
		{"read after overwrite transfer", "p:=new(int);s=append(s,p);q:=new(int);s[0]=q;_=*q"},
		{"overwrite deferred", "p:=new(int);s=append(s,p);defer read(s[0]);s[0]=new(int)"},
		{"overwrite conditional defer", "p:=new(int);s=append(s,p);if *s[0]==0 {defer read(s[0])};s[0]=new(int)"},
		{"overwrite range borrow", "p:=new(int);s=append(s,p);for i,v:=range s{s[i]=new(int);_=*v}"},
		{"overwrite indirect borrow", "p:=new(int);s=append(s,p);for _,v:=range s{for i:=range s{s[i]=new(int)};_=*v}"},
		{"grow during range", "p:=new(int);s=append(s,p);for range s{q:=new(int);s=append(s,q)}"},
		{"stale borrow", "p:=new(int);a:=p;s=append(s,p);_=*a"},
		{"defer past block", "if true{var a []*int;p:=new(int);a=append(a,p);defer read(a[0])}"},
		{"defer past branch", "if len(s)==0{var a []*int;p:=new(int);a=append(a,p);defer read(a[len(a)-1])}"},
		{"retained", "p:=new(int);defer read(p);s=append(s,p)"},
		{"exclusive", "p:=new(int);s=append(s,p);both(s[0],s[0])"},
		{"range conflict", "p:=new(int);s=append(s,p);for i,q:=range s{both(q,s[i])}"},
		{"clear", "p:=new(int);s=append(s,p);clear(s)"},
		{"nonempty make", "s=make([]*int,1);_=*s[0]"},
		{"absent index", "_=*s[0]"},
		{"conditional index", "p:=new(int);if *p!=0{s=append(s,p)};_=*s[0]"},
		{"moved on backedge", "p:=new(int);for range 3{s=append(s,p)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc read(p *int){_=*p}\nfunc both(a,b *int){*a+=*b}\nfunc main(){var s []*int;"+tc.body+";_=len(s)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, ": ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v %s", err, out)
			}
		})
	}
}

// Compare every capacity change against the stock path. The small size
// classes reserve room for a malloc header once pointer arrays grow past
// the in-span bitmap threshold.
func TestPointerSliceCapacities(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
	var a []*int
	for i:=range 8193{
		p:=new(int)
		*p=i
		old:=cap(a)
		a=append(a,p)
		if old!=cap(a){
			for j:=range 24{if cap(a)&(1<<uint(j))!=0{print("1")}else{print("0")}}
			println("")
		}
		if len(a)==0||*a[len(a)-1]!=i{return}
	}
	for i,x:=range a{
		if *x!=i{return}
	}
	println("ok")
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		out := compareAppendOutput(t, dir, flags...)
		if !strings.HasSuffix(out, "ok\n") || strings.Count(out, "\n") < 5 {
			t.Fatalf("%v: unexpected trace %q", flags, out)
		}
	}
}

func TestPointerSliceDeferredElement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(p *int){if *p==42 {println("pass")}}
func main(){
	var s []*int
	p:=new(int)
	s=append(s,p)
	if len(s)>0 {defer check(s[0])}
	for range 4096 {
		q:=new(int)
		s=append(s,q)
	}
	*s[0]=42
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPointerSliceReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell(i int)*int{p:=new(int);*p=i;return p}
func main(){
	var s []*int
	for i:=range 4096 {
		p:=cell(i)
		s=append(s,p)
	}
	for i:=range s{
		if i&1==0{
			s[i]=cell(*s[i]+1)
		}else{
			q:=new(int)
			*q=*s[i]+2
			s[i]=q
		}
	}
	for i,v:=range s{if *v!=i+1+(i&1){return}}
	for i:=range s{s[i]=new(int)}
	for _,v:=range s{if *v!=0{return}}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPointerBatch(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"locals", `a:=cell(3);b:=cell(5);s=append(s,a,b);if *s[0]+*s[1]==8{println("pass")}`},
		{"mixed", `a:=cell(4);s=append(s,new(int),a,cell(5),new(6));if *s[0]+*s[1]+*s[2]+*s[3]==15{println("pass")}`},
		{"growth", `for i:=range 500{ s=append(s,cell(i),cell(i+1),cell(i+2)) }
sum:=0
for _,p:=range s{sum+=*p}
if sum==375750{println("pass")}`},
		{"take", `s=append(s,cell(2),cell(3),cell(5));s=s[:2];p:=s[len(s)-1];s=s[:len(s)-1];if *p==3 && *s[0]==2{println("pass")}`},
		{"order", `i:=0;s=append(s,next(&i),next(&i),next(&i));if *s[0]==1&&*s[1]==2&&*s[2]==3{println("pass")}`},
		{"literals", `var n []*[2]int;n=append(n,&[2]int{1,2},&[2]int{3,4});if n[0][0]+n[1][1]==5{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+`func next(i *int)*int{*i++;return cell(*i)}
func main(){var s []*int;_=len(s);`+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestPointerBatchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "s=append(s,a,a)"},
		{"moved first", "s=append(s,a,b);add(a)"},
		{"moved second", "s=append(s,a,b);add(b)"},
		{"already moved", "s=append(s,b);s=append(s,a,b)"},
		{"borrow", "s=append(s,a);q:=s[0];s=append(s,b,q)"},
		{"defer", "defer add(b);s=append(s,a,b)"},
		{"stack", "i:=0;s=append(s,a,&i)"},
		{"nil", "s=append(s,a,nil)"},
		{"uninitialized tail", "s=append(s,a,b);s=s[:3]"},
		{"hidden duplicate", "q:=a;s=append(s,a,q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){var s []*int;a:=cell(1);b:=cell(2);add(a);add(b);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// A batch can skip an intermediate size class. Compare every capacity
// change and the order of all elements, including across large growth.
func TestPointerBatchCapacities(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func main(){
	var a []*int
	for i:=range 4097{
		old:=cap(a)
		a=append(a,cell(i*3),cell(i*3+1),cell(i*3+2))
		if old!=cap(a){
			for j:=range 24{if cap(a)&(1<<uint(j))!=0{print("1")}else{print("0")}}
			println("")
		}
	}
	for i,p:=range a{
		if *p!=i{return}
	}
	if len(a)==4097*3{println("ok")}
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		out := compareAppendOutput(t, dir, flags...)
		if !strings.HasSuffix(out, "ok\n") || strings.Count(out, "\n") < 5 {
			t.Fatalf("%v: unexpected trace %q", flags, out)
		}
	}
}

func TestPointerLiteral(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"single", "p:=cell(2);s:=[]*int{p};if *s[0]==2 && cap(s)==1{println(\"pass\")}"},
		{"empty", "s:=[]*int{};s=append(s,cell(2));if *s[0]==2{println(\"pass\")}"},
		{"keyed", "i:=0;s:=[]*int{2:next(&i),0:next(&i),next(&i)};if *s[2]==1 && *s[0]==2 && *s[1]==3 && cap(s)==3{println(\"pass\")}"},
		{"append", "s:=[]*int{cell(4),new(6)};s=append(s,cell(8),cell(10));if len(s)==4 && *s[1]+*s[3]==16{println(\"pass\")}"},
		{"take", "s:=[]*int{cell(2),cell(3)};v:=s[len(s)-1];s=s[:len(s)-1];if *v+*s[0]==5{println(\"pass\")}"},
		{"loop", "n:=0;for i:=range 257{s:=[]*int{cell(i),cell(1)};n+=*s[0]+*s[1]};if n==33153{println(\"pass\")}"},
		{"generic", "if sum(4,5)==9{println(\"pass\")}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+`func next(i *int)*int{*i++;return cell(*i)}
func sum[T ~int](a,b T)T{x:=new(T);*x=a;y:=new(T);*y=b;s:=[]*T{x,y};return *s[0]+*s[1]}
func main(){`+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestPointerLiteralReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "p:=cell(1);s:=[]*int{p,p};_=len(s)"},
		{"stack", "p:=1;s:=[]*int{&p};_=len(s)"},
		{"nil", "s:=[]*int{cell(1),nil};_=len(s)"},
		{"hole", "s:=[]*int{1:cell(1)};_=len(s)"},
		{"oversize", "s:=[]*int{1<<28:cell(1)};_=len(s)"},
		{"borrow", "a:=[]*int{cell(1)};s:=[]*int{a[0]};_=len(s)"},
		{"repeated key source", "p:=new(int);s:=[]*int{1:p,0:p};_=len(s)"},
		{"rebinding", "s:=[]*int{cell(1)};s=[]*int{cell(2)};_=len(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestInitializedPointerAppend(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type pair struct{ a,b int }
func main(){
	var entries []*pair
	var numbers []*int
	for i:=range 1024 {
		entries=append(entries,&pair{i,i+1})
		numbers=append(numbers,new(2*i+1))
	}
	sum:=0
	for _,p:=range entries{sum+=p.a+p.b}
	for _,p:=range numbers{sum-=*p}
	if sum==0&&len(entries)==1024&&len(numbers)==1024{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPointerBatchOrder(t *testing.T) {
	const src = `package main
type T struct{ n int }
var n=3
func inc()int{n++;return n}
func makeT()*T{return &T{inc()}}
func main(){
	var a []*T
	a=append(a,&T{n}, &T{inc()})
	for _,p:=range a{println(p.n)}
	n=3
	b:=[]*T{&T{n}, &T{inc()}}
	for _,p:=range b{println(p.n)}
	n=3
	d:=[]*T{&T{n},new(T{inc()})}
	for _,p:=range d{println(p.n)}
	n=3
	e:=[]*T{2:&T{inc()},0:&T{n},1:&T{inc()}}
	for _,p:=range e{println(p.n)}
	n=3
	f:=[]*T{&T{n},makeT()}
	for _,p:=range f{println(p.n)}
}`
	dir := setup(t)
	write(t, dir, "main.go", src)
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}, {"-gcflags=all=-l"}} {
		if out := compareAppendOutput(t, dir, flags...); strings.Count(out, "\n") != 11 {
			t.Fatalf("incomplete trace %q", out)
		}
	}
}

func TestPointerBatchMixedOrderReject(t *testing.T) {
	for _, expr := range []string{`s:=[]*T{&T{inc()},new(T{inc()})}`, `var s []*T;s=append(s,&T{inc()},new(T{inc()}))`} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
type T struct{ n int }
var n int
func inc()int{n++;return n}
func main(){`+expr+`;println(len(s))}`)
		rejectProfiles(t, dir)
	}
}
