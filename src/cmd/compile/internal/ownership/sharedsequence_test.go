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

func TestSequenceReject(t *testing.T) {
	const start = "var data []int;"
	const push = "data=append(data,1);"
	const locked = "mu.Lock();" + push + "mu.Unlock()"
	const launch = "wg.Go(func(){" + locked + "});"
	const done = "wg.Wait();"
	const read = "println(len(data))"
	for _, tc := range []struct{ name, body string }{
		{"early", start + launch + read + ";" + done},
		{"missing", start + launch + read},
		{"conditional", start + "for i:=range 2{wg.Go(func(){if i==0{return};" + locked + "})};" + done + read},
		{"additional write", start + "for i:=range 2{wg.Go(func(){mu.Lock();" + push + "if i==0{" + push + "};mu.Unlock()})};" + done + read},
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
