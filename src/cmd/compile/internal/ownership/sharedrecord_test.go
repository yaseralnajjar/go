// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

const sharedGraphSource = `package leaf
type Counts struct { Total, Written int }
type State struct { Counters *Counts; Bytes *int }
type Pair struct { A, B *State }
type Routes[T any] struct { Paths [2]T }
type Link struct { Value *int; Next *Link }
func Show(x,y int){println(x,y)}
func Combine(x,y int)int{return 10*x+y}
type Box[T any] struct { Parent *int; Total *T }
func New[T ~int](parent *int, v T)*Box[T]{
 return &Box[T]{Parent:parent,Total:new(v)}
}
`

func TestSharedRecordPaths(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"nested disjoint loans", `
 a,b:=&leaf.Link{Value:new(2)},&leaf.Link{Value:new(5)}
 a.Next,b.Next=b,a
 x:=&leaf.Routes[leaf.Link]{Paths:[2]leaf.Link{{Next:a,Value:new(1)},{Next:b,Value:new(3)}}}
 alias:=x
 wg.Go(func(){mu.Lock();*x.Paths[0].Next.Value++;mu.Unlock()})
 alias.Paths[0].Value=new(11)
 if *b.Value>1{alias.Paths[1].Next=a}
 wg.Wait()
 println(*x.Paths[0].Value,*x.Paths[1].Next.Value)`, "11 3\n"},
		{"copied receiver loans", `
 a,b:=&leaf.State{Bytes:new(3)},&leaf.State{Bytes:new(5)}
 x:=leaf.Routes[leaf.Pair]{Paths:[2]leaf.Pair{{A:a,B:b}}}
 y:=x
 wg.Go(func(){mu.Lock();*x.Paths[0].A.Bytes++;mu.Unlock()})
 if *b.Bytes>1{y.Paths[0].A=b;x.Paths[0].B=a}
 wg.Wait()
 println(*x.Paths[0].B.Bytes,*y.Paths[0].A.Bytes)`, "4 5\n"},
		{"nested value snapshots", `
 a,b:=&leaf.State{Bytes:new(1)},&leaf.State{Bytes:new(10)}
 x:=&leaf.Routes[leaf.Pair]{Paths:[2]leaf.Pair{{A:a,B:b}}}
 prior:=*x
 alias:=x
 if *a.Bytes>0{
   alias.Paths[0].A,x.Paths[0].B=x.Paths[0].B,alias.Paths[0].A
   if *x.Paths[0].A.Bytes==10{alias.Paths[0].B=b}
 }
 wg.Go(func(){mu.Lock();*x.Paths[0].A.Bytes++;*prior.Paths[0].A.Bytes+=2;mu.Unlock()})
 wg.Wait()
 println(*prior.Paths[0].A.Bytes,*x.Paths[0].A.Bytes,*alias.Paths[0].B.Bytes)`, "3 11 11\n"},
		{"nested selected receivers", `
 a,b:=&leaf.Link{Value:new(2)},&leaf.Link{Value:new(8)}
 a.Next,b.Next=b,a
 x:=&[1]leaf.Link{{Next:a}}
 y:=&[1]leaf.Link{{Next:b}}
 z:=*x
 p:=x
 if *a.Value==2 {p=y}
 p[0].Next,y[0].Next=x[0].Next,b.Next.Next
 if *p[0].Next.Value==8 {z[0].Next=p[0].Next}
 wg.Go(func(){mu.Lock();*z[0].Next.Next.Value++;*p[0].Next.Value+=2;mu.Unlock()})
 wg.Wait()
 println(*x[0].Next.Value,*y[0].Next.Value,*z[0].Next.Value)`, "3 10 10\n"},
		{"selected address aliases previous destination", `
 a,b,c:=&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)},&leaf.Link{Value:new(5)}
 a.Next,b.Next,c.Next=b,c,a
 p,q:=a,b
 if flag(){p=b}
 if flag(){q=b}
 p.Next,q.Next,p.Next.Next=a,p.Next.Next,q.Next
 wg.Go(func(){mu.Lock();*p.Next.Value,*q.Next.Value,*p.Next.Next.Value=1,2,*p.Next.Value;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value,*c.Value)`, "2 2 5\n"},
		{"independent reads and aliasing destinations", `
 a,b:=&leaf.Link{Value:new(3)},&leaf.Link{Value:new(7)}
 p,q:=a,b
 if flag(){p=b}
 if flag(){q=a}
 wg.Go(func(){
  mu.Lock()
  *p.Value,*q.Value=*q.Value,*p.Value
  x,y:=*p.Value+*q.Value,int(uint(*q.Value))-int(uint(*p.Value))
  *p.Value+=x+y
  mu.Unlock()
 })
 wg.Wait()
 println(*a.Value,*b.Value)`, "7 17\n"},
		{"call boundary", `
 a,b:=&leaf.Link{Value:new(3)},&leaf.Link{Value:new(7)}
 p,q:=a,b
 if flag(){p=b}
 if flag(){q=a}
 wg.Go(func(){mu.Lock();*p.Value++;mu.Unlock()})
 wg.Wait()
 leaf.Show(*p.Value,*q.Value)
 v:=leaf.Combine(*p.Value,*q.Value)
 println(v+leaf.Combine(*q.Value,*p.Value))`, "8 3\n121\n"},
		{"borrow in worker and caller guards", `
 a,b:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(6)}
 p:=a
 if flag(){p=b}
 wg.Go(func(){
  mu.Lock()
  if *p.Value>2{*p.Value+=3}
  mu.Unlock()
 })
 wg.Wait()
 calls:=0
 if *p.Value==9 && decide(&calls){println(*a.Value,*b.Value,calls)}`, "1 9 1\n"},
		{"snapshot from selected receiver", `
 a,b:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(6)}
 p:=a
 if flag(){p=b}
 before:=*p.Value
 wg.Go(func(){
  mu.Lock()
  old,extra:=*p.Value,*a.Value
  *p.Value+=old+extra
  mu.Unlock()
 })
 wg.Wait()
 before,after:=before+1,*p.Value
 println(*a.Value,before,after)`, "1 7 13\n"},
		{"loop reads changing field", `
 a,b:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(6)}
 p:=a
 if flag(){p=b}
 wg.Go(func(){mu.Lock();*p.Value++;mu.Unlock()})
 wg.Wait()
 for *p.Value<10{*p.Value++}
 println(*p.Value,*a.Value)`, "10 1\n"},
		{"store through selected receiver", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 a.Next,b.Next,c.Next=a,b,c
 p:=a
 if flag(){p=b}
 q:=p.Next
 p.Next=c
 wg.Go(func(){mu.Lock();*q.Value+=*p.Next.Value;mu.Unlock()})
 wg.Wait()
 println(*a.Next.Value,*b.Next.Value,*q.Value)`, "1 3 5\n"},
		{"conditional parallel destinations", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 a.Next,b.Next,c.Next=a,b,c
 p,q:=a,b
 calls:=0
 if decide(&calls){p=b}
 if decide(&calls){q=a}
 p.Next,q.Next=c,a
 wg.Go(func(){mu.Lock();*p.Next.Value+=*q.Value;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Next.Value,*c.Value)`, "2 3 3 3\n"},
		{"nested indirect swap", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 a.Next,b.Next,c.Next=a,b,c
 p:=a
 calls:=0
 if flag(){
  if decide(&calls){p=b}
  p.Next,c.Next=c.Next,p.Next
  if *p.Next.Value==3{p.Next.Next=a}
 }
 wg.Go(func(){mu.Lock();*p.Next.Next.Value+=*p.Next.Value;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Value,*c.Value)`, "1 4 2 3\n"},
		{"independent decisions", `
 a,b:=&leaf.State{Bytes:new(1)},&leaf.State{Bytes:new(4)}
 p:=&leaf.Pair{A:a,B:b}
 calls:=0
 if decide(&calls){p.A=b}
 if decide(&calls){p.B=a}
 wg.Go(func(){mu.Lock();*p.A.Bytes+=*p.B.Bytes;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Bytes,*b.Bytes,*p.A.Bytes,*p.B.Bytes)`, "2 1 8 8 8\n"},
		{"successive decisions", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 p:=a
 calls:=0
 if decide(&calls){p=b}
 q:=p
 if decide(&calls){p=c}
 wg.Go(func(){mu.Lock();*p.Value+=*q.Value;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value,*p.Value,*q.Value,calls)`, "1 4 4 4 2\n"},
		{"decision from prior link", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 p,q:=a,b
 calls:=0
 if flag(){p=b}
 if *p.Value==2 && decide(&calls) {q=c}
 wg.Go(func(){mu.Lock();*q.Value+=*p.Value;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Value,*c.Value)`, "1 1 2 5\n"},
		{"decision from nested link", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 p,q:=a,b
 calls:=0
 if flag(){
  if !flag(){p=b}else{p=c}
  if *p.Value==2{q=b}else if decide(&calls) && *p.Value==3{q=a}
 }
 wg.Go(func(){mu.Lock();*q.Value+=*p.Value;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Value,*c.Value)`, "1 4 2 3\n"},
		{"nested decisions", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 p:=a
 calls:=0
 if decide(&calls){
  p=b
  if decide(&calls){p=a}else if *p.Value==2{p=c}
 }else if decide(&calls){p=a}
 wg.Go(func(){mu.Lock();*p.Value+=10;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Value,*c.Value)`, "2 1 2 13\n"},
		{"skipped subtree", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 p:=a
 calls:=0
 if !decide(&calls){
  if decide(&calls){p=b}else if decide(&calls){p=c}
 }else{
  if decide(&calls){p=a}else{p=c}
 }
 wg.Go(func(){mu.Lock();*p.Value++;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Value,*c.Value)`, "2 1 2 4\n"},
		{"nested aliases", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 a.Next,b.Next,c.Next=a,b,c
 q:=a
 if flag(){
  q=b
  if flag(){q.Next,c.Next=c.Next,q.Next}
  a.Next=q.Next
 }
 wg.Go(func(){mu.Lock();*a.Next.Next.Value+=*q.Next.Value;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value,*c.Value)`, "1 5 3\n"},
		{"sibling decisions", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 p,q:=a,b
 calls:=0
 if flag(){
  if decide(&calls){p=b}
  if decide(&calls){p=a}else{q=c}
 }
 wg.Go(func(){mu.Lock();*p.Value+=*q.Value;mu.Unlock()})
 wg.Wait()
 println(calls,*a.Value,*b.Value,*c.Value)`, "2 1 5 3\n"},
		{"conditional cycles", `
 a,b,c:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(2)},&leaf.Link{Value:new(3)}
 a.Next,b.Next,c.Next=a,b,c
 if flag(){a.Next=b}
 if flag(){b.Next=c}
 if flag(){c.Next=a}
 wg.Go(func(){mu.Lock();*a.Next.Next.Next.Value+=*a.Next.Next.Value;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value,*c.Value)`, "4 2 3\n"},
		{"conditional identical targets", `
 c:=new(leaf.Counts)
 s:=&leaf.State{Counters:c,Bytes:&c.Total}
 p:=&leaf.Pair{A:s,B:s}
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Wait()
 if *s.Bytes==1{p.A,p.B=p.B,p.A}
 println(*p.A.Bytes)`, "1\n"},
		{"conditional swap", `
 a,b:=&leaf.State{Bytes:new(1)},&leaf.State{Bytes:new(9)}
 p:=&leaf.Pair{A:a,B:b}
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Wait()
 if *a.Bytes==2 {p.A,p.B=p.B,p.A}
 *a.Bytes=4
 for range 3 {wg.Go(func(){mu.Lock();*p.A.Bytes+=*p.B.Bytes;mu.Unlock()})}
 wg.Wait()
 println(*a.Bytes,*b.Bytes,*p.A.Bytes,*p.B.Bytes)`, "4 21 21 4\n"},
		{"conditional values", `
 a,b:=&leaf.State{Bytes:new(2)},&leaf.State{Bytes:new(9)}
 p:=leaf.Pair{A:a,B:b}
 calls:=0
 if decide(&calls){p.A,p.B=p.B,p.A}
 wg.Go(func(){mu.Lock();*p.A.Bytes+=2;mu.Unlock()})
 wg.Wait()
 *p.A.Bytes,*p.B.Bytes=*p.B.Bytes,*p.A.Bytes
 println(calls,*p.A.Bytes,*p.B.Bytes)`, "1 2 11\n"},
		{"conditional root", `
 a,b:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(10)}
 a.Next,b.Next=b,a
 p:=a
 if *a.Value==2{p=b}else{p=a}
 wg.Go(func(){mu.Lock();*p.Next.Next.Value++;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value,*p.Next.Value)`, "2 10 10\n"},
		{"conditional sequence", `
 a,b:=&leaf.Link{Value:new(3)},&leaf.Link{Value:new(6)}
 a.Next,b.Next=a,b
 q:=a
 if *a.Value==3 {q=b;q.Next,a.Next=a,q.Next} else {a.Next=b;q=a}
 wg.Go(func(){mu.Lock();*q.Next.Value+=*a.Next.Value;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value,*q.Next.Next.Value)`, "9 6 6\n"},
		{"conditional aliases", `
 a,b:=&leaf.Link{Value:new(2)},&leaf.Link{Value:new(7)}
 a.Next,b.Next=a,b
 q:=a
 if flag(){q.Next=b}
 wg.Go(func(){wg.Go(func(){mu.Lock();*a.Next.Next.Value++;mu.Unlock()})})
 wg.Wait()
 q.Next=a
 println(*a.Next.Value,*b.Value)`, "2 8\n"},
		{"swap after join", `
 a,b:=&leaf.State{Bytes:new(1)},&leaf.State{Bytes:new(9)}
 p:=&leaf.Pair{A:a,B:b}
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Wait()
 p.A,p.B=p.B,p.A
 wg.Go(func(){mu.Lock();*p.A.Bytes+=2;mu.Unlock()})
 wg.Wait()
 println(*a.Bytes,*b.Bytes,*p.A.Bytes,*p.B.Bytes)`, "2 11 11 2\n"},
		{"captured pointer", `
 a:=&leaf.Link{Value:new(2)}
 b:=&leaf.Link{Value:new(5)}
 a.Next,b.Next=a,b
 old:=a
 a,a.Next=b,b
 wg.Go(func(){mu.Lock();*old.Next.Value++;mu.Unlock()})
 wg.Wait()
 println(*old.Value,*old.Next.Value,*a.Next.Value)`, "2 6 6\n"},
		{"inline root", `
 x:=[2]leaf.State{{Bytes:new(1)},{Bytes:new(3)}}
 y:=[2]leaf.State{{Bytes:new(5)},{Bytes:new(7)}}
 old:=x
 x,x[1].Bytes=y,new(9)
 wg.Go(func(){mu.Lock();*x[0].Bytes++;*x[1].Bytes++;mu.Unlock()})
 wg.Wait()
 println(*x[0].Bytes,*x[1].Bytes,*old[1].Bytes,*y[0].Bytes,*y[1].Bytes)`, "6 10 3 6 7\n"},
		{"overwrite aliases", `
 a:=&leaf.State{Bytes:new(1)}
 b:=&leaf.State{Bytes:new(5)}
 p:=&leaf.Pair{A:a,B:b}
 *p.A,*p.B=*p.B,*p.A
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*a.Bytes,*b.Bytes)`, "6 1\n"},
		{"duplicate target", `
 a:=&leaf.State{Bytes:new(1)}
 b:=&leaf.State{Bytes:new(5)}
 p:=&leaf.Pair{A:a,B:b}
 q:=p
 p.A,q.A=p.B,&leaf.State{Bytes:new(8)}
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*q.A.Bytes,*b.Bytes)`, "9 5\n"},
		{"phase handoff", `
 a,b:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(10)}
 a.Next,b.Next=b,a
 out:=make(chan *int,4)
 for r:=range 4{
  wg.Go(func(){mu.Lock();*a.Next.Value+=r;mu.Unlock();out<-new(r)})
  wg.Wait()
 }
 a.Next,b.Next=b.Next,a.Next
 wg.Go(func(){mu.Lock();*a.Next.Next.Value+=2;mu.Unlock()})
 wg.Wait()
 close(out)
 total:=0
 for n:=range out{total+=*n}
 println(*a.Value,*b.Value,total)`, "3 16 6\n"},
		{"mixed declaration", `
 a:=&leaf.State{Bytes:new(7)}
 old,a:=a,&leaf.State{Bytes:new(3)}
 wg.Go(func(){mu.Lock();*a.Bytes++;*old.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*a.Bytes,*old.Bytes)`, "4 8\n"},
		{"rebind leaf", `
 s:=&leaf.State{Bytes:new(3)}
 p:=&leaf.Pair{A:s,B:s}
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Wait()
 old:=p.B.Bytes
 s.Bytes=new(9)
 wg.Go(func(){mu.Lock();*p.B.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*old,*p.A.Bytes)`, "4 10\n"},
		{"replace through alias", `
 x:=&leaf.State{Bytes:new(2)}
 y:=&leaf.State{Bytes:new(10)}
 p:=&leaf.Pair{A:x,B:x}
 alias:=p
 for range 4{wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})}
 wg.Wait()
 alias.A=y
 for range 3{
 wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()})
 wg.Go(func(){mu.Lock();*alias.B.Bytes+=2;mu.Unlock()})
 }
 wg.Wait()
 println(*x.Bytes,*y.Bytes)`, "12 13\n"},
		{"sibling", `
 x:=&leaf.State{Bytes:new(1)}
 y:=&leaf.State{Bytes:new(9)}
 g:=&leaf.Pair{A:x,B:x}
 wg.Go(func(){mu.Lock();*g.A.Bytes++;mu.Unlock()})
 g.B=y
 wg.Go(func(){mu.Lock();*g.B.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*g.A.Bytes,*g.B.Bytes)`, "2 10\n"},
		{"rebind root", `
 s:=&leaf.State{Bytes:new(4)}
 a:=s
 wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})
 wg.Wait()
 s=&leaf.State{Bytes:new(7)}
 wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*a.Bytes,*s.Bytes)`, "5 8\n"},
		{"inline copy", `
 a:=[2]leaf.State{{Bytes:new(4)}}
 b:=a
 a[0].Bytes=new(7)
 wg.Go(func(){mu.Lock();*b[0].Bytes++;*a[0].Bytes++;mu.Unlock()})
 wg.Wait()
 println(*b[0].Bytes,*a[0].Bytes)`, "5 8\n"},
		{"by value", `
 s:=&leaf.State{Bytes:new(4)}
 copy:=*s
 s.Bytes=new(7)
 wg.Go(func(){mu.Lock();*copy.Bytes++;*s.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*copy.Bytes,*s.Bytes)`, "5 8\n"},
		{"cycle", `
 a:=&leaf.Link{Value:new(1)}
 b:=&leaf.Link{Value:new(2),Next:a}
 a.Next=b
 for range 8 {wg.Go(func(){wg.Go(func(){mu.Lock();*b.Next.Next.Value++;*a.Next.Next.Value+=2;mu.Unlock()})})}
 wg.Wait()
 b.Next=b
 wg.Go(func(){mu.Lock();*a.Next.Next.Value++;mu.Unlock()})
 wg.Wait()
 println(*a.Value,*b.Value)`, "17 11\n"},
		{"prepublish", `
 s:=&leaf.State{}
 s.Bytes=new(3)
 wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*s.Bytes)`, "4\n"},
		{"zero declaration", `
 var s leaf.State
 s.Bytes=new(2)
 wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})
 wg.Wait()
 println(*s.Bytes)`, "3\n"},
		{"overwrite pointee", `
 a:=&leaf.Link{Value:new(7)}
 b:=&leaf.Link{Value:new(4),Next:a}
 a.Next=b
 saved:=*a
 wg.Go(func(){mu.Lock();*a.Value++;mu.Unlock()})
 wg.Wait()
 *b.Next=leaf.Link{Value:new(1),Next:b}
 wg.Go(func(){mu.Lock();*a.Value++;*saved.Value++;mu.Unlock()})
 wg.Wait()
 println(*b.Next.Value,*saved.Value,*a.Next.Value)`, "2 9 4\n"},
		{"old rhs", `
 a:=&leaf.Link{Value:new(7)}
 b:=&leaf.Link{Value:new(4),Next:a}
 b.Value=new(*b.Value+*b.Next.Value)
 wg.Go(func(){mu.Lock();*b.Value++;mu.Unlock()})
 wg.Wait()
 println(*b.Value,*a.Value)`, "12 7\n"},
		{"repeated loans", `
 a:=&leaf.Link{Value:new(1)}
 a.Next=a
 for r:=range 16{
  for i:=range 4{
   wg.Go(func(){mu.Lock();*a.Next.Value+=i;mu.Unlock()})
   wg.Go(func(){mu.Lock();*a.Value+=r;mu.Unlock()})
  }
  wg.Wait()
 }
 old:=a.Value
 a.Value=new(10)
 wg.Go(func(){mu.Lock();*a.Next.Value++;mu.Unlock()})
 wg.Wait()
 println(*old,*a.Value)`, "577 11\n"},
		{"diamond", `
 s:=&leaf.State{Counters:new(leaf.Counts),Bytes:new(2)}
 g:=&leaf.Pair{A:s,B:s}
 for range 8 {wg.Go(func(){mu.Lock();g.A.Counters.Total++;*g.B.Bytes++;mu.Unlock()})}
 wg.Wait()
 println(g.B.Counters.Total,*g.A.Bytes)`, "8 10\n"},
		{"chain", `
 a:=&leaf.Link{Value:new(1)}
 b:=&leaf.Link{Value:new(2), Next:a}
 g:=&leaf.Link{Value:new(3), Next:b}
 for range 8 {wg.Go(func(){mu.Lock();*g.Next.Next.Value++;*g.Next.Value++;*g.Value++;mu.Unlock()})}
 wg.Wait()
 println(*g.Value,*b.Value,*a.Value)`, "11 10 9\n"},
		{"indexed", `
 c:=new(leaf.Counts)
 a:=[4]leaf.State{2:{Counters:c}, {Counters:c}}
 for range 8 {wg.Go(func(){mu.Lock();a[2].Counters.Written++;a[3].Counters.Written++;mu.Unlock()})}
 wg.Wait()
 println(c.Written)`, "16\n"},
		{"generic", `
 c:=new(int)
 b:=leaf.New(c,2)
 for range 8 {wg.Go(func(){mu.Lock();*b.Parent++;*b.Total++;mu.Unlock()})}
 wg.Wait()
 println(*c,*b.Total)`, "8 10\n"},
		{"snapshot", `
 a:=new([8]int)
 i:=2
 if flag(){i=4}
 s:=&leaf.State{Bytes:&a[i]}
 i=0
 for range 8 {wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})}
 wg.Wait()
 println(a[4],a[i])`, "8 0\n"},
		{"descendants", `
 c:=new(leaf.Counts)
 s:=&leaf.State{Counters:c,Bytes:&c.Total}
 for range 8 {wg.Go(func(){wg.Go(func(){mu.Lock();s.Counters.Total++;*s.Bytes++;mu.Unlock()})})}
 wg.Wait()
 println(c.Total,*s.Bytes)`, "16 16\n"},
		{"separate guards", `
 var other sync.Mutex
 c:=new(leaf.Counts)
 s:=leaf.State{Bytes:&c.Total,Counters:c}
 for range 16 {
  wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})
  wg.Go(func(){other.Lock();s.Counters.Written++;other.Unlock()})
 }
 wg.Wait()
 println(c.Total,c.Written)`, "16 16\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedGraphSource)
			write(t, dir, "main.go", `package main
import("sync";"example.org/check/leaf")
func flag()bool{return true}
func decide(n *int)bool{*n++;return *n==1}
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
`+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

// The graph has two immutable inputs and one mutable accumulator.
// Independent reads require linear work. A call between reads is an
// evaluation boundary and must not be bypassed to save expansion.
func TestSharedRecordExpansion(t *testing.T) {
	for _, count := range []int{3, 12, 40} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var src strings.Builder
			src.WriteString(`package main
import "sync"
type Node struct{ Value *int }
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 a,b:=&Node{Value:new(1)},&Node{Value:new(2)}
 total:=new(int)
`)
			var terms, checks []string
			for i := range count {
				fmt.Fprintf(&src, "p%d:=a; if *a.Value>%d {p%d=b}\n", i, i, i)
				terms = append(terms, fmt.Sprintf("*p%d.Value", i))
				checks = append(checks, fmt.Sprintf("*p%d.Value>0", i))
			}
			fmt.Fprintf(&src, "wg.Go(func(){mu.Lock();if %s{*total=%s};mu.Unlock()});wg.Wait();println(*total)}", strings.Join(checks, "&&"), strings.Join(terms, "+"))
			dir := setup(t)
			write(t, dir, "main.go", src.String())
			checkProfiles(t, dir, fmt.Sprintln(count+1))
			if count == 12 {
				source := strings.Replace(src.String(), "*p1.Value+", "*p1.Value+extra()+", 1) + "\nfunc extra()int{return 1}"
				write(t, dir, "main.go", source)
				rejectProfilesWith(t, dir, "shared record choices exceed the checked expansion budget")
			}
		})
	}
}

// Redirect a ring through independently chosen receivers, then rotate
// the values through the same links under a worker lock. A write to
// either tuple must not change the address or input of a later store.
func TestSharedRecordTuples(t *testing.T) {
	const width = 24
	var src strings.Builder
	src.WriteString(`package main
import("sync";"example.org/check/leaf")
func main() {
 var mu sync.Mutex
 var wg sync.WaitGroup
`)
	var links, cells, inputs, want []string
	for i := range width {
		fmt.Fprintf(&src, "a%d,b%d:=&leaf.Link{Value:new(%d)},&leaf.Link{Value:new(%d)}\n", i, i, 2*i, 2*i+1)
		fmt.Fprintf(&src, "a%d.Next,b%d.Next=b%d,a%d\n", i, i, i, i)
		fmt.Fprintf(&src, "p%d:=a%d;if *a%d.Value&2!=0 {p%d=b%d}\n", i, i, i, i, i)
		links = append(links, fmt.Sprintf("p%d.Next", i))
		cells = append(cells, fmt.Sprintf("*p%d.Next.Value", i))
		inputs = append(inputs, fmt.Sprintf("*p%d.Next.Value", (i+1)%width))
		j := (i + 2) % width
		want = append(want, fmt.Sprint(2*j+1-j%2))
	}
	tuple := func(xs []string) string { return strings.Join(xs, ",") }
	fmt.Fprintf(&src, "%s=%s\n", tuple(links), tuple(append(links[1:], links[0])))
	fmt.Fprintf(&src, "wg.Go(func(){mu.Lock();%s=%s;mu.Unlock()});wg.Wait()\n", tuple(cells), tuple(inputs))
	fmt.Fprintf(&src, "println(%s)}", tuple(cells))
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", sharedGraphSource)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, strings.Join(want, " ")+"\n")
}

// Joining one group must release only its branch of the inline path.
// The two tests differ solely in the destination of the store.
func TestSharedRecordPartialJoin(t *testing.T) {
	for i := range 2 {
		t.Run(fmt.Sprintf("write slot %d", i), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedGraphSource)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import("sync";"example.org/check/leaf")
func main(){
 var mu sync.Mutex
 var left,right sync.WaitGroup
 a,b:=&leaf.Link{Value:new(7)},&leaf.Link{Value:new(9)}
 a.Next,b.Next=b,a
 x:=&leaf.Routes[leaf.Link]{Paths:[2]leaf.Link{{Next:a},{Next:b}}}
 alias:=x
 left.Go(func(){mu.Lock();*x.Paths[0].Next.Value++;mu.Unlock()})
 right.Go(func(){mu.Lock();*x.Paths[1].Next.Value+=2;mu.Unlock()})
 left.Wait()
 if *a.Value>0{alias.Paths[%d].Next=b}
 right.Wait()
 println(*alias.Paths[0].Next.Value,*a.Value)
}`, i))
			if i == 0 {
				checkProfiles(t, dir, "11 8\n")
			} else {
				rejectProfilesWith(t, dir, "cannot replace a shared record path before its workers join")
			}
		})
	}
}

func TestSharedRecordReject(t *testing.T) {
	const start = `package main
import("sync";"example.org/check/leaf")
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 c:=new(leaf.Counts)
 s:=&leaf.State{Counters:c,Bytes:&c.Total}
 p:=&leaf.Pair{A:s,B:s}
`
	const writeA = "wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()});"
	const nested = "x:=&leaf.Routes[leaf.Pair]{Paths:[2]leaf.Pair{{A:p.A,B:s},{A:s,B:s}}};alias:=x;wg.Go(func(){mu.Lock();*x.Paths[0].A.Bytes++;mu.Unlock()});alias.Paths[1].B=s;"
	for _, tc := range []struct{ name, body string }{
		{"read before join", writeA + "println(p.B.Counters.Total);wg.Wait()"},
		{"write before join", writeA + "c.Total=4;wg.Wait()"},
		{"unjoined", writeA + "println(*s.Bytes)"},
		{"late unguarded access", writeA + "wg.Go(func(){p.B.Counters.Total++});wg.Wait()"},
		{"interleaved guards", "var other sync.Mutex;for range 4{" + writeA + "wg.Go(func(){other.Lock();p.B.Counters.Total++;other.Unlock()})};wg.Wait()"},
		{"different guards", writeA + "var other sync.Mutex;wg.Go(func(){other.Lock();p.B.Counters.Total++;other.Unlock()});wg.Wait()"},
		{"parallel second borrowed", writeA + "p.B,p.A=p.A,p.B;wg.Wait()"},
		{"parallel overwrite borrowed", writeA + "t:=&leaf.State{Bytes:new(3)};*t,*p.B=*p.B,*t;wg.Wait()"},
		{"parallel captured pointer", writeA + "p,p.A=&leaf.Pair{B:s},s;wg.Wait()"},
		{"nested before join", writeA + "if c.Written==1{if c.Total==0{p.A=p.B}};wg.Wait()"},
		{"nested restored", "d:=&leaf.State{Bytes:new(1)};" + writeA + "if c.Written==1{if c.Total==0{p.A=d;p.A=s}};wg.Wait()"},
		{"nested target borrowed", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{if c.Total==0{p.A=d}};" + writeA + "d.Bytes=new(4);wg.Wait()"},
		{"nested sibling borrowed", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=p.B}else if c.Total==0{p.A=d};" + writeA + "d.Bytes=new(4);wg.Wait()"},
		{"possible destination borrowed", "d:=&leaf.Pair{A:s};q:=p;if c.Total==0{q=d};" + writeA + "q.A=s;wg.Wait()"},
		{"conditional destination not initialized", "d:=&leaf.Pair{};q:=p;if c.Total==0{q=d};q.A=s;wg.Go(func(){mu.Lock();*q.A.Bytes++;mu.Unlock()});wg.Wait()"},
		{"conditional before join", writeA + "if c.Written==1{p.A,p.B=p.B,p.A};wg.Wait()"},
		{"conditional second borrowed", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};" + writeA + "d.Bytes=new(2);wg.Wait()"},
		{"conditional first borrowed", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};" + writeA + "s.Bytes=new(2);wg.Wait()"},
		{"conditional restored", "d:=&leaf.State{Bytes:new(1)};" + writeA + "if c.Written==1{p.A=d;p.A=s};wg.Wait()"},
		{"independent borrowed path", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};if c.Written==2{p.B=d};wg.Go(func(){mu.Lock();*p.A.Bytes+=*p.B.Bytes;mu.Unlock()});d.Bytes=new(4);wg.Wait()"},
		{"overwritten decision still live", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};if c.Written==2{p.A=s};" + writeA + "d.Bytes=new(4);wg.Wait()"},
		{"copied decision still live", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.B=d};p.A=p.B;p.B=s;" + writeA + "d.Bytes=new(4);wg.Wait()"},
		{"loan from guard", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};wg.Go(func(){mu.Lock();if *p.A.Bytes>0{*s.Bytes++};mu.Unlock()});d.Bytes=new(4);wg.Wait()"},
		{"loan from declaration", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};wg.Go(func(){mu.Lock();n:=*p.A.Bytes;*s.Bytes+=n;mu.Unlock()});d.Bytes=new(4);wg.Wait()"},
		{"snapshot with missing guard", "d:=&leaf.State{Bytes:new(3)};q,r:=s,d;if c.Written==1{q=d};if c.Written==0{r=s};" + writeA + "println(*q.Bytes+*r.Bytes);wg.Wait()"},
		{"snapshot rebind before join", "d:=&leaf.State{Bytes:new(3)};q,r:=p.A,d;if c.Written==1{q=d};if c.Written==0{r=s};wg.Go(func(){mu.Lock();c.Total+=*q.Bytes+*r.Bytes;mu.Unlock()});d.Bytes=new(2);wg.Wait()"},
		{"conditional empty", "d:=&leaf.State{};if c.Written==1{p.A=d};" + writeA + "wg.Wait()"},
		{"conditional conflicting guards", "d:=&leaf.State{Bytes:new(1)};if c.Written==1{p.A=d};" + writeA + "var other sync.Mutex;wg.Go(func(){other.Lock();*d.Bytes++;other.Unlock()});wg.Wait()"},
		{"parallel uninitialized", writeA + "wg.Wait();p.A,p.B=p.B,&leaf.State{};println(*p.B.Bytes)"},
		{"rebind leaf", writeA + "s.Bytes=new(int);wg.Wait();println(*p.B.Bytes)"},
		{"rebind link", writeA + "p.A=&leaf.State{};wg.Wait()"},
		{"other alias", "q:=p;" + writeA + "q.A=&leaf.State{};wg.Wait()"},
		{"other phase", "var other sync.WaitGroup;other.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()});" + writeA + "wg.Wait();s.Bytes=new(int);other.Wait()"},
		{"grandchild", "wg.Go(func(){" + writeA + "});s.Bytes=new(int);wg.Wait()"},
		{"through cycle", "a:=&leaf.Link{Value:new(1)};a.Next=a;wg.Go(func(){mu.Lock();*a.Next.Next.Value++;mu.Unlock()});a.Next=&leaf.Link{};wg.Wait();println(*p.B.Bytes)"},
		{"conditional link", writeA + "wg.Wait();if *s.Bytes==1 {p.A=&leaf.State{Bytes:new(2)}};println(*p.A.Bytes)"},
		{"overwrite via alias", "q:=p.B;" + writeA + "*q=leaf.State{};wg.Wait()"},
		{"jump between versions", "goto L; s.Bytes=new(4); L:" + writeA + "wg.Wait()"},
		{"worker assignment", writeA + "wg.Go(func(){mu.Lock();p.B=s;mu.Unlock()});wg.Wait()"},
		{"prefix after sibling", nested + "alias.Paths[0]=leaf.Pair{A:s};wg.Wait()"},
		{"root after sibling", nested + "*alias=leaf.Routes[leaf.Pair]{};wg.Wait()"},
		{"link after sibling", nested + "alias.Paths[0].A=s;wg.Wait()"},
		{"selected link after sibling", nested + "if c.Written==0{alias.Paths[0].B=s};if c.Written==1{alias.Paths[0].A=s};wg.Wait()"},
		{"pointee after sibling", nested + "s.Bytes=new(9);wg.Wait()"},
		{"missing nested join", nested + "println(*p.B.Bytes)"},
		{"nested alias before join", "x:=&[1]leaf.Pair{{A:s,B:s}};q:=x;wg.Go(func(){mu.Lock();*x[0].A.Bytes++;mu.Unlock()});if c.Written==0 {q[0].A=p.B};wg.Wait()"},
		{"nested selected loan", "d:=&leaf.State{Bytes:new(3)};x:=[1]leaf.Pair{{A:p.A}};if c.Written==1{x[0].A=d};wg.Go(func(){mu.Lock();*x[0].A.Bytes++;mu.Unlock()});d.Bytes=new(5);wg.Wait()"},
		{"inline prefix", "a:=[1]leaf.State{{Bytes:p.A.Bytes}};wg.Go(func(){mu.Lock();*a[0].Bytes++;mu.Unlock()});a[0].Bytes=new(4);wg.Wait()"},
		{"root replacement", writeA + "p=&leaf.Pair{A:s};wg.Wait()"},
		{"replace record", writeA + "*s=leaf.State{};wg.Wait()"},
		{"observe link", writeA + "wg.Wait();println(p.A==p.B)"},
		{"take address", writeA + "wg.Wait();q:=&p.A.Bytes;println(**q)"},
		{"uninitialized", "q:=&leaf.Pair{A:s};" + writeA + "wg.Go(func(){mu.Lock();*q.B.Bytes++;mu.Unlock()});wg.Wait()"},
		{"retained closure", "defer func(){println(*p.A.Bytes)}();" + writeA + "wg.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedGraphSource)
			write(t, dir, "main.go", start+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
