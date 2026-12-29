// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestVersionRanges(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"copy direction", `import "sync/atomic"
func main(){
 var p atomic.Pointer[int]
 p.Store(new(7))
 saved:=p.Load()
 next:=saved
 next=new(2)
 p.Store(next)
 if *saved!=7 {panic("old value")}
 println(*saved,*p.Load())
}`, "7 2\n"},
		{"generic exchange", `import ("sync/atomic"; "example.org/check/item")
type record = item.Config[int]
func main(){
 var a,b atomic.Pointer[record]
 initial:=&record{Data:[4]int{2:5}}
 a.Store(initial)
 b.Store(a.Load())
 saved:=b.Load()
 ok:=a.CompareAndSwap(saved,&record{Data:[4]int{2:9}})
 if a.Load().Data[2]<5 || saved.Data[2]>5 { panic("range") }
 println(ok,saved==initial,a.Load()!=saved,a.Load().Data[2])
}`, "true true true 9\n"},
		{"worker", `import ("sync"; "sync/atomic"; "example.org/check/item")
type record = item.Config[int]
func main() {
 var state atomic.Pointer[record]
 state.Store(&record{Data:[4]int{2:1, 3}})
 var wg sync.WaitGroup
 for range 4 {
  wg.Go(func(){
   for range 256{
    old:=state.Load()
    if old.Data[2]<1 || old.Data[2]>40 || old.Data[1]!=0 {panic("range")}
    if old.Data[3]>=3 { } else {panic("tail")}
   }
  })
 }
 for i:=range 40{
  next:=i+1
  state.Store(&record{Data:[4]int{2:next, i+3}})
 }
 wg.Wait()
 println(state.Load().Data[2])
}`, "40\n"},
		{"guarded", `import "sync"
type record struct{V int}
var current=&record{V:5}
var mu sync.Mutex
func read() int{
 mu.Lock()
 saved:=current
 mu.Unlock()
 copy:=saved
 if copy.V<=4 {panic("below minimum")}
 return copy.V
}
func main(){
 mu.Lock()
 current=&record{V:12}
 mu.Unlock()
 println(read())
}`, "12\n"},
		{"capture", `import "sync"
func main(){
 p:=new(4)
 var mu sync.Mutex
 var wg sync.WaitGroup
 wg.Go(func(){mu.Lock();old:=p;p=new(8);mu.Unlock();if *old>8 {panic("too large")}})
 wg.Wait()
 println(*p)
}`, "8\n"},
		{"effects", `import "sync/atomic"
func main(){
 var a,b atomic.Pointer[int]
 a.Store(new(1))
 b.Store(new(10))
 if *a.Swap(new(2))>=*b.Swap(new(11)) {panic("disjoint")}
 if *a.Load()<1 && *b.Swap(new(12))>9 {panic("skipped")}
 if !(*a.Swap(new(3))<=3) {panic("nested")}
 println(*a.Load(), *b.Load())
}`, "3 11\n"},
		{"carry", `import "sync/atomic"
type Pair struct {A,B int}
func main(){
 var a,b atomic.Pointer[Pair]
 a.Store(&Pair{2,4})
 b.Store(&Pair{6,8})
 for i:=range 40 {
  copy:=a.Load()
  b.Store(&Pair{copy.B,i})
  a.Store(&Pair{b.Load().A,copy.A})
  if a.Load().B<2 || b.Load().A>6 {panic("outside cycle")}
 }
 println(a.Load().A,a.Load().B,b.Load().A,b.Load().B)
}`, "2 4 2 39\n"},
		{"overlap", `import "sync/atomic"
func main(){
 var p atomic.Pointer[int]
 p.Store(new(0))
 for i:=range 4{
  old:=p.Swap(new(i+1))
  if *old == 2 {println("two")} else {println(*old)}
 }
}`, "0\n1\ntwo\n3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "item/item.go", "package item\ntype Config[T any] struct{Label byte; Data [4]T}")
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestVersionRangeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"initial zero", "p.Store(new(R));p.Store(&R{A:1});if p.Load().A==0{panic(1)}"},
		{"replacement zero", "p.Store(&R{A:2});p.Store(&R{B:5});if p.Load().A==0{panic(1)}"},
		{"conditional", "p.Store(&R{A:5});if flag(){p.Store(&R{A:1})};if p.Load().A<=1{panic(1)}"},
		{"unknown", "p.Store(&R{A:unknown()});if p.Load().A<4{panic(1)}"},
		{"negative", "p.Store(&R{A:-5});if p.Load().A<1{panic(1)}"},
		{"wrap", "p.Store(&R{B:1});for i:=range uint8(255){p.Store(&R{B:i+2})};if p.Load().B==0{panic(1)}"},
		{"later main write", "p.Store(&R{A:5});var wg group;wg.Go(func(){if p.Load().A==0{panic(1)}});p.Store(new(R));wg.Wait()"},
		{"later worker write", "p.Store(&R{A:5});var wg group;wg.Go(func(){if p.Load().A==0{panic(1)}});wg.Go(func(){p.Store(new(R))});wg.Wait()"},
		{"loop backedge", "p.Store(&R{A:5});for range 2{if p.Load().A==0{panic(1)};p.Store(new(R))}"},
		{"conditional producer", "p.Store(&R{A:5});p.CompareAndSwap(p.Load(),new(R));if p.Load().A==0{panic(1)}"},
		{"swap producer", "p.Store(&R{A:5});v:=p.Swap(new(R));if v.A==0 || p.Load().A==0{panic(1)}"},
		{"worker write", "p.Store(&R{A:2});var wg group;wg.Go(func(){p.Store(new(R))});wg.Wait();if p.Load().A==0{panic(1)}"},
		{"mutated iterator", "p.Store(&R{A:2});for i:=range 4{i=9;p.Store(&R{A:i})};if p.Load().A>=9{panic(1)}"},
		{"republished zero", "var q atomic.Pointer[R];p.Store(&R{A:1});q.Store(new(R));r:=q.Load();p.Store(r);if p.Load().A==0{panic(1)}"},
		{"returned zero", "var q atomic.Pointer[R];p.Store(&R{A:1});q.Store(new(R));p.Store(q.Swap(p.Load()));if p.Load().A==0{panic(1)}"},
		{"copied across cells", "var q atomic.Pointer[R];p.Store(&R{A:1});q.Store(&R{A:8});s:=p.Load();s=q.Load();if s.A>1{panic(1)}"},
		{"retained local", "p.Store(&R{A:1});s:=p.Load();s=&R{A:2};if s.A==2{panic(1)}"},
		{"dynamic index", "p.Store(&R{C:[2]int{1,0}});if p.Load().C[unknown()&1]==0{panic(1)}"},
		{"explicit key", "p.Store(&R{C:[2]int{1:7}});if p.Load().C[0]==0{panic(1)}"},
		{"cycle with zero", "p.Store(&R{C:[2]int{3,0}});v:=p.Load();p.Store(&R{C:[2]int{v.C[1],v.C[0]}});if p.Load().C[0]==0{panic(1)}"},
		{"cross cell zero", "var q atomic.Pointer[R];q.Store(new(R));p.Store(&R{A:1});p.Store(&R{A:q.Load().A});if p.Load().A==0{panic(1)}"},
		{"overlapping reads", "p.Store(&R{A:5});if p.Load().A==p.Load().A{panic(1)}"},
		{"short circuit", "p.Store(&R{A:1});if flag() || p.Load().A==0{panic(1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("sync"; "sync/atomic")
type group=sync.WaitGroup
type R struct{A int;B uint8;C [2]int}
func flag()bool{return true}
func unknown()int{return 1}
func main(){var p atomic.Pointer[R];`+tc.body+"}")
			rejectProfilesWith(t, dir, "panic requires a recovery handler")
		})
	}
}

func TestVersionSubrecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "item/item.go", `package item
type Pair struct{ X,Y int }
type Config struct{ P Pair; A [2]int }
func Make(n int) Pair{ println(n);return Pair{X:n,Y:n+1} }
`)
	write(t, dir, "main.go", `package main
import ("sync/atomic";"example.org/check/item")
func main(){
 var a,b atomic.Pointer[item.Config]
 a.Store(&item.Config{P:item.Pair{X:3,Y:4},A:[2]int{7,8}})
 b.Store(&item.Config{P:a.Load().P,A:a.Load().A})
 old:=a.Swap(&item.Config{A:b.Load().A,P:b.Load().P})
 if old.A[0]!=7 || b.Load().P.Y!=4 || a.Load().A[1]!=8 {panic("corrupt")}
 pairs:=[3]item.Pair{2:item.Make(9),0:item.Make(2),1:b.Load().P}
 data:=[]item.Pair{pairs[0], b.Load().P}
 println(pairs[2].Y,data[1].X,old.P.X)
}`)
	checkProfiles(t, dir, "9\n2\n10 3 3\n")
}
