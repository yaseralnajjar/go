// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestAtomicPublication(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"aliases", `
 var p atomic.Pointer[Row]
 p.Store(&Row{1,[2]int{3,4}})
 first:=p.Load()
 saved:=first
 old:=p.Swap(&Row{2,[2]int{p.Load().B[1],saved.A}})
 first=p.Load()
 p.Store(new(Row))
 println(saved.A,old.B[0],first.B[0],first.B[1],p.Load().A)`, "1 3 4 1 0\n"},
		{"order", `
 var a,b atomic.Pointer[int]
 a.Store(new(1))
 b.Store(new(9))
 if *a.Load()==0 && *b.Swap(new(0))==9 {println("skipped")}
 old:=a.Swap(new(*b.Swap(new(*a.Load()+2))))
 println(*old,*a.Load(),*b.Load())`, "1 9 3\n"},
		{"array", `
 var p atomic.Pointer[[2]int]
 p.Store(&[2]int{3,4})
 old:=p.Load()
 p.Store(&[2]int{5,6})
 println(old[1],p.Load()[0])`, "4 5\n"},
		{"forward", `
 var a,b atomic.Pointer[Row]
 seed:=&Row{1,[2]int{2,3}}
 a.Store(seed)
 saved:=a.Load()
 b.Store(saved)
 old:=a.Swap(b.Swap(&Row{A:4}))
 b.Store(a.Swap(b.Load()))
 println(a.Load().A,b.Load().A,old.B[1],saved.A,seed.A)`, "4 1 3 1 1\n"},
		{"rotate", `
 var a,b atomic.Pointer[int]
 a.Store(new(3))
 b.Store(new(7))
 x:=a.Load()
 for i:=range 5 {
  before:=b.Swap(x)
  a.Store(before)
  x=a.Load()
  if i==2{b.Store(b.Load())}
 }
 println(*a.Load(),*x,*b.Load())`, "7 7 3\n"},
		{"write only", `
 var a atomic.Pointer[int]
 x:=new(42)
 y:=x
 a.Store(y)
 x=new(8)
 a.Store(x)
 println(*x,*y)`, "8 42\n"},
		{"identity", `
 var p atomic.Pointer[Row]
 x:=new(Row)
 p.Store(x)
 println(x==p.Load(),p.Load()==p.Load(),p.Swap(new(Row))!=p.Load())`, "true true true\n"},
		{"restore", `
 var p atomic.Pointer[int]
 x:=new(4)
 y:=new(4)
 p.Store(x)
 a:=p.Load()
 p.Store(y)
 println(a==y,p.CompareAndSwap(a,new(9)))
 p.Store(x)
 println(p.CompareAndSwap(a,y),p.Load()==x,p.Load()==y,*p.Load())`, "false false\ntrue false true 4\n"},
		{"nested exchange", `
 var a,b atomic.Pointer[int]
 a.Store(new(4))
 b.Store(new(5))
 if a.Load()==b.Load() && a.CompareAndSwap(a.Load(),b.Swap(new(0))) {println("skipped")}
 println(a.CompareAndSwap(a.Load(),b.Swap(a.Load())),*a.Load(),*b.Load())
 println(a.CompareAndSwap(a.Swap(new(5)),b.Load()),*a.Load())`, "true 5 4\nfalse 5\n"},
		{"conditional sites", `
 var p atomic.Pointer[int]
 p.Store(new(0))
 for range 20{
  for range 5{
   x:=p.Load()
   if *x%2==0 {p.Store(new(*x))}
   y:=p.Load()
   if !p.CompareAndSwap(y,new(*x+1)) || x==p.Load(){println("bad")}
  }
 }
 println(*p.Load())`, "100\n"},
		{"nested counted replacements", `
 var p atomic.Pointer[Row]
 p.Store(new(Row))
 first:=p.Load()
 for i:=0;i<4;i++{
  for range 3{
   old:=p.Load()
   if !p.CompareAndSwap(old,new(Row)) || p.Load()==old || p.Load()==first {println("bad")}
  }
 }
 println(first.A)`, "0\n"},
		{"multiple writers", `
 var wg sync.WaitGroup
 current.Store(&Row{A:1})
 wg.Go(func(){for range 256{current.Store(&Row{A:2})}})
 wg.Go(func(){for range 256{current.Store(&Row{A:3})}})
 previous:=current.Load()
 wg.Wait()
 v:=current.Load()
 println(previous.A>=1 && previous.A<=3,v.A==2 || v.A==3)`, "true true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			extra := ""
			if tc.name == "multiple writers" {
				extra = "import \"sync\"\nvar current atomic.Pointer[Row]\n"
			}
			write(t, dir, "main.go", "package main\nimport \"sync/atomic\"\n"+extra+"type Row struct{A int;B [2]int}\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestAtomicPublicationParent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync"; "sync/atomic")
type Row struct{A int}
func main(){
 var wg sync.WaitGroup
 var mu sync.Mutex
 var published atomic.Pointer[Row]
 p:=&Row{A:1}
 published.Store(p)
 wg.Go(func(){
  mu.Lock()
  mismatch:=published.Load()!=p
  mu.Unlock()
  if mismatch {println("bad")}
 })
 mu.Lock()
 p=&Row{A:2}
 published.Store(p)
 mu.Unlock()
 wg.Wait()
 println(p==published.Load(),p.A)
}`)
	checkProfiles(t, dir, "true 2\n")
}

func TestAtomicPublicationIdentityWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync"; "sync/atomic")
func main(){
 var wg sync.WaitGroup
 var p atomic.Pointer[int]
 var wins, collisions atomic.Int64
 p.Store(new(1))
 expected:=p.Load()
 for range 8{
  wg.Go(func(){
   if p.CompareAndSwap(expected,new(1)){wins.Add(1)}
  })
 }
 wg.Wait()
 for i:=range 4{
  wg.Go(func(){
   for j:=range 128{
    a:=new(i+j)
    if a==p.Swap(a){collisions.Add(1)}
   }
  })
 }
 wg.Wait()
 println(wins.Load(),collisions.Load(),p.Load()==expected)
}`)
	checkProfiles(t, dir, "1 0 false\n")
}

func TestAtomicPublicationStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
func main(){
 var p atomic.Pointer[int]
 p.Store(new(0))
 first:=p.Load()
 sum:=0
 for i:=range 1000000{
  old:=p.Swap(new(i+1))
  sum+=*old
 }
 println(*first,sum,*p.Load())
}`)
	const want = "0 499999500000 1000000\n"
	checkProfiles(t, dir, want)
	checkNoAllocations(t, dir, []byte(want))
}

func TestAtomicPublicationIdentityStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
func main(){
 var p atomic.Pointer[int]
 p.Store(new(0))
 first:=p.Load()
 sum:=0
 for i:=range 1000000{
  old:=p.Load()
  if !p.CompareAndSwap(old,new(i+1)) || old==p.Load() {println("bad")}
  sum+=*old
 }
 println(*first,sum,*p.Load())
}`)
	const want = "0 499999500000 1000000\n"
	checkProfiles(t, dir, want)
	checkNoAllocations(t, dir, []byte(want))
}

func TestAtomicPublicationReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unlocked replacement", "var wg sync.WaitGroup;x:=new(Row);p.Store(x);wg.Go(func(){x=new(Row);p.Store(x)});wg.Wait();println(x==p.Load())"},
		{"read lock replacement", "var wg sync.WaitGroup;var mu sync.RWMutex;x:=new(Row);p.Store(x);wg.Go(func(){mu.RLock();x=new(Row);p.Store(x);mu.RUnlock()});wg.Wait();println(x==p.Load())"},
		{"mutation after publication", "var wg sync.WaitGroup;var mu sync.Mutex;x:=new(Row);p.Store(x);wg.Go(func(){mu.Lock();x=new(Row);p.Store(x);mu.Unlock()});wg.Wait();x.A++;println(p.Load().A)"},
		{"nil read", "println(p.Load()==nil)"},
		{"conditional init", "if flag(){p.Store(new(Row))};println(p.Load().A)"},
		{"self init", "p.Store(&Row{A:p.Load().A})"},
		{"nil update", "p.Store(new(Row));p.Store(nil)"},
		{"forward mutation", "x:=new(Row);y:=x;p.Store(y);x.B[0]++"},
		{"conditional exchange before store", "p.CompareAndSwap(new(Row),new(Row))"},
		{"nil expected", "p.Store(new(Row));p.CompareAndSwap(nil,new(Row))"},
		{"nil replacement", "p.Store(new(Row));p.CompareAndSwap(p.Load(),nil)"},
		{"mutated expected", "x:=new(Row);p.Store(x);p.CompareAndSwap(x,new(Row));x.A++"},
		{"mutated replacement", "x:=new(Row);p.Store(new(Row));p.CompareAndSwap(p.Load(),x);x.A++"},
		{"mutated key", "p.Store(new(Row));for i:=range 2{i=0;p.CompareAndSwap(p.Load(),&Row{A:i})}"},
		{"reused counter", "p.Store(new(Row));for i:=0;i<2;i++{i=0;p.CompareAndSwap(p.Load(),new(Row))}"},
		{"ordinal overflow", "p.Store(new(Row));for range 1<<32{for range 1<<32{p.CompareAndSwap(p.Load(),new(Row))}}"},
		{"forward nil path", "x:=new(Row);if flag(){x=nil};p.Store(x)"},
		{"forward invalidated source", "x:=new(Row);p.Store(x);y:=p.Load();p.Store(y);y.A++"},
		{"forward nested mutation", "var q atomic.Pointer[Row];x:=new(Row);q.Store(x);p.Store(q.Swap(new(Row)));x.A++"},
		{"forward unguarded capture", "var wg sync.WaitGroup;x:=new(Row);p.Store(x);wg.Go(func(){p.Store(x)});x=new(Row);wg.Wait()"},
		{"caller alias", "x:=new(Row);p.Store(x);x.A++"},
		{"direct mutation", "p.Store(new(Row));p.Load().A++"},
		{"swap mutation", "p.Store(new(Row));p.Swap(new(Row)).B[0]++"},
		{"hidden mutation", "p.Store(new(Row));x:=p.Load();y:=x;y.B[0]++"},
		{"address", "p.Store(new(Row));v:=&p.Load().B[1];*v=9"},
		{"slice", "p.Store(new(Row));s:=p.Load().B[:];s[1]++"},
		{"copy", "p.Store(new(Row));q:=p;println(q.Load().A)"},
		{"method value", "p.Store(new(Row));f:=p.Load;println(f().A)"},
		{"method expression", "p.Store(new(Row));println((*atomic.Pointer[Row]).Load(&p).A)"},
		{"rebind", "p.Store(new(Row));p=atomic.Pointer[Row]{};println(p.Load().A)"},
		{"alias receiver", "p.Store(new(Row));q:=&p;println(q.Load().A)"},
		{"late init", "var wg sync.WaitGroup;wg.Go(func(){println(p.Load().A)});p.Store(new(Row));wg.Wait()"},
		{"nested pointer", "var q atomic.Pointer[*Row];q.Store(new(*Row));p.Store(new(Row))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("sync/atomic";"sync")
type Row struct{A int;B [2]int}
type group = sync.WaitGroup
func flag()bool{return true}
func main(){var p atomic.Pointer[Row];`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestAtomicPublicationTree(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync";"sync/atomic";"example.org/check/item")
type Row = item.Pair[int]
func main(){
 var a,b atomic.Pointer[Row]
 first:=&Row{A:42,B:3}
 a.Store(first)
 b.Store(a.Load())
 saved:=a.Load()
 var wg sync.WaitGroup
 for i:=range 8{
  wg.Go(func(){
   if i%2==0{
    wg.Go(func(){
     for range 128{
      last:=b.Swap(saved)
      a.Store(last)
     }
    })
   }
  })
 }
 b.Store(&Row{A:42,B:9})
 wg.Wait()
 println(a.Load().A,b.Load().A,saved.B)
}`)
	write(t, dir, "item/item.go", `package item
type Pair[T any] struct{ A,B T }`)
	checkProfiles(t, dir, "42 42 3\n")
}

func TestPublicationAcrossJoins(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync";"sync/atomic")
type Config struct {N, Limit int}
func main(){
 var a,b atomic.Pointer[Config]
 a.Store(&Config{42,8})
 b.Store(a.Load())
 initial:=b.Load()
 var wg sync.WaitGroup
 var mu sync.Mutex
 total:=0
 for k:=range 16{
  a.Store(b.Load())
  for i:=range 4{
   wg.Go(func(){
    if i<=k{
     wg.Go(func(){
      previous:=b.Swap(initial)
      a.Store(previous)
      mu.Lock()
      total+=previous.N
      mu.Unlock()
     })
    }
   })
  }
  wg.Wait()
  b.Store(a.Swap(b.Load()))
 }
 println(total,a.Load().N,b.Load().Limit)
}`)
	checkProfiles(t, dir, "2436 42 8\n")
}

func TestPublicationRotation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
type Value struct{ N, Tag int }
func main(){
 var a,b atomic.Pointer[Value]
 x:=&Value{3,4}
 y:=&Value{7,8}
 a.Store(x)
 b.Store(y)
 saved:=a.Load()
 sum:=0
 for range 1000000 {
  a.Store(b.Swap(a.Load()))
  sum+=a.Load().N
 }
 println(saved.Tag,sum,a.Load().N,b.Load().N,x.Tag,y.Tag)
}`)
	const want = "4 5000000 3 7 4 8\n"
	checkProfiles(t, dir, want)
	checkNoAllocations(t, dir, []byte(want))
}
