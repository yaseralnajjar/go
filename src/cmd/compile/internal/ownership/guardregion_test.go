// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestGuardRegions(t *testing.T) {
	t.Run("fields", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "main.go", `package main
import "sync"
var mu,other sync.Mutex
type row struct{ n int; buckets [2]int }
var state row
func main(){
 mu.Lock();state.n++;mu.Unlock()
 other.Lock();state.buckets[0]++;other.Unlock()
 mu.Lock();n:=state.n;mu.Unlock()
 other.Lock();b:=state.buckets;other.Unlock()
 println(n,b[0])
}`)
		checkProfiles(t, dir, "1 1\n")
	})
	t.Run("workers", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "main.go", `package main
import "sync"
type bucket struct{ a,b int }
type table struct{ records [8]bucket }
func input()int{return 5}
func main(){
 p:=new(table)
 i:=input()
 if i<0 || i>=8{return}
 q:=&p.records[i]
 a:=&q.a
 b:=&q.b
 i=0
 var left sync.Mutex
 var right sync.RWMutex
 var wg sync.WaitGroup
 for n:=range 8{
  wg.Go(func(){
   wg.Go(func(){left.Lock();*a+=n;left.Unlock()})
   wg.Go(func(){right.Lock();*b++;right.Unlock()})
  })
 }
 wg.Wait()
 println(p.records[5].a,p.records[5].b,p.records[i].a)
}`)
		checkProfiles(t, dir, "28 8 0\n")
	})
	t.Run("import", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "stats/stats.go", `package stats
import "sync"
var left,right sync.RWMutex
type point struct{x,y int}
var buckets [4]point
func Add(i int) {
 left.Lock();buckets[i&3].x++;left.Unlock()
 right.Lock();buckets[i&3].y+=2;right.Unlock()
}
func Read(i int) (int,int) {
 left.RLock();x:=buckets[i&3].x;left.RUnlock()
 right.RLock();y:=buckets[i&3].y;right.RUnlock()
 return x,y
}`)
		write(t, dir, "main.go", `package main
import "example.org/check/stats"
func main(){
 for i:=range 16{stats.Add(i)}
 a,b:=stats.Read(2)
 println(a,b)
}`)
		checkProfiles(t, dir, "4 8\n")
	})
}

func TestGuardRegionConflict(t *testing.T) {
	const src = `package main
import "sync"
var left,right sync.RWMutex
type point struct{x,y int}
var buckets [4]point
func update(i int){
 left.Lock();buckets[i&3].x++;left.Unlock()
`
	for _, tc := range []struct{ name, body string }{
		{"whole array", "right.Lock();buckets=[4]point{};right.Unlock()"},
		{"whole element", "right.Lock();buckets[2]=point{};right.Unlock()"},
		{"field", "right.Lock();buckets[3].x++;right.Unlock()"},
		{"read", "right.RLock();v:=buckets[0];right.RUnlock();println(v.x)"},
		{"overlapping masks", "right.Lock();buckets[i&1].x++;right.Unlock()"},
		{"hidden index", "right.Lock();buckets[buckets[1].x&3].y++;right.Unlock()"},
		{"unlocked sibling", "buckets[0].y++"},
		{"shared reader", "right.RLock();buckets[1].y++;right.RUnlock()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+tc.body+"}\nfunc main(){update(1)}")
			rejectProfiles(t, dir)
		})
	}
}

// The declaration alone also qualifies as an immutable table. An earlier
// function must not read through that path once a later writer uses a lock.
func TestGuardTableAccess(t *testing.T) {
	const read = "func read()int{return rows[0].value}\n"
	const writeRow = "func change(){mu.Lock();rows[0].value++;mu.Unlock()}\n"
	for _, body := range []string{read + writeRow, writeRow + read} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
import "sync"
var mu sync.Mutex
type row struct{value int}
var rows [2]row
`+body+`func main(){change();println(read())}`)
		rejectProfilesWith(t, dir, "outside its critical section")
	}
}

func TestGuardMatrix(t *testing.T) {
	const source = `package main
import "sync"
type pair struct{ a,b int }
var data [4][8]pair
var left,right sync.Mutex
func store(i,j int) {
 left.Lock();data[i&3][j&7].a++;left.Unlock()
 right.Lock();data[j&3][i&7].`
	const end = `++;right.Unlock()
}
func main(){store(1,1);println("ok")}`
	dir := setup(t)
	write(t, dir, "main.go", source+"b"+end)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", source+"a"+end)
	rejectProfiles(t, dir)
}

// A dynamic subscript inside a selected record cannot access a field
// between the end of one array and the beginning of the next one.
func TestGuardRowGaps(t *testing.T) {
	const source = `package main
import "sync"
type row struct{count int; data [8]int; total int}
var rows [4]row
var meta, values sync.Mutex
func set(i,j int){
 meta.Lock()
 rows[i&3].count++
 rows[i&3].total++
 meta.Unlock()
 values.Lock()
 rows[i&3].`
	const end = `++
 values.Unlock()
}
func main(){for i:=range 16{set(i,i>>1)};println("ok")}`
	dir := setup(t)
	write(t, dir, "main.go", source+"data[j&7]"+end)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", source+"total"+end)
	rejectProfiles(t, dir)
}
