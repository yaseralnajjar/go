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
		{"incremented index", `
import "sync"
type Box struct { a [2]int }
func main() {
 var mu sync.RWMutex
 var wg sync.WaitGroup
 p:=new(Box)
 q:=&p.a[1]
 i:=0
 i++
 r:=&p.a[i]
 i=0
 wg.Go(func(){mu.Lock();*q++;mu.Unlock()})
 wg.Wait()
 println(*r)
}`, "1\n"},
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
		{"worker paths", `
import "sync"
type counts struct {requests, total int}
type table struct {bins [4][8]counts}
func main(){
 t:=new(table)
 var mu sync.Mutex
 var wg sync.WaitGroup
 for i:=range 16{
  wg.Go(func(){
   a:=t
   k:=i&3
   row:=&a.bins[k]
   k=0
   wg.Go(func(){
    j:=i&7
    p:=&row[j]
    q:=&p.total
    j=1
    mu.Lock()
    p.requests++
    *q+=i+j
    mu.Unlock()
   })
  })
 }
 wg.Wait()
 println(t.bins[2][6].requests,t.bins[2][6].total,t.bins[0][0].total)
}`, "2 22 10\n"},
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

// Publication and guard checks see the original entry-frame object
// even when only a descendant writes through a worker-local path.
func TestWorkerCellPaths(t *testing.T) {
	const start = `package main
import "sync"
type value struct{ a [4]int }
func main(){
 var mu sync.RWMutex
 var wg sync.WaitGroup
 p:=new(value)
 wg.Go(func(){
  r:=&p.a[1]
  wg.Go(func(){
   q:=r
`
	const end = `
  })
 })
 wg.Wait()
 println(p.a[1])
}`
	const writeLocked = "mu.Lock();*q++;mu.Unlock();"
	t.Run("copy", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "main.go", start+writeLocked+end)
		checkProfiles(t, dir, "1\n")
	})
	for _, tc := range []struct{ name, body string }{
		{"replace parent", "r=&p.a[0];" + writeLocked},
		{"observe", writeLocked + "println(q)"},
		{"replace", "q=&p.a[0];" + writeLocked},
		{"unguarded read", writeLocked + "println(*q)"},
		{"reader writes", "mu.RLock();*q++;mu.RUnlock()"},
		{"different guards", writeLocked + "var other sync.Mutex;other.Lock();*r++;other.Unlock()"},
		{"view", writeLocked + "s:=p.a[:];println(s[1])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+end)
			rejectProfiles(t, dir)
		})
	}
}

// A fresh declaration in each iteration must capture that iteration's
// value. Shadowed names do not change the parent path or its storage.
func TestScopedCellPaths(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"conditional workers", `
import "sync"
type row struct { total [8]int }
type state struct { counters [2]row }
func main(){
 p:=new(state)
 var wg sync.WaitGroup
 var mu sync.Mutex
 for i:=range 8{
  wg.Go(func(){
   if i&1!=0{
    q:=&p.counters[1]
    for k:=range 8{
     x:=&q.total[k]
     mu.Lock()
     *x+=i+k
     mu.Unlock()
    }
   }
  })
 }
 wg.Wait()
 println(p.counters[1].total[3],p.counters[1].total[7],p.counters[0].total[3])
}`, "28 44 0\n"},
		{"package branches", `
type table struct{ slots [4]int }
var p=&table{[4]int{3,5,7,11}}
func get(i int)int{
 if i<0 || i>=4{return -1}
 if q:=&p.slots[i];*q>3{
  i=0
  v:=*q
  if v>5{
   q:=&p.slots[0]
   v+=*q
  }
  return v+*q+i
 }
 return 0
}
func main(){println(get(-1),get(0),get(1),get(3),get(4))}`, "-1 0 10 25 -1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// The two saved indices cross the same worker boundary. Their strides
// determine whether different locks can protect the writes.
func TestCellPathGuards(t *testing.T) {
	const start = `package main
import "sync"
type counters struct { bins [16]int }
func main(){
 data:=new(counters)
 var evens, odds sync.Mutex
 var wg sync.WaitGroup
 for i:=range 16{
  wg.Go(func(){
   k:=(i&7)*2
   even:=&data.bins[k]
`
	const end = `
   wg.Go(func(){
    evens.Lock()
    *even+=i+1
    evens.Unlock()
    odds.Lock()
    *odd++
    odds.Unlock()
   })
  })
 }
 wg.Wait()
 println(data.bins[0],data.bins[1],data.bins[14],data.bins[15])
}`
	for _, tc := range []struct{ name, decl, want string }{
		{"disjoint", "odd:=&data.bins[k+1]", "10 2 24 2\n"},
		{"same", "odd:=&data.bins[k]", ""},
		{"shifted", "odd:=&data.bins[(k+2)&15]", ""},
		{"partial", "odd:=&data.bins[k|((i>>2)&1)]", ""},
		{"late assignment", "odd:=&data.bins[k];k++", ""},
		{"out of range", "odd:=&data.bins[k+3]", ""},
		{"early publication", "odd:=&data.bins[k+1];println(*even)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.decl+end)
			if tc.want == "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}

// The outer pitch is an odd number of words. Combining it with the
// column stride alone loses both the field boundary and column parity.
func TestNestedCellGuards(t *testing.T) {
	const prefix = `package main
import "sync"
type pair struct{ hits, total int }
type bucket struct{
 tags [2]int
 slots [8]pair
 n int
}
type table struct{ rows [4]bucket }
func main(){
 p:=new(table)
 var wg sync.WaitGroup
 var a,b,c sync.Mutex
 for i:=range 32{
  wg.Go(func(){
   row:=&p.rows[i&3]
   k:=((i>>2)&3)*2
   even:=&row.slots[k]
   other:=&row.slots[`
	const update = `]
   wg.Go(func(){
    a.Lock()
    even.hits++
    a.Unlock()
    b.Lock()
    even.total+=i
    b.Unlock()
    c.Lock()
    other.`
	const end = `++
    c.Unlock()
   })
  })
 }
 wg.Wait()
 println(p.rows[1].slots[4].hits,p.rows[1].slots[4].total,p.rows[1].slots[5].hits)
}`
	for _, tc := range []struct{ name, index, field, want string }{
		{"separate columns", "k+1", "hits", "2 34 2\n"},
		{"same field", "k", "hits", ""},
		{"second field", "k", "total", ""},
		{"other iteration", "(k+2)&7", "hits", ""},
		{"overlapping rows", "(i>>2)&7", "hits", ""},
		{"past row", "k+2", "hits", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+tc.index+update+tc.field+end)
			if tc.want == "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}

// Nested workers borrow two sets of slots under different locks.
// Changing a branch can invalidate separation or the array bound.
func TestCellIndexPartitions(t *testing.T) {
	for _, tc := range []struct{ name, update, want string }{
		{"strided", "if i&4!=0 { k+=8 }", "10 2 24 2\n"},
		{"tuple", "j:=k+8; if i&4!=0 { k,j=j,k };_=j", "10 2 24 2\n"},
		{"overlap", "if i&4!=0 { k+=7 }", ""},
		{"overflow", "if i&4!=0 { k+=10 }", ""},
		{"negative", "if i&4!=0 { k-=2 }", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
type row struct { bins [16]int }
func main(){
 p:=new(row)
 var wg sync.WaitGroup
 var a,b sync.Mutex
 for i:=range 16 {
  wg.Go(func(){
   k:=(i&3)*2
   `+tc.update+`
   even:=&p.bins[k]
   odd:=&p.bins[k+1]
   k=0
   wg.Go(func(){
    a.Lock();*even+=i+1;a.Unlock()
    b.Lock();*odd++;b.Unlock()
   })
  })
 }
 wg.Wait()
 println(p.bins[0],p.bins[1],p.bins[14],p.bins[15])
}`)
			if tc.want == "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}
