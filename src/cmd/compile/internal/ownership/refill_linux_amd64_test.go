// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const returnOwner = "func pass(p *int,c chan<- *int){*p++;c<-p}\n"

// Distinct values identify the original, queued and received generations.
// A live destination must retire immediately. A moved slot has nothing to drop.
func TestReceiveReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, defs, body string
		values           []uint64
		peak             uint64
	}{
		{"overwrite", "", "c:=make(chan *int,1);p:=new(int);q:=new(int);c<-p;q=<-c;_=*q", []uint64{0, 0}, 2},
		{"return", "", "c:=make(chan *int,1);p:=cell(1);c<-p;p=<-c;*p++;if *p!=2{return}", []uint64{2}, 1},
		{"first store", "", "c:=make(chan *int,1);var p *int;q:=cell(3);c<-q;p=<-c;if *p!=3{return}", []uint64{3}, 1},
		{"head", "", "c:=make(chan *int,2);p,q,r:=cell(1),cell(2),cell(3);c<-q;c<-r;p=<-c;s:=cell(4);if *p+*s!=6{return};p=<-c;if *p!=3{return}", []uint64{1, 2, 3, 4}, 3},
		{"closed", "", "c:=make(chan *int,1);p,q:=cell(1),cell(2);c<-p;close(c);q=<-c;if *q!=1{return}", []uint64{1, 2}, 2},
		{"saved argument", "func use(p *int){*p+=10}\n", "c:=make(chan *int,1);p,q:=cell(1),cell(2);defer use(p);c<-q;p=<-c;*p+=20", []uint64{11, 22}, 2},
		{"replace twice", "func use(p *int){*p+=10}\n", "c:=make(chan *int,1);p:=cell(1);defer use(p);q:=cell(2);c<-q;p=<-c;p=cell(3);*p+=20", []uint64{11, 2, 23}, 3},
		{"round trip", returnOwner, "c:=make(chan *int);p:=cell(7);go pass(p,c);p=<-c;if *p!=8{return}", []uint64{8}, 1},
		{"loop local", "", "for i:=range 3{p:=cell(i+1);q:=p;p=cell(7);if *p!=7||*q!=i+1{return}}", []uint64{1, 7, 2, 7, 3, 7}, 2},
		{"loop break", "", "for i:=range 3{p:=cell(i+1);q:=p;if i==1{break};p=cell(7);if *p!=7||*q!=i+1{return}}", []uint64{1, 7, 2}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"\n"+tc.defs+"func main(){"+tc.body+";println(\"ok\")}\n")
			checkReplacementLedger(t, dir, 8, tc.values, tc.peak)
		})
	}
}

// Registering a deferred read saves the original generation, even
// though the ordinary name now designates the received value.
func TestReceiveDeferredOwner(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func use(p *int){println(*p)}
func main(){
	c:=make(chan *int,1)
	p,q:=cell(1),cell(2)
	defer use(p)
	c<-q
	p=<-c
	println(*p)
}`)
	checkProfiles(t, dir, "2\n1\n")
}

func TestReceiveReplacementReject(t *testing.T) {
	for _, tc := range []struct{ name, defs, body string }{
		{"deferred move", "func use(p *int){println(*p)}\n", "c:=make(chan *int,1);p:=cell(1);defer use(p);c<-p;p=<-c;println(*p)"},
		{"loan", "", "c:=make(chan *int,1);p,q:=cell(1),cell(2);a:=p;c<-q;*p++;p=<-c;println(*p+*a)"},
		{"bypass", returnOwner, "c:=make(chan *int);p:=cell(7);go pass(p,c);if len(c)!=0{p=<-c};println(*p)"},
		{"outer", "", "p:=cell(7);q:=p;for range 1{p=cell(9)};println(*p+*q)"},
		{"read old", "", "for range 2{p:=cell(7);q:=p;p=cell(*p);println(*p+*q)}"},
		{"repeat", "", "c:=make(chan *int,1);p:=cell(7);c<-p;p=<-c;c<-p;println(*p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"\n"+tc.defs+"func main(){"+tc.body+"}\n")
			rejectProfiles(t, dir)
		})
	}
}

// The allocation number and the value at release distinguish both channel
// order and moves from old destinations. All stores happen after the last
// receive, even if the same destination occurs twice.
func TestReceiveAssignment(t *testing.T) {
	const pair = "c:=make(chan *int,2);a,b:=cell(1),cell(2);c<-a;c<-b;"
	for _, tc := range []struct {
		name, body string
		values     []uint64
		peak       uint64
	}{
		{"ordered", pair + "p,q:=<-c,<-c;*p+=10;*q+=20", []uint64{11, 22}, 2},
		{"replace", pair + "p,q:=cell(3),cell(4);p,q=<-c,<-c;*p+=10;*q+=20", []uint64{11, 22, 3, 4}, 4},
		{"repeated", pair + "p:=cell(3);p,p=<-c,<-c;*p+=20", []uint64{1, 22, 3}, 3},
		{"rename", pair + "p,q:=cell(3),cell(4);p,q,r:=<-c,p,<-c;*p+=10;*q+=20;*r+=30", []uint64{11, 32, 23, 4}, 4},
		{"restore", pair + "a,b=<-c,<-c;*a+=10;*b+=20", []uint64{11, 22}, 2},
		{"interleaved", pair + "d:=make(chan int,2);d<-9;d<-6;i,p,j,q:=<-d,<-c,<-d,<-c;*p+=i;*q+=j", []uint64{10, 8}, 2},
		{"call first", pair + "p,q:=cell(7),<-c;*p+=10;*q+=20;r:=<-c;*r+=30", []uint64{21, 32, 17}, 3},
		{"call last", pair + "p,q:=<-c,cell(7);*p+=10;*q+=20;r:=<-c;*r+=30", []uint64{11, 32, 27}, 3},
		{"call between", pair + "i:=7;p,q,r:=<-c,cell(i),<-c;*p+=10;*q+=20;*r+=30", []uint64{11, 32, 27}, 3},
		{"old argument", pair + "i:=7;i,p,q,r:=9,<-c,cell(i),<-c;*p+=i;*q+=20;*r+=30", []uint64{10, 32, 27}, 3},
		{"call overwrite", pair + "p,q:=cell(3),cell(4);p,q=<-c,cell(7);*p+=10;*q+=20;r:=<-c;*r+=30", []uint64{11, 32, 3, 4, 27}, 5},
		{"multiple channels", "c,d:=make(chan *int,1),make(chan *int,1);a,b:=cell(1),cell(2);c<-a;d<-b;p,q:=<-d,<-c;*p+=10;*q+=20", []uint64{21, 12}, 2},
		{"scalar sibling", pair + "i:=7;p,k,q,j:=<-c,i,<-c,3;*p+=k;*q+=j", []uint64{8, 5}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"\nfunc main(){"+tc.body+";println(\"ok\")}\n")
			checkReplacementLedger(t, dir, 8, tc.values, tc.peak)
		})
	}
}

func TestReceiveAssignmentReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate move", "p,q,r:=<-c,x,x;println(*p,*q,*r)"},
		{"use after transfer", "p,q:=<-c,x;println(*p,*q,*x)"},
		{"live alias", "y:=x;*x++;x,q:=<-c,<-c;println(*x,*q,*y)"},
		{"nested call", "p,q:=cell(index()),<-c;println(*p,*q)"},
		{"load after", "p,q:=<-c,cell(*x);println(*p,*q)"},
		{"moved argument", "p,q:=cell(*a),<-c;println(*p,*q)"},
		{"duplicate with call", "p,q,r,s:=cell(7),x,<-c,x;println(*p,*q,*r,*s)"},
		{"short channel", "p,q,r:=<-c,<-c,<-c;println(*p,*q,*r)"},
		{"read moved", "p,q:=a,<-c;println(*p,*q)"},
		{"conditional", "p,v:=<-c,*x==0 && <-c==nil;println(*p,v)"},
		{"effectful destination", "var ps [2]*int;ps[index()],x=<-c,<-c;println(*x)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"\nfunc index()int{println(1);return 0}\nfunc main(){c:=make(chan *int,2);a,b,x:=cell(1),cell(2),cell(3);c<-a;c<-b;_=*x;"+tc.body+"}\n")
			rejectProfiles(t, dir)
		})
	}
}

func TestReceiveAssignmentRollback(t *testing.T) {
	for _, tc := range []struct {
		name, step string
		values     []uint64
	}{
		{"before receive", "p,p=cell(0),<-c", []uint64{7, 1, 0}},
		{"after receive", "p,p=<-c,cell(0)", []uint64{7, 1, 0}},
		{"after both", "p,p,p=cell(17),<-c,cell(0)", []uint64{7, 1, 17, 0}},
		{"skip later call", "p,p,p=<-c,cell(0),cell(17)", []uint64{7, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cell(v int)*int{
 p:=new(v)
 if v==0{panic(1)}
 return p
}
func main(){
 p:=new(7)
 q:=p
 c:=make(chan *int,1)
 a:=new(1)
 c<-a
 defer func(){if recover()!=nil && *q==7{println("ok")}}()
 `+tc.step+`
 println("wrong")
}`)
			checkReplacementLedger(t, dir, 8, tc.values, uint64(len(tc.values)))
		})
	}
}

// Both scalar and owning calls have observable effects. A short declaration
// uses the old scalar argument and publishes all results after the last call.
func TestReceiveAssignmentOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func scalar(v int)int{println("scalar",v);return v+1}
func alloc(v int)*int{println("alloc",v);return new(v)}
func main(){
 c:=make(chan *int,2)
 a,b:=new(1),new(2)
 c<-a
 c<-b
 i:=7
 i,p,q,r,j:=scalar(3),<-c,alloc(i),<-c,scalar(8)
 println(i,*p,*q,*r,j)
}`)
	checkProfiles(t, dir, "scalar 3\nalloc 7\nscalar 8\n4 1 7 2 9\n")
}
