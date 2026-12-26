// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestOwnedRows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"slices")

func batch(stop int) int {
 var rows [][]byte
 src:=[]byte{65,66}
 total:=0
 for i:=range 2500{
    b:=bytes.Clone(src)
    rows=append(rows,b)
    src[0]=byte(i)
    total+=len(b)
    if i==stop{return total}
 }
 if len(rows)==0{return -1}
 if string(rows[0])!="AB"{return -2}
 var joined []byte
 for _,b:=range rows{joined=append(joined,b...)}
 if len(joined)!=total{return -3}
 dst:=make([]byte,2)
 for i:=range rows{
    if copy(dst,rows[i])!=2 || dst[1]!=66{return -4}
 }
 return total
}
func empty()int{
 rows:=make([][]int,0,5)
 var nils []int
 a:=[]int{1,2,3}
 rows=append(rows,slices.Clone(nils))
 rows=append(rows,append([]int(nil),a...))
 rows=append(rows,slices.Clone(a))
 n:=0
 for _,row:=range rows{n+=len(row)}
 return n
}
func main(){
 for range 3{
    if batch(30)!=62||batch(-1)!=5000||empty()!=6{println("failed");return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		// The largest batch must be live together. Its rows must not
		// accumulate across calls, even on the early return path.
		if err == nil && (stats.acquired < 3*(2500+31) || stats.peakObjects < 2500 || stats.peakObjects > 2510) {
			return fmt.Errorf("unexpected batch lifetimes: %+v", stats)
		}
		return err
	})
}

func TestOwnedRowsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"borrowed", "rows=append(rows,src)"},
		{"repeated", "rows=append(rows,rows[0])"},
		{"overwrite", "rows[0]=src"},
		{"discard", "rows=rows[:0]"},
		{"alias", "v:=rows[:];println(len(v))"},
		{"transfer", "p:=bytes.Clone(src);rows=append(rows,p);p[0]=3"},
		{"capture", "p:=bytes.Clone(src);rows=append(rows,p);f:=func(){p[0]=1};f()"},
		{"mutate", "for _,v:=range rows{v[0]=9}"},
		{"grow", "for range rows{rows=append(rows,bytes.Clone(src))}"},
		{"retain", "var saved []byte;for _,v:=range rows{saved=v};println(len(saved))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "bytes"
func main(){
 var rows [][]byte
 src:=[]byte{1,2}
 rows=append(rows,bytes.Clone(src))
 `+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestLoopAppendBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){
 var a []int
 var b [][]byte
 s:=[]byte{65,66}
 for i:=3;i>0;i--{a=append(a,i)}
 for i:=0;i<100;i++{b=append(b,bytes.Clone(s))}
 s[0]='X'
 println(a[0],len(b[0]),string(b[0]))
 var c []byte
 for range 3{c=append(c,7)}
 println(c[0])
}`)
	checkProfiles(t, dir, "3 2 AB\n7\n")
}

func TestLoopAppendBoundsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"skip", "for i:=0;i<0;i++{a=append(a,i)}"},
		{"variable", "for i:=0;i<n;i++{a=append(a,i)}"},
		{"break", "for i:=0;i<8;i++{if n==0{break};a=append(a,i)}"},
		{"continue", "for i:=0;i<8;i++{if n==0{continue};a=append(a,i)}"},
		{"conditional", "for range 8{if n!=0{a=append(a,n)}}"},
		{"spread", "var empty []int;for range 8{a=append(a,empty...)}"},
		{"cut", "for range 8{a=append(a,n);a=a[:0]}"},
		{"sibling", "if n!=0{for range 8{a=append(a,n)}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(n int){
 var a []int
 `+tc.body+`
 println(a[0])
}
func main(){run(0)}`)
			rejectProfiles(t, dir)
		})
	}
}
