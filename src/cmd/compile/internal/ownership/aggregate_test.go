// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const tree = `package main
type node struct{ value int; left,right *node; data *int }
func condition()bool{return false}
func cell(x int)*int{p:=new(int);*p=x;return p}
func add(p *int){*p++}
`

func TestRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func own(b bool)*int{
	p:=new(node)
	p.left=new(node)
	p.right=new(node)
	p.left.right=new(node)
	p.left.value=1
	add(&p.left.value)
	p.right.value=4
	p.left.right.value=p.left.value+p.right.value
	p.data=cell(p.value)
	p.left.data=cell(p.left.value)
	p.right.data=cell(p.right.value)
	p.left.right.data=new(int)
	*p.left.right.data=p.left.right.value
	for range 5{
		add(p.left.data)
		p.right.data=cell(*p.right.data+1)
	}
	if b{return p.left.data}
	p.data=cell(*p.right.data+*p.left.right.data)
	return p.data
}
func main(){
	p:=own(true)
	q:=own(false)
	if *p==7 && *q==15{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecordDeferredGeneration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func check(x *int, want int){if *x==want{println("ok")}}
func main(){
	p:=new(node)
	p.data=cell(1)
	defer check(p.data,2)
	defer add(p.data)
	p.data=cell(3)
	defer check(p.data,3)
	if *p.data==3{println("replaced")}
}`)
	checkProfiles(t, dir, "replaced\nok\nok\n")
}

// The first defer saves the original address. A later conditional store
// may replace the field, but add still updates the original allocation.
func TestRecordConditionalDefer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func check(x *int, want int){if *x==want{println("ok")}}
func work(replace bool){
	p:=new(node)
	p.data=cell(1)
	defer check(p.data,2)
	defer add(p.data)
	if replace { p.data=cell(3) }
	if replace {
		defer check(p.data,3)
	} else {
		defer check(p.data,1)
	}
}
func main(){work(false);work(true)}
`)
	checkProfiles(t, dir, "ok\nok\nok\nok\n")
}

// Replacing a pointer leaves the old scalar live through its loan.
// Storing into the pointee must instead update the same scalar.
func TestRecordProjectedLoan(t *testing.T) {
	for _, tc := range []struct{ name, store, want string }{
		{"replace", "p.left=new(node)", "2 0\n"},
		{"overwrite", "*p.left=node{value:3}", "4 4\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+`func main(){
                p:=new(node)
                p.left=&node{value:1}
                q:=&p.left.value
                `+tc.store+`
                add(q)
                println(*q,p.left.value)
            }`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"cycle", "p.left=p"},
		{"deep cycle", "p.left=new(node);p.left.right=p"},
		{"child cycle", "p.left=new(node);p.left.right=new(node);p.left.right.left=p.left"},
		{"duplicate", "p.left=new(node);p.right=p.left;_=p.left.value"},
		{"source", "q:=p;q.value++;p.value++"},
		{"capture moved", "q:=p;q.value++;func(){p.value++}()"},
		{"conditional move", "p.left=new(node);if condition(){p.right=p.left};_=p.left.value"},
		{"overwrite source", "p.left=new(node);p.right=new(node);p.right=p.left;_=p.left.value"},
		{"missing", "q:=p.left;_=q.value"},
		{"consumed", "p.left=&node{data:cell(1)};c:=make(chan *int,1);c<-p.left.data;q:=p.left;_=*q.data"},
		{"first store reads nil", "p.left=&node{value:p.left.value}"},
		{"refill reads moved", "q:=p;p=&node{value:p.value};_=q.value"},
		{"nested refill reads moved", "p.left=new(node);q:=p.left;p.left=&node{right:&node{value:p.left.value}};_=q.value"},
		{"uninitialized", "_=p.left.value"},
		{"nil leaf", "_=*p.data"},
		{"alias", "p.left=new(node);q:=p.left;q.value=1;_=p.left.value"},
		{"capture", "f:=func(){p.value++};f()"},
		{"hidden", "if condition(){p.left=new(node)};_=p.left.value"},
		{"conditional", "if condition(){p.data=cell(1)};_=*p.data"},
		{"defer after leaf replacement", "p.left=&node{data:cell(1)};defer add(p.left.data);p.left=new(node);defer add(p.left.data)"},
		{"defer after parent replacement", "p.left=&node{data:cell(1)};defer add(p.left.data);p=new(node);defer add(p.left.data)"},
		{"lost leaf", "p.left=&node{data:cell(1)};p.left=new(node);_=*p.left.data"},
		{"overwritten path", "p.left=&node{data:cell(1)};p=p.left;_=p.left.value"},
		{"concurrent projected loan", "p.left=&node{value:1};q:=&p.left.value;p.left=new(node);go add(q);add(q)"},
		{"late field read", "p.left=new(node);p.left.data=cell(1);q:=p.left.data;p.left=new(node);add(q);_=*p.left.data"},
		{"double move", "p.data=cell(1);p=&node{data:p.data,left:&node{data:p.data}};add(p.data);add(p.left.data)"},
		{"transfer", "p.data=cell(1);c:=make(chan *int,1);c<-p.data;_=*p.data"},
		{"conditional pinned transfer", "p.right=new(node);p.data=cell(1);defer add(p.data);if condition(){p.right.data=p.data;add(p.right.data)}"},
		{"conflict", "p.data=cell(1);q:=p.data;p.data=cell(*p.data);add(q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){p:=new(node);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestAggregateElements(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
type pair struct{items [3]*int; total int}
type group struct{kids [2]pair; root *node}
func take(b bool)*int{
	a:=[5]*int{2:cell(4),cell(7),0:cell(1)}
	a[2],a[3]=a[3],a[2]
	if b{return a[2]}
	c:=make(chan *int,1)
	c<-a[0]
	p:=<-c
	return cell(*a[3]+*p)
}
func main(){
	var a [8]*int
	a[3]=take(true)
	a[5]=take(false)
	p:=new([4]*int)
	p[2]=cell(11)
	add(p[2])
	t:=group{kids:[2]pair{1:{items:[3]*int{2:cell(5)},total:1}},root:&node{data:cell(6)}}
	t.kids[0].items[1]=cell(8)
	t.kids[0].total=*t.kids[1].items[2]+t.kids[1].total
	if *a[3]==7 && *a[5]==5 && *p[2]==12 && *t.kids[0].items[1]==8 && t.kids[0].total==6 && *t.root.data==6{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestAggregateElementReject(t *testing.T) {
	dir := setup(t)
	for _, code := range []string{
		"var a [2]*int;_=*a[0]",
		"var p *int;if condition(){p=cell(1)};_=*p",
		"var p *int;switch condition(){case true:p=cell(1)};add(p)",
		"var p *int;switch condition(){case true:if condition(){break};p=cell(2);default:p=cell(3)};add(p)",
		"var p *int;for condition(){p=cell(1)};add(p)",
		"var p *int;p=cell(*p)",
		"var p *int;p,p=p,cell(2)",
		"var p *int;p=cell(1);if condition(){q:=cell(9);q=p;add(q)};add(p)",
		"p:=cell(1);if condition(){defer add(p)};q:=cell(2);q=p;add(q)",
		"var p *int;if condition(){p=cell(1)}else{p=cell(2)};q:=p;p=cell(*p);add(q)",
		"var p *int;p=cell(1);f:=func(){add(p)};f()",
		"var p *int;if condition(){p=cell(1)}else{p=cell(2)};c:=make(chan *int,1);c<-p;add(p)",
		"var a [2]*int;if condition(){a[0]=cell(1)};_=*a[0]",
		"a:=[2]*int{cell(1)};i:=0;add(&i);_=*a[i]",
		"a:=[2]*int{cell(1)};i:=1;if condition(){i=2};a[i]=cell(2);_=*a[0]",
		"a:=[2]*int{cell(1)};b:=a;_=*b[0];_=*a[0]",
		"a:=[2]*int{cell(1)};b:=a[:];_=*b[0]",
		"a:=[2]*int{cell(1)};f:=func(){add(a[0])};f()",
		"a:=[2]*int{cell(1)};c:=make(chan *int,1);c<-a[0];_=*a[0]",
		"p:=cell(1);a:=[2]*int{p,p};c:=make(chan *int,2);c<-a[0];c<-a[1]",
		"a:=[2]*int{cell(1),cell(2)};p:=a[0];a[0]=cell(*a[0]);add(p)",
		"p:=new([2]*int);p[0]=cell(1);q:=p;q[1]=cell(2);_=*p[0]",
	} {
		write(t, dir, "main.go", tree+"func main(){"+code+"}")
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary %s: %v %s", code, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("expected rejection of %s: %v %s", code, err, out)
		}
	}
}

func TestAggregateJoin(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func build(n int)*int{
	var p *int
	var a [2]*int
	var r node
	if n<2 {
		if n==0{a[0]=new(int)}else{a[0]=cell(n)}
	}else{a[0]=cell(n)}
	switch n{
	case 0: p=cell(10)
	case 1: p=cell(11);break
	case 2: p=cell(12)
	default: return a[0]
	}
	if n==2{r.data=cell(20)}
	r.data=cell(*p+*a[0])
	return r.data
}
func main(){
	var a *int
	a=cell(0)
	if condition(){v:=a;add(v)}
	add(a)
	p:=build(0)
	q:=build(1)
	r:=build(2)
	s:=build(3)
	if *a==1 && *p==10 && *q==12 && *r==14 && *s==3{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestOwnerJoin(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func check(b bool) int{
	var p,q *int
	var a [3]*int
	if b {p,q=cell(1),cell(2);a[0],a[2]=cell(2),cell(5)}else{p,q=cell(2),cell(1);a[0],a[2]=cell(5),cell(2)}
	if *a[0]+*a[2]!=7{return 0}
	if b{v:=p;add(v)}
	p=cell(3)
	var r *int
	r,r=cell(8),cell(5)
	return *p+*q+*r
}
func main(){if check(true)==10 && check(false)==9{println("pass")}}
`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecordSubtree(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func take(b bool)*int {
	p:=&node{left:&node{value:4,right:&node{data:cell(7)}}}
	q:=p.left
	p.left=&node{data:cell(2)}
	p.right=q
	add(p.right.right.data)
	var a [4]*node
	a[2]=p.right.right
	p.right.right=p.left
	a[0]=p
	z:=a[2]
	if b {return z.data}
	return cell(*a[0].right.right.data+a[0].right.value)
}
func main(){
	p:=new([2]*int)
	p[0]=cell(1)
	q:=p
	q[1]=cell(3)
	p=new([2]*int)
	p[1]=cell(8)
	z:=p
	p=q
	x:=take(true)
	y:=take(false)
	if *x==8 && *y==6 && *p[0]+*p[1]==4 && *z[1]==8 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecordGenericTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type node[T ~int|~uint16] struct { next *node[T]; key T; weight *T }
func Sum[T ~int|~uint16](x,y T) T {
	head:=&node[T]{key:x, next:&node[T]{key:y, weight:new(T)}}
	*head.next.weight=x
	second:=head.next
	var table [2]*node[T]
	table[1]=second
	return head.key+table[1].key+*table[1].weight
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type ID uint16
type Count int
func main(){
	if leaf.Sum(Count(-4), 11)==3 && leaf.Sum(ID(65535), ID(4))==2 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecordReplacement(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", `p.left=new(node);p.left.data=cell(1);p.left=new(node);if p.left.value==0{println("pass")}`},
		{"siblings", `p.left=new(node);p.right=new(node);p.left.value=12;p.right=p.left;if p.right.value==12{println("pass")}`},
		{"self", `p.left=&node{data:cell(8)};p.left=p.left;p=p;if *p.left.data==8{println("pass")}`},
		{"operand order", `p.data=cell(17);p=&node{value:*p.data,left:&node{data:cell(*p.data+1)},data:cell(*p.data+2)};if p.value==17 && *p.left.data==18 && *p.data==19{println("pass")}`},
		{"take leaf", `p.left=new(node);p.left.data=cell(1);q:=p.left.data;p.left=new(node);add(q);if *q==2{println("pass")}`},
		{"rehome", `p.data=cell(17);p=&node{left:&node{data:p.data}};if *p.left.data==17{println("pass")}`},
		{"move and read", `p.left=&node{data:cell(9)};q:=p.left.data;p.left=&node{value:*q};add(q);if *q+p.left.value==19{println("pass")}`},
		{"last loan", `p.left=&node{data:cell(7)};q:=p.left.data;add(q);p.left=&node{value:*p.left.data};if p.left.value==8{println("pass")}`},
		{"array", `var a [3]*node;a[1]=&node{data:cell(9)};p.data=cell(3);a[1]=p;if *a[1].data==3{println("pass")}`},
		{"inner iteration", `p.value=0;for i:=range 97{q:=&node{data:cell(i)};q=&node{value:*q.data};p.value+=q.value};if p.value==97*48{println("pass")}`},
		{"live leaf", `p.left=&node{data:cell(13)};p.right=&node{data:cell(7)};q:=p.left;p=&node{value:*p.right.data};if *q.data+p.value==20{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){p:=new(node);"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}
