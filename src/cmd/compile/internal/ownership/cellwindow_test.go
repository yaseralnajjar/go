// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const windowWorkers = `
 a:=&leaf.Buffer{Data:make([]int,2,12)}
 a.Next=a
 alias:=a.Data[1:9:10]
 v:=alias[1:5:6]
 v[0]=7
 for i:=range 8 {
  wg.Go(func(){mu.Lock();bridge.Input(a)[2:6:8][i&3]+=i;mu.Unlock()})
 }
`

func TestSharedWindows(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"overlap", windowWorkers + `
 wg.Wait()
 println(alias[1],len(alias),cap(alias),v[2],len(v),cap(v))
 a.Data=make([]int,4)
 wg.Go(func(){mu.Lock();v[2]++;mu.Unlock()})
 wg.Wait()
 println(alias[3],a.Data[2])`, "11 8 9 8 4 5\n9 0\n"},
		{"range", windowWorkers + `
 wg.Wait()
 total:=0
 for i:=range 4 {total+=v[i]}
 println(total)`, "35\n"},
		{"narrow index", `
 a:=&leaf.Buffer{Data:make([]int,0,260)}
 a.Next=a
 v:=bridge.Input(a)[:259][255:]
 for i:=range 8{
  wg.Go(func(){mu.Lock();v[uint8(i&3)]+=i;mu.Unlock()})
 }
 wg.Wait()
 println(a.Data[:1][0],a.Data[:259][258],len(v),cap(v))`, "0 10 4 5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkProfiles(t, projectionProgram(t, workerMain+tc.body+"}"), tc.want)
		})
	}
}

// Each invalid subscript could point at a real element if checked
// against the backing storage instead of the corresponding view.
func TestSharedWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"before", "wg.Wait();i:=-1;println(v[i])"},
		{"after", "wg.Wait();println(v[4])"},
		{"limit", "wg.Wait();println(v[:6][0])"},
		{"root", "wg.Wait();i:=3;println(a.Data[i])"},
		{"range", "wg.Wait();for i:=range 5{println(v[i])}"},
		{"reassigned", "wg.Wait();for i:=range 4{i++;println(v[i])}"},
		{"hidden bound", "wg.Wait();i:=4;if v[0]>0{i=6};println(v[:i][0])"},
		{"early", "println(alias[3]);wg.Wait()"},
		{"guard", "var m sync.Mutex;wg.Go(func(){m.Lock();v[0]++;m.Unlock()});wg.Wait()"},
		{"address", "p:=&v[1];*p=2;wg.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejectProfiles(t, projectionProgram(t, workerMain+windowWorkers+tc.body+"}"))
		})
	}
}

// The index belongs to the borrow. Changing it before launch cannot
// redirect a worker, including when the pointer crosses another frame.
func TestWindowBorrow(t *testing.T) {
	for _, tc := range []struct{ name, program, want string }{
		{"imported", `package main
import ("sync"; "example.org/check/leaf"; "example.org/check/bridge")
func pick()int{return 3}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 a:=&leaf.Buffer{Data:make([]int,0,12)}
 a.Next=a
 v:=bridge.Input(a)[1:9:10]
 i:=pick()
 if i<0 || i>=4{return}
 p:=&v[1:5:6][i]
 i=0
 for k:=range 8 {wg.Go(func(){mu.Lock();*p+=k;mu.Unlock()})}
 wg.Wait()
 println(i,*p,v[4],a.Data[:6][5])
}`, "0 28 28 28\n"},
		{"fields", `package main
import "sync"
type row struct{ bins [3]int; total int }
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 s:=make([]row,6)
 rows:=s[1:5]
 for i:=range 8{
  wg.Go(func(){
   k:=i&3
   p:=&rows[k]
   x:=&p.bins[i&1]
   k=0
   wg.Go(func(){mu.Lock();*x+=i; p.total++;mu.Unlock()})
  })
 }
 wg.Wait()
 println(s[2].bins[1],s[2].total,s[0].total,rows[3].bins[1])
}`, "6 2 0 10\n"},
		{"phases", `package main
import "sync"
func count() int{return 3}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 a:=make([]int,6)
 n:=count()
 if n<1||n>4{return}
 for range 3{
  for i:=range n {
   p:=&a[1:5][i&3]
   wg.Go(func(){mu.Lock();*p++;mu.Unlock()})
   wg.Go(func(){mu.Lock();*p+=i;mu.Unlock()})
  }
  wg.Wait()
 }
 println(a[0],a[1],a[2],a[3],a[4])
}`, "0 3 6 9 0\n"},
		{"narrow", `package main
import "sync"
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 a:=make([]int,2,260)
 for i:=range 8{
  k:=uint8(i&3)
  p:=&a[255:259][k]
  q:=p
  k=0
  wg.Go(func(){mu.Lock();*q+=i;mu.Unlock()})
 }
 wg.Wait()
 println(a[0],a[:259][258])
}`, "0 10\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkProfiles(t, projectionProgram(t, tc.program), tc.want) })
	}
}

func TestWindowBorrowReject(t *testing.T) {
	const start = `package main
import "sync"
func pick()int{return 2}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 s:=make([]int,10)
 v:=s[2:6:7]
 i:=pick()
`
	const launch = "wg.Go(func(){mu.Lock();*p++;mu.Unlock()});"
	const borrow = "p:=&v[i&3];"
	for _, tc := range []struct{ name, body string }{
		{"late", "p:=&v[i];if i<0||i>=4{return};" + launch + "wg.Wait()"},
		{"stale", "if i<0||i>=4{return};i++;p:=&v[i];" + launch + "wg.Wait()"},
		{"negative", "i=-1;p:=&v[i];" + launch + "wg.Wait()"},
		{"capacity", "i=4;p:=&v[i];" + launch + "wg.Wait()"},
		{"early", borrow + launch + "println(s[4]);wg.Wait()"},
		{"lock", borrow + launch + "var other sync.Mutex;wg.Go(func(){other.Lock();s[4]++;other.Unlock()});wg.Wait()"},
		{"replace", borrow + launch + "p=&s[0];wg.Wait()"},
		{"identity", borrow + launch + "wg.Wait();println(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) { rejectProfiles(t, projectionProgram(t, start+tc.body+"}")) })
	}
}

// The outer branch can redirect a cyclic path to either window.
// The worker changes its index after borrowing, before taking the lock.
const selectedWindow = workerMain + `
 s:=make([]int,0,12)
 a:=&leaf.Buffer{Data:s[1:5:5]}
 b:=&leaf.Buffer{Data:s[6:10:11]}
 a.Next=a
 b.Next=b
`

func TestSelectedBorrow(t *testing.T) {
	for _, tc := range []struct{ name, cond, want string }{
		{"redirect", "1", "0 0 4 10\n"},
		{"retain", "0", "4 10 0 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := selectedWindow + `
 if choose()!=0{a.Next=b}
 for i:=range 8{
  wg.Go(func(){
   j:=i&3
   addr:=&bridge.Input(a)[j]
   p:=addr
   j=0
   mu.Lock()
   *p+=i
   mu.Unlock()
  })
 }
 wg.Wait()
 println(a.Data[0],a.Data[3],b.Data[0],b.Data[3])
}
func choose()int{return ` + tc.cond + "}"
			checkProfiles(t, projectionProgram(t, src), tc.want)
		})
	}
}

func TestSelectedBorrowReject(t *testing.T) {
	const start = selectedWindow + `
 if choose()!=0{a.Next=b}
 for i:=range 8{
  wg.Go(func(){
`
	const end = `
  })
 }
 wg.Wait()
}
func choose()int{return 0}
`
	const borrow = "p:=&bridge.Input(a)[i&3];"
	const write = "mu.Lock();*p++;mu.Unlock()"
	for _, tc := range []struct{ name, body string }{
		{"unguarded", borrow + "mu.Lock();mu.Unlock();*p++"},
		{"escape", borrow + "println(p);" + write},
		{"side effect", "p:=&bridge.Input(a)[(choose()+i)&3];" + write},
		{"shorter arm", "p:=&bridge.Input(a)[:5][i&3];" + write},
		{"replace", borrow + "p=&b.Data[0];" + write},
		{"alias lock", borrow + "var other sync.Mutex;other.Lock();b.Data[0]++;other.Unlock();" + write},
	} {
		t.Run(tc.name, func(t *testing.T) { rejectProfiles(t, projectionProgram(t, start+tc.body+end)) })
	}
}
func TestLaunchInputsReject(t *testing.T) {
	const start = `package main
import "sync"
func next(i int)int{return i}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 s:=make([]int,4)
 var total int
 for i:=range 4{
`
	const end = `
 wg.Go(func(){mu.Lock();*p++;total++;mu.Unlock()})
 }
 wg.Wait()
 println(total)
}`
	for _, tc := range []struct{ name, body string }{
		{"key", "i=0;p:=&s[i&3]"},
		{"shared", "k:=(total+i)&3;p:=&s[k]"},
		{"call", "k:=next(i);p:=&s[k&3]"},
		{"outer", "total=i;p:=&s[i&3]"},
		{"skip", "if i==1{continue};p:=&s[i&3]"},
		{"trap", "k:=1/i;p:=&s[k&3]"},
		{"bound", "p:=&s[:3][i&3]"},
	} {
		t.Run(tc.name, func(t *testing.T) { rejectProfiles(t, projectionProgram(t, start+tc.body+end)) })
	}
}

// The header belongs to the declaration. Neither mutating an endpoint
// nor lifting an element into another frame may change its coordinates.
func TestSharedHeaders(t *testing.T) {
	const start = `package main
import "sync"
func choose()int{return 3}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 s:=make([]int,0,16)
`
	for _, tc := range []struct{ name, program, want string }{
		{"rebind", start + `
 i:=choose()
 v:=s[i&3:8]
 v=s[2:8]
 wg.Go(func(){mu.Lock();v[2]++;mu.Unlock()})
 wg.Wait()
 println(s[:8][5],s[:8][4],len(v),cap(v))
}`, "0 1 6 14\n"},
		{"three bounds", start + `
 i:=choose()
 v:=s[i&3:8+(i&1):12+(i&3)]
 i=0
 w:=v[1:]
 p:=&w[0]
 for k:=range 4{
  wg.Go(func(){mu.Lock(); w[k&3]+=k;*p++;mu.Unlock()})
 }
 wg.Wait()
 println(len(v),cap(v),len(w),cap(w),i,s[:8][4],v[4])
}`, "6 12 5 11 0 4 3\n"},
		{"phases", start + `
 for round:=range 4{
  i:=round&3
  v:=s[i:i+4:i+6]
  for k:=range 4{
   wg.Go(func(){mu.Lock();v[k&3]++;mu.Unlock()})
  }
  wg.Wait()
  println(len(v),cap(v),v[0],v[3])
 }
}`, "4 6 1 1\n4 6 2 1\n4 6 3 1\n4 6 4 1\n"},
		{"launch", start + `
 for k:=range 4{
  i:=k&3
  v:=s[i:i+4:i+6]
  p:=&v[1]
  wg.Go(func(){mu.Lock();*p+=k;mu.Unlock()})
 }
 wg.Wait()
 println(s[:5][4],s[:3][2])
}`, "3 1\n"},
		{"nested", start + `
 for k:=range 4{
  wg.Go(func(){
   i:=k&3
   v:=s[i:i+4]
   wg.Go(func(){mu.Lock();v[1]+=k;mu.Unlock()})
  })
 }
 wg.Wait()
 println(s[:5][4],s[:3][2])
}`, "3 1\n"},
		{"imported", workerMain + `
 a:=&leaf.Buffer{Data:make([]int,0,16)}
 a.Next=a
 for i:=range 4{
  v:=bridge.Input(a)[i:i+6:i+8]
  u:=v[1:5]
  p:=&u[2]
  wg.Go(func(){mu.Lock();*p++;mu.Unlock()})
  wg.Wait()
 }
 println(a.Data[:8][2],a.Data[:8][6])
}`, "0 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkProfiles(t, projectionProgram(t, tc.program), tc.want) })
	}
}

func TestSharedHeaderReject(t *testing.T) {
	const start = `package main
import "sync"
func choose()int{return 3}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 s:=make([]int,0,16)
 i:=choose()
`
	const end = `
 wg.Go(func(){mu.Lock();v[2]++;mu.Unlock()})
 wg.Wait()
 println(s[:8][5])
}`
	for _, tc := range []struct{ name, body string }{
		{"order", "v:=s[i&7:6]"},
		{"overlap", "v:=s[i&3:4:3+(i&3)]"},
		{"short", "v:=s[i&3:5]"},
		{"overflow", "k:=uint8(i);v:=s[k:k+4]"},
		{"negative", "v:=s[i-4:7]"},
		{"capacity", "k:=i&3;v:=s[k:k+4:k+14]"},
		{"narrow", "k:=i&3;v:=s[k:k+4:k+5][:6]"},
		{"call", "v:=s[(i+choose())&3:8]"},
		{"trap", "v:=s[(1/i)&3:8]"},
		{"rebind before join", "v:=s[i&3:8];wg.Go(func(){mu.Lock();v[0]++;mu.Unlock()});v=s[2:8]"},
		{"escape", "v:=s[i&3:8];println(v)"},
		{"guard", "v:=s[i&3:8];wg.Go(func(){s[:8][5]++})"},
	} {
		t.Run(tc.name, func(t *testing.T) { rejectProfiles(t, projectionProgram(t, start+tc.body+end)) })
	}
}
