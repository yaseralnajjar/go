// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The declaration captures both coordinates. Only the underlying
// record remains shared after an index changes or a loan is copied.
func TestCellSelectors(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"package", `
type counts struct { v [4]int }
var p=&counts{[4]int{4,6,8,10}}
func get(i int) int {
 if i<0 || i>=4{return -1}
 q:=&p.v[i]
 r:=q
 i=0
 return *r+i
}
func main(){println(get(3),get(1),get(-1))}`, "10 6 -1\n"},
		{"nested workers", `
import "sync"
type block struct{ bytes, count int }
type table struct{ cells [3][5]block }
func pick(i int)int{return i}
func main(){
 row,col:=pick(2),pick(3)
 if row<0 || row>=3 || col>=5 || col<0{return}
 t:=new(table)
 p:=&t.cells[row][col]
 q:=&p.bytes
 j:=q
 row,col=1,2
 var mu sync.RWMutex
 var wg sync.WaitGroup
 for i:=range 4 {
  wg.Go(func(){
   wg.Go(func(){
    mu.Lock()
    *j+=i
    p.count++
    mu.Unlock()
   })
  })
 }
 wg.Wait()
 println(row,col,t.cells[2][3].bytes,t.cells[2][3].count,t.cells[1][2].bytes)
}`, "1 2 6 4 0\n"},
		{"reborrow", `
import "sync"
type record struct{ a [32][32]int }
func input() int{return -1}
func main(){
 p:=new(record)
 i:=input()
 row:=&p.a[i&31]
 i=2
 cell:=&row[i]
 i=0
 var wg sync.WaitGroup
 var mu sync.Mutex
 for range 2{
  for range 4{
   wg.Go(func(){mu.Lock();*cell++;mu.Unlock()})
  }
  wg.Wait()
  *cell+=10
 }
 println(p.a[31][2],p.a[0][0],i)
}`, "28 0 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestCellSelectorReject(t *testing.T) {
	const start = `package main
import "sync"
type block struct{ values [17]int }
func key()int{return 16}
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 p:=new(block)
 i:=key()
`
	const worker = `wg.Go(func(){mu.Lock();*q++;mu.Unlock()});`
	const read = `wg.Wait();println(p.values[0])`
	for _, tc := range []struct{ name, body string }{
		{"late guard", "q:=&p.values[i];if i<0||i>=17{return};" + worker + read},
		{"stale", "if i<0||i>=17{return};i++;q:=&p.values[i];" + worker + read},
		{"negative", "if i>=17{return};q:=&p.values[i];" + worker + read},
		{"unbounded", "q:=&p.values[i&31];" + worker + read},
		{"early read", "q:=&p.values[i&15];" + worker + "println(*q);" + read},
		{"mixed locks", "q:=&p.values[i&15];" + worker + "var m sync.Mutex;wg.Go(func(){m.Lock();p.values[0]++;m.Unlock()});" + read},
		{"observed address", "q:=&p.values[i&15];" + worker + read + ";println(q)"},
		{"replaced", "q:=&p.values[i&15];" + worker + "q=&p.values[0];" + read},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
