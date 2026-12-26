// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// The caller still owns the first allocation at the branch. Each path
// should retire it before entering a second allocating operation.
func TestBranchDropLedger(t *testing.T) {
	for _, tc := range []struct{ name, decl, acquire, read string }{
		{"table", "", "p:=make(map[int]int); p[1]=42", "p[1]"},
		{"pointer", "func cell()*int{return new(42)}", "p:=cell()", "*p"},
		{"loan", "func cell()*int{return new(42)}", "p:=cell();q:=p;*q=42", "*q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
`+tc.decl+`
func next()int{
 m:=make(map[int]int)
 m[0]=2
 return m[0]
}
func run(pick bool)int{
 `+tc.acquire+`
 n:=0
 if pick{
  n=`+tc.read+`
  n+=next()
 }else{
  n=next()
 }
 return n
}
func main(){
 if run(true)==44 && run(false)==2 {println("ok")}
}`)
			checkLedgerProfiles(t, dir, func(r io.Reader) error {
				stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
				if err != nil || stats.acquired != 4 || stats.peakObjects != 1 {
					return fmt.Errorf("branch lifetimes %+v: %v", stats, err)
				}
				return nil
			})
		})
	}
}

// The two tables overlap at the condition. At most one is needed
// afterwards. Check the nested return as well as repeated normal exits.
func TestBranchDropGroups(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next()int{m:=make(map[int]int);m[0]=2;return m[0]}
func work(pick,early bool)int{
 sum:=0
 for range 16 {
  a:=make(map[int]int)
  a[0]=10
  b:=make(map[int]int)
  b[0]=20
  if pick{
   if early{return a[0]}
   sum+=a[0]
   sum+=next()
  }else{
   sum+=b[0]
   sum+=next()
  }
  sum++
 }
 return sum
}
func main(){
 if work(true,true)==10 && work(true,false)==208 && work(false,false)==368{println("ok")}
}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired != 98 || stats.released != 98 || stats.peakObjects != 2 {
			return fmt.Errorf("group lifetimes %+v: %v", stats, err)
		}
		return nil
	})
}

func TestBranchDropUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next()int{m:=make(map[int]int);m[0]=2;return m[0]}
func work(pick bool)(n int){
 defer func(){ if recover()!=nil{n=7} }()
 a:=make(map[int]int)
 a[0]=10
 if pick{
  n=a[0]
  panic(1)
 }else{
  n=next()
 }
 return n
}
func main(){if work(true)==7 && work(false)==2{println("ok")}}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired != 3 || stats.released != 3 || stats.peakObjects != 1 {
			return fmt.Errorf("unwind lifetimes %+v: %v", stats, err)
		}
		return nil
	})
}

// A nonconsuming copy of a factory result can borrow the array.
// The deferred view still needs the original allocation at replay.
func TestDeferredViewBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func page()*[2048]int{return new([2048]int)}
func use(s []int){if len(s)>0{s[0]++;println(s[0])}}
func main(){
	p:=page()
	defer use((*p)[:])
	q:=p
	q[0]=41
}`)
	checkProfiles(t, dir, "42\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "42\n", func(generation, uint64) {})
		if err != nil || stats.acquired != 1 {
			return fmt.Errorf("deferred view lifetime %+v: %v", stats, err)
		}
		return nil
	})
}
