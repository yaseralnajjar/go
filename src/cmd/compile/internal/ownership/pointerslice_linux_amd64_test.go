// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Each payload has its own mapping. Both growth and cancellation must
// preserve exactly one release per payload, in reverse insertion order.
func TestPointerSliceRelease(t *testing.T) {
	const declarations = `package main
type page [2048]int
//go:noinline
func makePage(i int)*page{p:=new(page);p[0]=i;return p}
`
	const buildList = `var a []*page
	for i:=range 5{p:=makePage(i);a=append(a,p)}
	`
	const pair = `var a []*page
	a=append(a,makePage(1))
	a=append(a,makePage(2))
	`
	for _, tc := range []struct{ name, body, want string }{
		// The borrow keeps a alive through the acquisition of b. The
		// complete drop of a then precedes the acquisition of c.
		{"interleaved", `func main(){
	var a []*page
	a=append(a,makePage(1))
	q:=a[0]
	var b []*page
	b=append(b,makePage(2))
	sum:=q[0]
	var c []*page
	c=append(c,makePage(3))
	sum+=b[0][0]
	if sum+c[0][0]==6{println("pass")}
}`, "1 2 -1 3 -2 write -3"},
		{"live across wait", `func run(c chan int){` + buildList + `c<-len(a);<-c;if len(a)>0{println(a[0][0])}}
func main(){c:=make(chan int);go run(c);if <-c==5{println("pass")}}`, "A B 1 2 3 4 5 write -5 -4 -3 -2 -1 -B -A"},
		{"swap", `func main(){s:=[]*page{makePage(1),makePage(2),makePage(3)};s[0],s[2]=s[2],s[0];s=s[:2];if s[0][0]==3{println("pass")}}`, "1 2 3 -1 write -2 -3"},
		{"swap panic", `func run(){s:=[]*page{makePage(1),makePage(2),makePage(3)};s[0],s[2]=s[2],s[0];panic(s[1][0])}
func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 3 -1 -2 -3 write"},
		{"swap cancellation", `func run(c chan int){s:=[]*page{makePage(1),makePage(2)};s[0],s[1]=s[1],s[0];c<-s[0][0];<-c}
func main(){c:=make(chan int);go run(c);if <-c==2{println("pass")}}`, "A B 1 2 -1 -2 write -B -A"},
		{"keyed literal", `func main(){s:=[]*page{2:makePage(1),0:makePage(2),makePage(3)};if s[2][0]==1 && s[0][0]==2{println("pass")}}`, "1 2 3 write -1 -3 -2"},
		{"keyed rollback", `func fail()*page{p:=makePage(3);if p[0]==3{panic(3)};return p}
func run(){s:=[]*page{2:makePage(1),0:makePage(2),fail()};_=len(s)}
func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 3 -3 -2 -1 write"},
		{"batch", `func main(){var s []*page;s=append(s,makePage(1),makePage(2),makePage(3));if s[2][0]==3{println("pass")}}`, "1 2 3 write -3 -2 -1"},
		{"batch prefix", `func main(){var s []*page;s=append(s,makePage(1),makePage(2),makePage(3));s=s[:1];if s[0][0]==1{println("pass")}}`, "1 2 3 -3 -2 write -1"},
		{"batch rollback", `func fail()*page{p:=makePage(3);if p[0]==3{panic(3)};return p}
func run(){var s []*page;s=append(s,makePage(1));s=append(s,makePage(2),fail(),makePage(4))}
func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 3 -3 -2 -1 write"},
		{"batch cancellation", `func run(c chan int){var s []*page;s=append(s,makePage(1),makePage(2),makePage(3));c<-s[2][0];<-c}
func main(){c:=make(chan int);go run(c);if <-c==3{println("pass")}}`, "A B 1 2 3 -3 -2 -1 write -B -A"},
		{"saved head panic", `type node struct{v *page;next *node}
func run(){
	var h *node
	h=&node{makePage(1),h}
	h=&node{makePage(2),h}
	old:=h
	h=old.next
	h=&node{makePage(3),h}
	panic(old.v[0])
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	run()
}`, "1 2 3 -3 -1 -2 write"},
		{"chain cancellation", `type node struct{v *page;next *node}
func run(c chan int){
	var h *node
	for i:=range 5{h=&node{makePage(i),h}}
	sum:=0
	for p:=h;p!=nil;p=p.next{sum+=p.v[0]}
	c<-sum
	<-c
}
func main(){c:=make(chan int);go run(c);if <-c==10{println("pass")}}`, "A B 1 2 3 4 5 -5 -4 -3 -2 -1 write -B -A"},
		{"take break", `func main(){` + buildList + `
	for len(a)>0{
		p:=a[len(a)-1]
		a=a[:len(a)-1]
		if p[0]>2{continue}
		if p[0]==2{break}
	}
	if len(a)==2{println("pass")}
}`, "1 2 3 4 5 -5 -4 -3 write -2 -1"},
		{"take channel", `func main(){` + pair + `
	p:=a[len(a)-1]
	a=a[:len(a)-1]
	c:=make(chan *page,1)
	c<-p
	q:=<-c
	a=append(a,q)
	if a[1][0]==2{println("pass")}
}`, "1 2 write -2 -1"},
		{"take panic", `func run(){` + pair + `
	p:=a[len(a)-1]
	a=a[:len(a)-1]
	a=append(a,makePage(9))
	panic(p[0])
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	run()
}`, "1 2 3 -3 -1 -2 write"},
		{"suffix", `func main(){
	a:=make([]*page,0,4)
	a=append(a,makePage(1))
	a=append(a,makePage(2))
	a=append(a,makePage(3))
	a=a[:1]
	a=append(a,makePage(4))
	if a[1][0]==4&&cap(a)==4{println("pass")}
	a=a[:0]
}`, "1 2 3 -3 -2 4 write -4 -1"},
		{"suffix panic", `func run(){
	var a []*page
	a=append(a,makePage(1))
	a=append(a,makePage(2))
	a=a[:len(a)-1]
	a=append(a,makePage(3))
	panic(1)
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	run()
}`, "1 2 -2 3 -3 -1 write"},
		{"inline failure", `func fail(i int)*page{
	p:=makePage(i)
	if i!=0{panic(1)}
	return p
}
func run(){
	var a []*page
	a=append(a,makePage(1))
	a=append(a,fail(a[0][0]))
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	run()
}`, "1 2 -2 -1 write"},
		{"inline success", `func main(){
	var a []*page
	a=append(a,new(page))
	a=append(a,makePage(2))
	if a[0][0]==0&&a[1][0]==2{println("pass")}
}`, "1 2 write -2 -1"},
		{"replace", `func main(){
	var a []*page
	p:=makePage(1)
	a=append(a,p)
	q:=makePage(2)
	a[0]=q
	a[0]=makePage(a[0][0]+1)
	if a[0][0]==3{println("pass")}
}`, "1 2 -1 3 -2 write -3"},
		{"failed replacement", `func fail(x int)*page{
	p:=makePage(x)
	if x!=0{panic(1)}
	return p
}
func run(){
	var a []*page
	p:=makePage(1)
	a=append(a,p)
	a[0]=fail(a[0][0])
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	run()
}`, "1 2 -2 -1 write"},
		{"normal", `func main(){` + buildList + `if len(a)==5&&a[4][0]==4{println("pass")}}`, "1 2 3 4 5 write -5 -4 -3 -2 -1"},
		{"early", `func run()int{` + buildList + `for i,p:=range a{if i==3{return p[0]}};return -1}
func main(){if run()==3{println("pass")}}`, "1 2 3 4 5 -5 -4 -3 -2 -1 write"},
		{"partial", `func run()(ok bool){
	defer func(){if recover()!=nil{ok=true}}()
	var a []*page
	for i:=range 5{p:=makePage(i);if i==2{panic(1)};a=append(a,p)}
	return false}
func main(){if run(){println("pass")}}`, "1 2 3 -3 -2 -1 write"},
		{"worker", `func run(c chan int){` + buildList + `c<-len(a);<-c}
func main(){c:=make(chan int);go run(c);if <-c==5{println("pass")}}`, "A B 1 2 3 4 5 -5 -4 -3 -2 -1 write -B -A"},
		{"loop", `func main(){
	for i:=range 2{
		var a []*page
		p:=makePage(i)
		a=append(a,p)
		if i==0{continue}
		q:=makePage(3)
		a=append(a,q)
		break
	}
	println("pass")
}`, "1 -1 2 3 -3 -2 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", declarations+tc.body)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want)
			}
		})
	}
}

// The first 1024 payloads fit in static cells. The rest require three
// groups of 16 pages. The pointer array itself fits inside the page pool.
// Moving the print across the last read must move all three releases
// across it, without changing the order or the number of mappings.
func TestPointerSliceOverflow(t *testing.T) {
	const read = "for i,x:=range s{if *x!=i{println(\"bad\");return}}\n"
	const print = "println(\"pass\")\n"
	for _, tc := range []struct{ name, body, want string }{
		{"live", print + read, "1 2 3 write -3 -2 -1"},
		{"retired", read + print, "1 2 3 -3 -2 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func main() {
	var s []*int
	for i:=range 3300{
		p:=new(int)
		*p=i
		s=append(s,p)
	}
	`+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want, 65536, 65536, 65536)
			}
		})
	}
}
