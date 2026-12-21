// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const sliceLoanProgram = `package main
func cell(i int)*int{p:=new(int);*p=i;return p}
func add(x *int){*x++}
func both(x,y *int){*x+=*y}
func changed(x *int)*int{*x++;return cell(*x)}
func alias(x *int)*int{return x}
func main(){
	var s []*int
	x:=cell(1)
	y:=cell(2)
	s=append(s,x)
	s=append(s,y)
`

func TestPointerElementLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceLoanProgram+`
	p:=s[0]
	p=s[1]
	if *p!=2{return}
	a:=s[0]
	b:=s[1]
	both(a,b)
	s[1]=cell(8)
	for i:=range 4096 {
		q:=cell(i)
		s=append(s,q)
	}
	add(a)
	if len(s)!=4098 || *a!=4{return}
	s[0]=cell(10)
	both(s[0],s[1])
	for i:=range s{
		p:=s[i]
		add(p)
		if i==0 && *p!=19{return}
		s[i]=cell(i)
	}
	if *s[1]==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerElementLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"live after initializer", "p:=s[0];s[0]=cell(*p);add(p)"},
		{"live on next iteration", "p:=s[0];for range 2{s[0]=cell(*p)}"},
		{"overlapping initializer", "p:=s[0];s[0]=cell(*p+*changed(s[0]));add(p)"},
		{"nested conflict", "p:=s[0];s=append(s,changed(s[0]));add(p)"},
		{"borrow result", "s=append(s,alias(s[0]))"},
		{"append borrowed", "s=append(s,s[0])"},
		{"replace with live alias", "p:=s[0];q:=new(int);s[0]=q;add(p)"},
		{"replace with deferred source", "q:=new(int);defer add(q);s[1]=q"},
		{"replace after move", "q:=new(int);s[1]=q;add(q)"},
		{"replace", "p:=s[0];s[0]=cell(3);add(p)"},
		{"same slot", "p:=s[1];q:=s[1];both(p,q)"},
		{"unknown", "for i:=range s{p:=s[i];s[0]=cell(i);add(p)}"},
		{"range", "for _,v:=range s{p:=s[1];both(v,p)}"},
		{"join", "p:=s[0];if len(s)>1{s[0]=cell(2)};add(p)"},
		{"backedge", "p:=s[0];for range 2{add(p);s[0]=cell(2)}"},
		{"defer", "p:=s[0];defer add(p);s[0]=cell(2)"},
		{"capture", "p:=s[0];f:=func(){add(p)};s[0]=cell(2);f()"},
		{"transfer", "p:=s[0];s=append(s,p)"},
		{"duplicate", "p:=s[0];both(p,s[0])"},
		{"relay", "p:=s[0];c:=make(chan *int,1);c<-p"},
		{"replacement after reassignment", "p:=s[0];p=s[1];s[1]=cell(1);add(p)"},
		{"out of bounds", "p:=s[2];add(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceLoanProgram+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestPointerSliceInline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item struct{x,y int}
func value(p *int)int{*p++;return *p}
func cell(v int)*int{p:=new(int);*p=v;return p}
func main(){
	var a []*item
	var entries []*int
	entries=append(entries,new(int))
	p:=entries[0]
	for i:=range 4096{
		a=append(a,&item{y:value(p),x:value(p)})
		entries=append(entries,cell(i))
	}
	if *p!=8192{return}
	for i,q:=range a{
		if q.y!=2*i+1||q.x!=2*i+2{return}
	}
	for i,q:=range entries{if i>0&&*q!=i-1{return}}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPointerElementOverwrite(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item struct{x,y int}
func inc(p *int)int{*p++;return *p}
func main(){
	var a []*item
	a=append(a,&item{2,7})
	a=append(a,&item{4,9})
	n:=new(int)
	a[inc(n)&1]=&item{y:inc(n),x:inc(n)}
	if *n!=3||a[1].x!=3||a[1].y!=2{return}
	a[0]=&item{x:a[0].y,y:a[0].x}
	if a[0].x!=7||a[0].y!=2{return}
	for i:=range a{
		a[i]=&item{x:i+10}
		if a[i].y!=0||a[i].x!=i+10{return}
		a[i]=new(item)
		if a[i].x!=0||a[i].y!=0{return}
	}
	var nums []*int
	nums=append(nums,new(int))
	*nums[0]=27
	nums[0]=new(int)
	if *nums[0]==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPointerSlicePrefixes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell(i int)*int{p:=new(int);*p=i;return p}
func main(){
	s:=make([]*int,0,5)
	if cap(s)!=5{return}
	s=append(s,cell(1))
	s=append(s,cell(2))
	s=append(s,cell(3))
	s=s[:len(s)-1]
	if *s[1]!=2||cap(s)!=5{return}
	s=s[0:1]
	if *s[0]!=1||cap(s)!=5{return}
	for i:=range 4096{s=append(s,cell(i))}
	n:=cap(s)
	for len(s)>0{
		s=s[:len(s)-1]
	}
	if len(s)!=0||cap(s)!=n{return}
	for i:=range 1024{
		s=append(s,cell(i))
		s=s[:0]
	}
	s=append(s,new(int))
	if *s[0]==0&&cap(s)==n{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPointerSliceLastUseInStore(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceLoanProgram+`
	for i:=range s{
		p:=s[i]
		s[i]=changed(p)
	}
	q:=s[0]
	s[*q&1]=cell(*q+40)
	if *s[0]==42&&*s[1]==3{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestIndexedPointerLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceLoanProgram+`
 s=append(s,cell(3),cell(4),cell(5),cell(6),cell(7),cell(8))
 for i:=range 64{
  a:=s[i&3]
  b:=s[4+(i&3)]
  both(a,b)
  s[(i&12)>>2+4]=cell(i)
  add(a)
 }
 total:=0
 for i:=range 4{total+=*s[i]}
 if total==1798{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestIndexedPointerLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same", `p:=s[i&3];s[3]=cell(i);add(p)`},
		{"touch", `p:=s[i&3];s[3+(i&1)]=cell(i);add(p)`},
		{"rebind", `p:=s[i&3];i++;s[i&1]=cell(i);add(p)`},
		{"same call", `both(s[(i&12)>>2],s[3])`},
		{"wrap", `p:=s[uint8(i)&7+252];s[0]=cell(i);add(p)`},
		{"negative", `p:=s[int8(i)&7+124];s[0]=cell(i);add(p)`},
		{"backedge", `p:=s[i&3];for range 2{add(p);s[i&1]=cell(i)}`},
		{"truncated", `p:=s[i&3];s=s[:1];add(p)`},
		{"loose", `p:=s[i&15];add(p)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceLoanProgram+`
 s=append(s,cell(3),cell(4),cell(5),cell(6),cell(7),cell(8))
 for i:=range 64{`+tc.body+`}
}`)
			rejectProfiles(t, dir)
		})
	}
}

// Lowering saves the cut in a temporary before draining the tail. The
// saved length must not turn the drain into an observation of capacity.
func TestPointerSliceDrainInLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func drain[T ~int|~uint8](x T,n int)T{
 var sum T
 for i:=range n {
  var stack []*T
  stack=append(stack,new(x),new(T(i)))
  for len(stack)>0 {
   sum+=*stack[len(stack)-1]
   stack=stack[:len(stack)-1]
  }
 }
 return sum
}
func main(){println(drain(7,4),drain(uint8(255),3))}`)
	checkProfiles(t, dir, "34 0\n")
}
