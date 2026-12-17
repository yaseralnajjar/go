// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// A borrow adds no release. The original slot must retire its last
// value even when a panic prevents the caller from reading it. A move
// followed by replacement must retire two independent allocations.
func TestPointerCopyLifetime(t *testing.T) {
	const normal = `func main(){if work()==42{println("ok")}}`
	const unwind = `func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 _=work()
 println("unexpected return")
}`
	for _, tc := range []struct {
		name, body, main string
		values           []uint64
	}{
		{"return", "q:=p;r:=q;*r+=2;return *p", normal, []uint64{42}},
		{"panic", "q:=p;r:=q;*r+=2;if choose(){panic(1)};return *p", unwind, []uint64{42}},
		{"loop", "for range 2{q:=p;r:=q;*r++};return *p", normal, []uint64{42}},
		{"replace", "q:=p;r:=q;*r++;p=cell(*p+1);return *p", normal, []uint64{41, 42}},
		{"move", "q:=p;r:=q;p=cell(2);return *r+*p", normal, []uint64{40, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+copyHelpers+`
func work() int{
 p:=cell(40)
 `+tc.body+`
}
`+tc.main)
			checkReplacementLedger(t, dir, 8, tc.values, uint64(len(tc.values)))
		})
	}
}

// When p moves to q the old object stays live through the field
// pointer r. Reinitializing p creates a separate generation. Check
// the last value of both objects on return and during unwinding.
func TestPointerCopyGenerations(t *testing.T) {
	for _, tc := range []struct{ name, exit, main string }{
		{"return", "return p.a + q.a", "if work()==42{println(\"ok\")}"},
		{"panic", "if choose(){panic(1)};return p.a+q.a", `defer func(){if recover()!=nil{println("ok")}}();_=work();println("unexpected return")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+copyHelpers+`
func work() int{
 p:=pairOf(39)
 q:=p
 r:=&q.a
 p=pairOf(2)
 *r++
 `+tc.exit+`
}
func main(){`+tc.main+"}")
			checkReplacementLedger(t, dir, 16, []uint64{40, 2}, 2)
		})
	}
}

// The producer transfers one allocation per reading. The consumer
// increments the sequence number through the owner while a disjoint
// field remains borrowed. Check the final sequence and release order.
func TestPointerCopyStream(t *testing.T) {
	const count = 1 << 15
	const limit = 16 + 2 // channel slots and one object per endpoint
	benchmarkLedger(t, "loanstream", func(pipe io.Reader) error {
		var retired uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, seq uint64) {
			retired++
			if !t.Failed() && (g.size != 16 || g.id != retired || seq != retired) {
				t.Errorf("release %d: got %+v with sequence %d", retired, g, seq)
			}
		})
		if err != nil || retired != count || stats.acquired != count || stats.resizes != 0 || stats.peakObjects > limit || stats.peakBytes > limit*16 {
			return fmt.Errorf("ledger %+v, releases %d: %v", stats, retired, err)
		}
		return nil
	})
}

// The reader and the writer use different paths through the same
// borrowed argument. Neither call takes ownership, even when a panic
// after the write bypasses the caller's final read.
func TestBorrowCallLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+copyHelpers+`
func work(shared,fail bool) int {
 p:=cell(21)
 q:=p
 r:=q
 if shared{return read(p)+read(r)}
 write(r)
 if fail{panic(1)}
 return *p
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 if work(true,false)!=42{return}
 if work(false,false)!=22{return}
 _=work(false,true)
 println("unexpected return")
}
`)
	checkReplacementLedger(t, dir, 8, []uint64{21, 22, 22}, 1)
}

// Neither call should acquire the source allocation. The second call
// can unwind while both arguments are still live.
func TestSiblingCallLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", sharedReadLibrary+`
func Sum(a,b *int,fail bool)int{
 if fail && *a==*b{panic(1)}
 return *a+*b
}
`)
	write(t, dir, "main.go", sharedReadSource+`
func cell(n int)*int{p:=new(int);*p=n;return p}
func run(n int, fail bool)int{
 p:=cell(n)
 a,b:=p,p
 if relay(a)!=n{return 0}
 return leaf.Sum(a,b,fail)
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 if run(21,false)==42{run(20,true)}
}
`)
	checkReplacementLedger(t, dir, 8, []uint64{21, 20}, 1)
}

// The original owner can move to q before the borrows begin. A new
// generation of p must not invalidate either of q's readers.
func TestSiblingCallReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+copyHelpers+`
func main(){
 p:=cell(20)
 q:=p
 a,b:=q,q
 p=cell(2)
 if read(a)+read(b)+*p==42{println("ok")}
}
`)
	checkReplacementLedger(t, dir, 8, []uint64{20, 2}, 2)
}
