// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestCollectionResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"

func fragments(src []byte, count int) (rows [][]byte, tail []byte, size int, err error) {
 for i:=0;i<count;i++ {
  rows=append(rows,bytes.Clone(src))
  size+=len(src)
 }
 return rows,src,size,err
}

func repeat() int {
 src:=[]byte{1,2}
 sum:=0
 for i:=range 100 {
  rows,tail,n,e:=fragments(src,i)
  if e!=nil{return -1}
  sum+=len(tail)+n
  for _,row:=range rows{sum+=len(row)}
 }
 return sum
}

func main(){println(repeat())}
`)
	checkProfiles(t, dir, "20000\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "20000\n", func(generation, uint64) {})
		// All rows in a batch are live together, and none may survive
		// the back edge. Allow space for the source and backing arrays.
		if err == nil && (stats.acquired < 4950 || stats.peakObjects < 99 || stats.peakObjects > 105) {
			return fmt.Errorf("unexpected collection lifetimes: %+v", stats)
		}
		return err
	})
}

func TestCollectionExits(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"

func first(b []byte) [][]byte {
 var rows [][]byte
 rows=append(rows,bytes.Clone(b))
 return rows
}
func batch(b []byte,n int)([][]byte,int) {
 rows:=first(b)
 for i:=0;i<n;i++{
  if i==3{return rows,i}
  rows=append(rows,bytes.Clone(b))
 }
 return rows,n
}
func pair(b []byte)(a [][]byte,p []*int){
 a=append(a,bytes.Clone(b))
 p=append(p,new(int))
 return
}
func main(){
 s:=[]byte{65}
 r,n:=batch(s,5)
 q,m:=batch(s,2)
 a,p:=pair(s)
 s[0]=66
 println(len(r),n,len(q),m,len(a),len(p))
 for _,v:=range a{println(string(v))}
}
`)
	checkProfiles(t, dir, "4 3 3 2 1 1\nA\n")
}

// The count is both an input and an existing result. Its update must
// follow evaluation of the call, including a return from an early exit.
func TestCollectionMixedBindings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func batch(b []byte,n int)([][]byte,int) {
 var rows [][]byte
 rows=append(rows,bytes.Clone(b))
 if n==2{return rows,1}
 rows=append(rows,bytes.Clone(b))
 return rows,2
}
func main(){
 src:=[]byte{65}
 n:=2
 first,n:=batch(src,n)
 println(len(first),n)
 second,n:=batch(src,n)
 println(len(second),n)
}`)
	checkProfiles(t, dir, "1 1\n2 2\n")
}

func TestCollectionResultReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"duplicate", `func parts(s []byte)([][]byte,[][]byte){
 var a [][]byte
 a=append(a,bytes.Clone(s))
 return a,a
}
func main(){s:=[]byte{1};a,b:=parts(s);println(len(a),len(b))}`},
		{"alias", `func parts(s []byte)([][]byte,int){
 var a [][]byte
 a=append(a,bytes.Clone(s))
 a=append(a,s)
 return a,1
}
func main(){s:=[]byte{1};a,n:=parts(s);println(len(a),n)}`},
		{"moved", `func parts(s []byte)([][]byte,[]byte){
 var a [][]byte
 b:=bytes.Clone(s)
 a=append(a,b)
 return a,b
}
func main(){s:=[]byte{1};a,b:=parts(s);println(len(a),b[0])}`},
		{"conflict", `func parts(s []byte,n int)([][]byte,int){
 var a,b [][]byte
 a=append(a,bytes.Clone(s))
 if n==0{return b,n}
 return a,n
}
func main(){s:=[]byte{1};a,n:=parts(s,0);println(len(a),n)}`},
		{"escape", `func parts(s []byte)[][]byte{
 var a [][]byte
 a=append(a,bytes.Clone(s))
 return a
}
func main(){s:=[]byte{1};a:=parts(s);var v []byte;for _,b:=range a{v=b};println(len(v))}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"bytes\"\n"+tc.src)
			rejectProfiles(t, dir)
		})
	}
}

func TestCollectionMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "batch/batch.go", `package batch
import "bytes"
type state struct{ count int }
func(b *state) parts(s []byte)([][]byte,int){
 var rows [][]byte
 rows=append(rows,bytes.Clone(s))
 n:=b.count
 return rows,n
}
func Count()int{
 b:=new(state)
 b.count=7
 s:=[]byte{65}
 r,n:=b.parts(s)
 total:=n
 for _,v:=range r{total+=len(v)}
 return total
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/batch"
func main(){println(batch.Count())}`)
	checkProfiles(t, dir, "8\n")
}
