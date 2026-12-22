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

func TestAtomicPublicationReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nil read", "println(p.Load()==nil)"},
		{"conditional init", "if flag(){p.Store(new(Row))};println(p.Load().A)"},
		{"self init", "p.Store(&Row{A:p.Load().A})"},
		{"nil update", "p.Store(new(Row));p.Store(nil)"},
		{"caller alias", "x:=new(Row);p.Store(x);x.A++"},
		{"direct mutation", "p.Store(new(Row));p.Load().A++"},
		{"swap mutation", "p.Store(new(Row));p.Swap(new(Row)).B[0]++"},
		{"hidden mutation", "p.Store(new(Row));x:=p.Load();y:=x;y.B[0]++"},
		{"identity", "p.Store(new(Row));println(p.Load()==p.Load())"},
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
