// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"os"
	"testing"
)

func TestSequenceOrder(t *testing.T) {
	dir := setup(t)
	source, err := os.ReadFile("testdata/bench/sequence/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(source))
	checkProfiles(t, dir, "ok\n")
	checkNoAllocations(t, dir, []byte("ok\n"))
}

const sequencePrelude = `package main
import "sync"
type node struct {value int;next *node}
func main(){
	var mu sync.Mutex
	var wg sync.WaitGroup
`

func TestSequenceWriters(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"worker tree", `
 var data []int
 for range 3{
  wg.Go(func(){for range 6{
   wg.Go(func(){mu.Lock();data=append(data,1);mu.Unlock()})
  }})
 }
 wg.Wait()
 println(len(data))`, "18\n"},
		{"branch order", `
 var log []int
 var head *node
 n:=0
 for range 4 {
  wg.Go(func(){
   for range 4 {
    wg.Go(func(){
     mu.Lock()
     n++
     if n%3==0 {
      log=append(log,-n)
      head=&node{-n,head}
     } else if n%3==1 {
      log=append(log,n)
      head=&node{n,head}
     } else {
      head=&node{0,head}
      log=append(log,0)
     }
     mu.Unlock()
    })
   }
  })
 }
 wg.Wait()
 sum:=0
 for i,v:=range log {
  k:=i+1
  if k%3==0 && v!= -k || k%3==1 && v!=k || k%3==2 && v!=0{return}
  sum+=v
 }
 for x:=head;x!=nil;x=x.next{
  v:=x.value
  if n%3==0 && v!= -n || n%3==1 && v!=n || n%3==2 && v!=0{return}
  n--
  if n<0||n>=len(log){return}
  if log[n]!=v{return}
 }
 println(n,len(log),sum)`, "0 16 6\n"},
		{"nested pairs", `
 var data []int
 for i:=range 8{
  wg.Go(func(){
   mu.Lock()
   if i<4 {
    data=append(data,i)
    data=append(data,i+10)
   } else {
    data=append(data,i+10)
    data=append(data,i)
   }
   mu.Unlock()
  })
 }
 wg.Wait()
 sum:=0
 for _,v:=range data{sum+=v}
 println(len(data),sum)`, "16 136\n"},
		{"tree order", `
 var log []int
 var head *node
 n:=0
 for range 4{
  wg.Go(func(){
   for range 4{
    wg.Go(func(){
     mu.Lock()
     n++
     log=append(log,n)
     head=&node{n,head}
     mu.Unlock()
    })
   }
  })
 }
 wg.Wait()
 for i,x:=range log {if x!=i+1{return}}
 for x:=head;x!=nil;x=x.next{if x.value!=n{return};n--}
 if n==0 && len(log)==16{println("ok")}`, "ok\n"},
		{"tree mixed", `
 var log []int
 for i:=range 2{
  wg.Go(func(){
   for j:=range 4{wg.Go(func(){mu.Lock();log=append(log,4*i+j);mu.Unlock()})}
   wg.Go(func(){mu.Lock();log=append(log,10);mu.Unlock()})
  })
 }
 wg.Go(func(){mu.Lock();log=append(log,11);mu.Unlock()})
 wg.Wait()
 sum:=0
 for _,x:=range log{sum+=x}
 println(len(log),sum)`, "11 59\n"},
		{"producers", `
	var head *node
	for i:=range 4 {
		wg.Go(func(){mu.Lock();head=&node{i,head};mu.Unlock()})
	}
	wg.Go(func(){mu.Lock();head=&node{7,head};mu.Unlock()})
	wg.Wait()
	sum:=0
	for p:=head;p!=nil;p=p.next{sum+=p.value}
	println(sum)`, "13\n"},
		{"pairs", `
	var head *node
	for i:=range 8 {
		wg.Add(1)
		go func(){
			defer wg.Done()
			mu.Lock()
			head=&node{i,head}
			head=&node{i+10,head}
			mu.Unlock()
		}()
	}
	wg.Wait()
	sum:=0
	prev:=0
	for p:=head;p!=nil;p=p.next{
		if p.value<10 && prev!=p.value+10{return}
		prev=p.value
		sum+=prev
	}
	println(sum)`, "136\n"},
		{"index", `
	var data []int
	for i:=range 4 {
		wg.Go(func(){mu.Lock();data=append(data,i);mu.Unlock()})
	}
	wg.Wait()
	println(len(data),data[0]+data[1]+data[2]+data[3])`, "4 6\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sequencePrelude+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestSequenceComposite(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
type node struct{ index int; weight int; next *node }
type pair struct{ flags [2]int }
func main() {
 var mu sync.Mutex
 var wg sync.WaitGroup
 var head *node
 var rows []pair
 for i:=range 8 {
  wg.Go(func(){
   mu.Lock()
   head=&node{next:head,weight:i+1,index:i}
   rows=append(rows,pair{[2]int{i,i+1}})
   mu.Unlock()
  })
 }
 wg.Wait()
 total:=0
 for p:=head;p!=nil;p=p.next {total+=p.weight-p.index}
 for _,r:=range rows {total+=r.flags[1]-r.flags[0]}
 println(total)
}
`)
	checkProfiles(t, dir, "16\n")
	checkNoAllocations(t, dir, []byte("16\n"))
}

func TestSequenceImportedRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/record.go", `package leaf
type Record struct{Count,Weight int}
func Sample()Record{return Record{2,5}}`)
	write(t, dir, "main.go", `package main
import ("sync";"example.org/check/leaf")
func main(){
	var mu sync.Mutex
	var wg sync.WaitGroup
	var records []leaf.Record
	r:=leaf.Sample()
	for range 8 {
		wg.Go(func(){mu.Lock();records=append(records,r);mu.Unlock()})
	}
	wg.Wait()
	sum:=0
	for _,x:=range records{sum+=x.Count*x.Weight}
	println(sum)
}`)
	checkProfiles(t, dir, "80\n")
}

func TestSequencePrefix(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"additional write", `
 var data []int
 for i:=range 2{
  wg.Go(func(){
   mu.Lock()
   data=append(data,1)
   if i==0{data=append(data,1)}
   mu.Unlock()
  })
 }
 wg.Wait()
 println(len(data))`, "3\n"},
		{"empty", `
 var data []int
 var head *node
 for i:=range 3 {
    wg.Go(func(){mu.Lock();if i<0 {data=append(data,i);head=&node{i,head}};mu.Unlock()})
 }
 wg.Wait()
 for range data{return}
 for p:=head;p!=nil;p=p.next{return}
 println(len(data))`, "0\n"},
		{"nested", `
 var data []int
 var head *node
 for i:=range 2{
   wg.Go(func(){
    for j:=range 3{
     wg.Go(func(){
      mu.Lock()
      if i==0{
       if j!=0 {
        data=append(data,j)
        head=&node{j,head}
       }
      } else {
       data=append(data,3)
       data=append(data,4)
       head=&node{3,head}
       head=&node{4,head}
      }
      mu.Unlock()
     })
    }
   })
 }
 wg.Wait()
 s,n:=0,0
 for p:=head;p!=nil;p=p.next{s+=p.value;n++}
 total:=0
 for i,x:=range data{if data[i]!=x{return};total+=x}
 for _,x:=range data{total+=x}
 for i:=0;i<len(data);i++{j:=i;total+=data[j]}
 if len(data)>0 && data[0]==0{return}
 println(len(data),total,n,s)`, "8 72 8 24\n"},
		{"multiple", `
 var a,b []int
 for i:=range 5{
  wg.Go(func(){mu.Lock();if i%2==0{a=append(a,i)}else{b=append(b,i)};mu.Unlock()})
 }
 wg.Wait()
 s:=0
 for _,x:=range a{s+=x}
 for _,x:=range b{s+=x}
 println(len(a),len(b),s)`, "3 2 10\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sequencePrelude+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestSequenceReject(t *testing.T) {
	const start = "var data []int;"
	const push = "data=append(data,1);"
	const locked = "mu.Lock();" + push + "mu.Unlock()"
	const launch = "wg.Go(func(){" + locked + "});"
	const done = "wg.Wait();"
	const read = "println(len(data))"
	const partial = start + "for i:=range 2{wg.Go(func(){mu.Lock();if i==0{" + push + "};mu.Unlock()})};" + done
	for _, tc := range []struct{ name, body string }{
		{"different sequence", start + "var other []int;for i:=range 2{wg.Go(func(){mu.Lock();if i==0{" + push + "};if i<0{other=append(other,i)};mu.Unlock()})};" + done + "for i:=range data{println(other[i])}"},
		{"unguarded prefix", partial + "println(data[0])"},
		{"past prefix", partial + "if len(data)>=1{println(data[1])}"},
		{"updated prefix index", partial + "for i:=range data{i++;println(data[i])}"},
		{"stale prefix index", partial + "for i:=0;i<len(data);i++{j:=i;i++;println(data[i],j)}"},
		{"negative prefix index", partial + "for i:=-1;i<len(data);i++{println(data[i])}"},
		{"unrelated prefix", partial + "if len(data)<2{println(data[0])}"},
		{"prefix before wait", start + "for i:=range 2{wg.Go(func(){mu.Lock();if i==0{" + push + "};mu.Unlock()})};" + read + ";" + done},
		{"branch read", start + "wg.Go(func(){mu.Lock();if len(data)==0{" + push + "}else{" + push + "};mu.Unlock()});" + done + read},
		{"branch escape", start + "for i:=range 2{wg.Go(func(){mu.Lock();if i==0{mu.Unlock();return}else{" + push + "};mu.Unlock()})};" + done + read},
		{"branch fault", start + "for i:=range 2{wg.Go(func(){mu.Lock();if 8/i==0{" + push + "}else{" + push + "};mu.Unlock()})};" + done + read},
		{"tree over capacity", start + "for range 1025{wg.Go(func(){for range 1024{" + launch + "}})};" + done + read},
		{"tree alias", start + "wg.Go(func(){" + launch + "wg.Go(func(){mu.Lock();println(len(data));mu.Unlock()})});" + done + read},
		{"tree before wait", start + "wg.Go(func(){" + launch + "});" + read + ";" + done},
		{"tree mixed lock", start + "var m sync.Mutex;wg.Go(func(){" + launch + "wg.Go(func(){m.Lock();" + push + "m.Unlock()})});" + done + read},
		{"tree mutable read", "var x int;wg.Go(func(){wg.Go(func(){mu.Lock();x++;mu.Unlock()})});println(x);" + done},
		{"tree pointer escape", "p:=new(int);wg.Go(func(){wg.Go(func(){mu.Lock();*p++;mu.Unlock()})});println(p);" + done},
		{"early", start + launch + read + ";" + done},
		{"missing", start + launch + read},
		{"conditional", start + "for i:=range 2{wg.Go(func(){if i==0{return};" + locked + "})};" + done + read},
		{"repeat", start + "wg.Go(func(){for range 2{" + locked + "}});" + done + read},
		{"unguarded", start + "wg.Go(func(){" + push + "});" + launch + done + read},
		{"lock mismatch", start + launch + "var m sync.Mutex;wg.Go(func(){m.Lock();" + push + "m.Unlock()});" + done + read},
		{"length during publication", start + "wg.Go(func(){mu.Lock();data=append(data,len(data));mu.Unlock()});" + done + read},
		{"alias", start + launch + done + "s:=data;println(s[0])"},
		{"capacity", start + launch + done + "println(cap(data))"},
		{"mutation during range", start + launch + done + "for _,v:=range data{data[0]=v}"},
		{"replace link", "var h *node;for i:=range 2{wg.Go(func(){mu.Lock();h=&node{i,nil};mu.Unlock()})};" + done + "println(h.value)"},
		{"leak cursor", "var h *node;wg.Go(func(){mu.Lock();h=&node{1,h};mu.Unlock()});" + done + "var q *node;for p:=h;p!=nil;p=p.next{q=p};println(q.value)"},
		{"relink", "var h *node;wg.Go(func(){mu.Lock();h=&node{1,h};mu.Unlock()});" + done + "for p:=h;p!=nil;p=p.next{p.next=nil}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sequencePrelude+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
