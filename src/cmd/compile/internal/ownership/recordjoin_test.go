// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestRecordJoin(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"swap", `a,b:=Row{cell(2),4},Row{cell(6),5}
 if take{a,b=b,a}
 for range 3{a,b=b,a;*a.p++}
 return (*a.p+a.n)*100+*b.p+b.n`, "812 1307"},
		{"branch", `a,b:=Row{cell(2),4},Row{cell(6),5}
 var out Row
 if take {out=a} else {out=b}
 return *out.p+out.n`, "6 11"},
		{"nested", `a,b:=Batch{rows:[12]Row{4:{cell(3),1}}},Batch{rows:[12]Row{4:{cell(7),2}}}
 if take{a.rows[4],b.rows[4]=b.rows[4],a.rows[4]}
 return *a.rows[4].p*10+b.rows[4].n`, "71 32"},
		{"backedge", `a,b:=Batch{},Batch{}
 for i:=range 4{
  a,b=b,a
  if take{a.rows[11].n=10+i}
  b.flag=i+1
 }
 return a.flag*100+b.flag*10+b.rows[11].n`, "352 340"},
		{"overlapping paths", `a,b:=Batch{rows:[12]Row{0:{cell(1),1}}},Batch{rows:[12]Row{0:{cell(2),2}}}
 c:=Row{cell(3),3}
 if take{a,b,c=b,a,c; b.rows[0],c=c,b.rows[0]}
 return *a.rows[0].p*100+*b.rows[0].p*10+*c.p`, "231 123"},
		{"rotate", `a,b,c:=Row{cell(1),2},Row{cell(3),4},Row{cell(5),6}
 for i:=range 5{if !take&&i%2==0{continue};a,b,c=b,c,a}
 return *a.p*100+b.n*10+*c.p`, "523 523"},
		{"late literal", `a,b:=Batch{},Batch{}
 for i:=range 3{
  a,b=b,a
  if take&&i==1{a=Batch{rows:[12]Row{9:{n:6}}}}
 }
 return a.rows[9].n*10+b.rows[9].n`, "6 0"},
		{"move and refill", `a,b:=Row{cell(1),2},Row{cell(3),4}
 for range 3{if take{a,b=b,Row{cell(*a.p+1),a.n+2}}}
 return *a.p*100+*b.p*10+b.n`, "436 134"},
		{"earlier read", `a,b:=Row{cell(1),2},Row{cell(3),4}
 if take{a,b=Row{cell(*b.p+1),b.n+2},Row{cell(*a.p+1),a.n+2}}
 return *a.p*100+*b.p*10+b.n`, "424 134"},
		{"transitive sparse", `a,b,c:=Batch{},Batch{},Batch{}
 for i:=range 5{
  a=b
  b=c
  if take{c.rows[3].n=i+1}
 }
 return a.rows[3].n*100+b.rows[3].n*10+c.rows[3].n`, "345 0"},
		{"restore", `a,b:=Row{cell(1),2},Row{cell(3),4}
 if take{b=a; a=Row{cell(7),8}}
 return *a.p*100+*b.p*10+b.n`, "712 134"},
		{"pointer receiver", `a,b:=&Row{cell(1),3},&Row{cell(2),4}
 if take{*a,*b=*b,*a}
 return *a.p*10+b.n`, "23 14"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", storeTypes+`
func run(take bool)int{`+tc.body+`}
func main(){println(run(true),run(false))}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestRecordJoinReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "if take{a,b=a,a}"},
		{"possibly moved", "if take{a=b};add(b.p)"},
		{"lost on backedge", "for range 3{a=b}"},
		{"loan", "p:=a.p;if take{a,b=b,a};add(p);add(a.p)"},
		{"uninitialized", "var c Row;if take{a,c=c,a};add(a.p)"},
		{"deferred alias", "defer add(a.p);if take{a,b=b,a}"},
		{"recursive", "v:=node{left:&node{data:cell(3)}};w:=node{data:cell(4)};if take{v,w=w,v};add(w.left.data)"},
		{"hole", "var v,w Batch;v.rows[7]=a;c:=v.rows[7];if take{v,w=w,v};add(c.p);add(w.rows[7].p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", storeTypes+`
func run(take bool){
 a,b:=Row{cell(1),2},Row{cell(3),4}
 add(a.p);add(b.p)
 `+tc.body+`
}
func main(){run(true)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestGenericRecordJoin(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data/data.go", `package data
type Row[T ~int|~uint8]struct{ p *T;n T}
type Table[T ~int|~uint8]struct{ rows [2]Row[T] }
func Rotate[T ~int|~uint8](v T)T{
 a,b:=Table[T]{rows:[2]Row[T]{1:{new(v),1}}},Table[T]{rows:[2]Row[T]{1:{new(v+1),3}}}
 for range 3{a,b=b,a;*a.rows[1].p+=3}
 return *a.rows[1].p+b.rows[1].n
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/data"
type count uint8
func run(c chan<- int,i int){n:=data.Rotate(i);c<-n}
func main(){c:=make(chan int,4);for i:=range 4{go run(c,i)};n:=0;for range 4{v:=<-c;n+=v};println(n,data.Rotate(count(255)))}
`)
	checkProfiles(t, dir, "38 7\n")
}
