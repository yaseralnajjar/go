// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node struct{value int;next *Node}
func stack(n int)bool{
	var head *Node
	for i:=range n{head=&Node{value:i,next:head}}
	for head!=nil{
		n--
		if head.value!=n{return false}
		head=head.next
	}
	return n==0
}
func main(){if stack(0)&&stack(1)&&stack(100000){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainUpdates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Link struct{ next *Link; tag bool }
type Entry[T any] struct{ value T; next *Entry[T] }
func change(n int)bool{
	var a *Link
	var b *Entry[int]
	for i:=range n {
		a=&Link{next:a,tag:i%2==0}
		b=&Entry[int]{i,b}
	}
	for b!=nil{
		b.value++
		if a!=nil{
			if a.tag!=(b.value%2==1){return false}
			a=a.next
		}else{return false}
		b=b.next
	}
	a=&Link{next:a}
	if a!=nil {if a.tag{return false}}else{return false}
	a=nil
	b=&Entry[int]{next:b,value:1}
	if b!=nil {b=&Entry[int]{next:b,value:b.value+2}}
	if b!=nil {return a==nil && b.value==3}
	return false
}
func main(){if change(1024)&&change(0){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"empty", "_=h.value"},
		{"unguarded pop", "h=h.next"},
		{"cycle", "if h!=nil{h.next=h}"},
		{"retain", "p:=h;h=h.next;_=p"},
		{"interior", "if h!=nil{use(&h.value)}"},
		{"escape", "defer func(){_=h}()"},
		{"different root", "var b *Node;h=&Node{next:b};_=h"},
		{"second pop", "for h!=nil{h=h.next;h=h.next}"},
		{"nested selector", "if h!=nil{_=h.next.value}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\ntype Node struct{value int;next *Node}\nfunc use(*int){}\nfunc run(n int){var h *Node;for i:=range n{h=&Node{i,h}};"+tc.code+"}\nfunc main(){run(0)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

// Compute the reference with a slice in the test process. The program
// under test uses a recursive type and reports a digest of every top.
func TestChainHistory(t *testing.T) {
	const steps = 1 << 18
	var values []uint64
	x, hash := uint64(1), uint64(0)
	for range steps {
		x = x*6364136223846793005 + 1
		switch {
		case x>>56 == 0:
			values = values[:0]
		case x>>63 == 1:
			values = append(values, x)
		case len(values) > 0:
			values = values[:len(values)-1]
		}
		hash *= 16777619
		if n := len(values); n != 0 {
			hash ^= values[n-1]
		}
	}
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
type Node struct{value uint64;next *Node}
func main(){
	var h *Node
	x,hash:=uint64(1),uint64(0)
	for range %d{
		x=x*6364136223846793005+1
		if x>>56==0{h=nil}else if x>>63==1{h=&Node{x,h}}else if h!=nil{h=h.next}
		hash*=16777619
		if h!=nil{hash^=h.value}
	}
	if hash==%d{println("ok")}
}`, steps, hash))
	checkProfiles(t, dir, "ok\n")
}

func TestChainFields(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node[T any]struct{ code byte; next *Node[T]; value T; odd bool }
func run(n int) bool{
	var h *Node[int64]
	for i:=range n{h=&Node[int64]{odd:i%2==1,value:int64(i),next:h,code:byte(i)}}
	for h!=nil{
		n--
		if h.code!=byte(n)||h.value!=int64(n)||h.odd!=(n%2==1){return false}
		h.code++
		h.value+=3
		h.odd=!h.odd
		if h.code!=byte(n+1)||h.value!=int64(n+3)||h.odd!=(n%2==0){return false}
		h=h.next
	}
	return n==0
}
func main(){if run(0)&&run(1)&&run(1025)&&run(65537){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainPushOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item struct{x,y,z byte;next *item}
var seq int
func value(v byte)byte{seq=seq*10+int(v);return v}
func main(){
	var h *item
	h=&item{z:value(3),next:h,x:value(1),y:value(2)}
	if h!=nil {h=&item{y:h.z,x:h.y,z:h.x,next:h}}else{return}
	if h!=nil{if h.x!=2||h.y!=3||h.z!=1{return};h=h.next}else{return}
	if h!=nil{if h.x!=1||h.y!=2||h.z!=3{return}}else{return}
	h=nil
	h=&item{next:h}
	if h!=nil&&h.x==0&&h.y==0&&h.z==0&&seq==312{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainFieldReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unguarded", "_=h.x"},
		{"stale link", "if h!=nil{old:=h;h=h.next;_=old.next}"},
		{"retained", "if h!=nil{p:=&h.x;h=h.next;_=*p}"},
		{"cycle", "if h!=nil{h.next=h}"},
		{"skip", "if h!=nil{h=h.next.next}"},
		{"alias", "var q *pair;q=h;_=q"},
		{"different head", "var q *pair;h=&pair{next:q,x:1}"},
		{"post pop", "if h!=nil{h=h.next;_=h.y}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{x int;next *pair;y bool}
func run(n int){
	var h *pair
	for i:=range n{h=&pair{i,h,true}}
	`+tc.body+`
}
func main(){run(0)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestChainTraversal(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{x int;next *node; mark bool}
func scan(n int)bool{
	var h *node
	for i:=range n{h=&node{x:i,next:h}}
	left:=n
	for p:=h;p!=nil;p=p.next{
		left--
		if p.x!=left{return false}
		if p.x%2==0{continue}
		p.mark=true
		p.x++
	}
	if left!=0{return false}
	for p:=h;p!=nil;p=p.next{
		if p.x%2!=0{return false}
		if p.mark {break}
	}
	h=&node{next:h,x:99}
	if h!=nil {if h.x!=99{return false};h=h.next}
	for h!=nil{
		n--
		if h.mark!=(n%2!=0)||h.x!=n+n%2{return false}
		h=h.next
	}
	return n==0
}
func main(){if scan(0)&&scan(1)&&scan(3)&&scan(65536){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestWorkerChainTraversal(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{n int; next *node}
func work(c chan int,n int){
	var h *node
	for i:=range n{h=&node{i,h}}
	sum:=0
	for p:=h;p!=nil;p=p.next{sum+=p.n}
	for p:=h;p!=nil;p=p.next{sum-=p.n}
	if h!=nil{sum+=h.n}
	c<-sum
}
func main(){c:=make(chan int);go work(c,500);go work(c,400);a:= <-c;b:= <-c;if a+b==898{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainTraversalReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"redirect cursor", "q:=p;q=q.next;_=q.x"},
		{"change cursor", "p=p.next"},
		{"change link", "p.next=nil"},
		{"cycle", "p.next=p"},
		{"read link", "_=p.next.x"},
		{"retain field", "q:=&p.x;*q=7"},
		{"capture", "func(){p.x++}()"},
		{"defer", "defer func(){_=p.x}()"},
		{"replace head", "h=&node{next:h}"},
		{"pop head", "h=h.next"},
		{"clear", "h=nil"},
		{"nested", "for q:=p;q!=nil;q=q.next{_=q.x}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type node struct{x int;y int;next *node}
func run(n int){
	var h *node
	for i:=range n{h=&node{i,i,h}}
	for p:=h;p!=nil;p=p.next{`+tc.body+`}
}
func main(){run(3)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestChainDetach(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{x,y int; next *node}
func main(){
	var h *node
	for i:=range 65536{h=&node{i,-i,h}}
	left:=65536
	for h!=nil{
		old:=h
		h=h.next
		left--
		if old.x!=left||old.y!=-left{return}
		old.x++
		h=&node{old.x,old.y,h}
		if h!=nil{if h.x!=left+1{return};h=h.next}else{return}
	}
	if left==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestChainLiteral(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"literal owners", `type Value struct{ n int };type Link struct{ value *Value; next *Link }
var n=3
func inc()int{n++;return n}
func main(){
h:=&Link{&Value{n}, &Link{&Value{n}, &Link{&Value{inc()},nil}}}
for h!=nil{println(h.value.n);h=h.next}
}`, "4\n4\n4\n"},
		{"initialized owners", `type Link struct{ value *int; next *Link }
var n=3
func inc()int{n++;return n}
func main(){
h:=&Link{new(n), &Link{new(n), &Link{new(inc()),nil}}}
for h!=nil{println(*h.value);h=h.next}
}`, "3\n3\n4\n"},
		{"late reads", `type Link struct{ value int; next *Link; tag int }
var n=3
func inc()int{n++;return n}
func main(){
h:=&Link{n, &Link{n, &Link{n,nil,inc()}, inc()}, n}
for h!=nil{println(h.value,h.tag);h=h.next}
}`, "5 5\n5 5\n5 4\n"},
		{"zero", `type Node struct{n int;next *Node}
func main(){h:=&Node{};if h!=nil&&h.n==0{println("ok")}}`, "ok\n"},
		{"next", `type Node struct{n int;next *Node}
func main(){var h *Node=&Node{1,&Node{2,&Node{3,nil}}};n:=0;for h!=nil{n=10*n+h.n;h=h.next};println(n)}`, "123\n"},
		{"keyed", `type Node struct{n int;next *Node;b int}
func mark(i int)int{println(i);return i}
func main(){
	h:=&Node{b:mark(1),next:&Node{n:mark(2),next:&Node{n:mark(3)},b:mark(4)},n:mark(5)}
	for h!=nil{println(h.n,h.b);h=h.next}
}`, "1\n2\n3\n4\n5\n5 1\n2 4\n3 0\n"},
		{"owners", `type Node struct{n *int;next *Node}
func main(){h:=&Node{new(1),&Node{new(2),nil}};h=&Node{new(3),h};for h!=nil{println(*h.n);h=h.next}}`, "3\n1\n2\n"},
		{"generic", `type Node[T any] struct{n T;next *Node[T]}
func main(){h:=&Node[int]{n:2,next:&Node[int]{n:1}};for p:=h;p!=nil;p=p.next{println(p.n)}}`, "2\n1\n"},
		{"nil", `type Node struct{n int;next *Node}
func main(){var h *Node=nil;h=&Node{1,h};if h!=nil{println(h.n)}}`, "1\n"},
		{"multiple", `type Node struct{n int;next *Node}
func main(){a:=&Node{n:1};b:=&Node{n:2};if a!=nil&&b!=nil{println(a.n+b.n)}}`, "3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestChainLiteralReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"existing suffix", `a:=&Node{n:new(1)};h:=&Node{new(2),a};_=h==nil`},
		{"move twice", `p:=new(1);h:=&Node{p,&Node{p,nil}};_=h==nil`},
		{"use after move", `p:=new(1);h:=&Node{p,nil};*p++;_=h==nil`},
		{"borrowed", `x:=1;h:=&Node{&x,nil};_=h==nil`},
		{"nil leaf", `h:=&Node{new(1),&Node{}};_=h==nil`},
		{"capture", `h:=&Node{new(1),nil};defer func(){_=h==nil}()`},
		{"interior", `h:=&Node{new(1),nil};if h!=nil{p:=&h.n;_=*p}`},
		{"cycle", `h:=&Node{new(1),nil};if h!=nil{h.next=h}`},
		{"shared replacement", `h:=&Node{new(1),nil};q:=h;h=&Node{new(2),nil};_=q==nil;_=h==nil`},
		{"old tail", `h:=&Node{new(1),nil};if h!=nil{h=&Node{new(2),&Node{new(3),h.next}}}`},
		{"replace borrowed", `h:=&Node{new(1),nil};if h!=nil{p:=h.n;h=&Node{new(2),nil};println(*p)}`},
		{"reuse payload", `h:=&Node{new(1),nil};if h!=nil{h=&Node{new(2),&Node{h.n,h}}}`},
		{"duplicate prefix", `var h *Node;p:=new(1);h=&Node{p,&Node{p,h}}`},
		{"foreign prefix", `var h,b *Node;h=&Node{new(2),&Node{new(3),b}};_=h==nil`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\ntype Node struct{n *int;next *Node}\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Vary the position of a global read, a call that changes it, and the
// recursive link independently at each level. Compare the full trace
// with the same Go compiler and optimization settings.
func TestChainLiteralOrder(t *testing.T) {
	var src, main strings.Builder
	src.WriteString(`package main
type link struct{a,b int;next *link}
var seq int
func mark(i int)int{seq=seq*10+i;return seq}
`)
	orders := [...]string{"abn", "anb", "ban", "bna", "nab", "nba"}
	const count = 6 * 6 * 6
	for i := range count {
		literal := "nil"
		k := i
		for depth := 3; depth > 0; depth-- {
			fields := make([]string, 0, 3)
			for _, name := range orders[k%len(orders)] {
				switch name {
				case 'a':
					fields = append(fields, fmt.Sprintf("a:mark(%d)", depth))
				case 'b':
					fields = append(fields, "b:seq")
				case 'n':
					fields = append(fields, "next:"+literal)
				}
			}
			literal = "&link{" + strings.Join(fields, ",") + "}"
			k /= len(orders)
		}
		fmt.Fprintf(&src, "func test%d(){seq=0;h:=%s;for h!=nil{println(h.a,h.b);h=h.next}}\n", i, literal)
		fmt.Fprintf(&main, "test%d()\n", i)
	}
	dir := setup(t)
	write(t, dir, "main.go", src.String()+"func main(){\n"+main.String()+"}\n")
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		if got := compareAppendOutput(t, dir, flags...); strings.Count(got, "\n") != 3*count {
			t.Fatalf("incomplete trace: %q", got)
		}
	}
}

func TestChainMixedOrder(t *testing.T) {
	for _, tc := range []struct{ name, expr string }{
		{"zero after", `&Node{&T{1},&Node{new(T),nil}}`},
		{"zero before", `&Node{new(T),&Node{&T{1},nil}}`},
		{"read before", `&Node{&T{seq},&Node{makeT(2),nil}}`},
		{"read after", `&Node{makeT(2),&Node{&T{seq},nil}}`},
		{"nested first", `&Node{next:&Node{makeT(3),nil},n:&T{mark(4)}}`},
		{"multiple", `&Node{&T{seq},&Node{makeT(2),&Node{makeT(3),&Node{&T{mark(4)},nil}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", chainEffects+`func main(){
				seq=1
				h:=`+tc.expr+`
				for h!=nil{println(h.n.value);h=h.next}
				println(seq)
			}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

const chainEffects = `package main
type T struct{value int}
type Node struct{n *T;next *Node}
var seq int
func mark(i int)int{seq=seq*10+i;return seq}
func makeT(i int)*T{p:=new(T);p.value=mark(i);return p}
`

func TestChainLiteralRejectMixedOrder(t *testing.T) {
	for _, expr := range []string{
		`&Node{&T{mark(1)},&Node{makeT(2),nil}}`,
		`&Node{next:&Node{&T{mark(1)},nil},n:new(T{mark(2)})}`,
	} {
		dir := setup(t)
		write(t, dir, "main.go", chainEffects+`func main(){h:=`+expr+`;if h!=nil{println(h.n.value)}}`)
		rejectProfiles(t, dir)
	}
}

func TestChainReplace(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"extend", `for i:=range 4096{h=&Node{new(2*i+1),&Node{new(2*i),h}}}`},
		{"replace", `for i:=range 128{h=&Node{new(i),&Node{n:new(-i)}}}`},
		{"conditional", `for i:=range 512{if i%31==0{h=&Node{new(i),nil}}else{h=&Node{new(i),&Node{new(-i),h}}}}`},
		{"old payload", `h=&Node{new(7),nil};if h!=nil{h=&Node{new(*h.n+1),&Node{new(*h.n+2),h}}}`},
		{"replace from old", `h=&Node{new(7),nil};if h!=nil{h=&Node{n:new(*h.n+1)}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Node struct{n *int;next *Node}
func main(){
	var h *Node
	`+tc.body+`
	n, sum:=0,0
	for h!=nil{n++;sum=sum*31+*h.n;h=h.next}
	println(n,sum)
}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

func TestChainInline(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"computed", `var h *node
   for i:=range 2048{h=&node{new(i*7),&node{new(i^5),h}}}
   for h!=nil{sum=sum*31+*h.n;h=h.next}`},
		{"fresh snapshot", `v:=3
   h:=&node{new(v),&node{new(v+1),nil}}
   v=9
   h=&node{new(v),h}
   for nil!=h{sum=sum*31+*h.n;h=h.next}`},
		{"mixed", `a:=&node{new(1),nil}
   b:=&node{new(2),nil}
   for a!=nil{sum=sum*31+*a.n;a=a.next}
   for b!=nil{old:=b;b=b.next;sum=sum*31+*old.n}`},
		{"ordered effects", `h:=&node{new(step(2)),&node{new(step(3)),nil}}
   for h!=nil{sum=sum*31+*h.n;h=h.next}`},
		{"named", `var h *named
   for i:=range 256 {x:=word(i);h=&named{new(x),h}}
   for h!=nil{sum=sum*31+int(*h.n+1);h=h.next}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type word uint16
type node struct{n *int; next *node}
type named struct{n *word; next *named}
func step(i int)int{println(i);return i}
func main(){
 sum:=0
 `+tc.body+`
 println(sum)
}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}
