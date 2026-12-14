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
