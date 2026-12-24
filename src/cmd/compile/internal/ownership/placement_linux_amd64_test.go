// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func checkPlacement(t *testing.T, dir, want string, minObjects uint64) {
	t.Helper()
	checkProfiles(t, dir, want)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, want, func(generation, uint64) {})
		if err == nil && stats.acquired < minObjects {
			return fmt.Errorf("missing allocation events: %+v", stats)
		}
		return err
	})
}

func TestPlacementBufferedResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio"; "strings"; "io")
func main() {
 defer func(){if recover()!=nil{println("caught")}}()
 r:=bufio.NewReaderSize(strings.NewReader("1234567890123456789012345678901234567890\nlast-record-over-a-buffer"),16)
 p,e:=r.ReadBytes(10)
 q,f:=r.ReadString(10)
 println(len(p),e==nil,p[0],p[40],q,f==io.EOF)
}`)
	const want = "41 true 49 10 last-record-over-a-buffer true\n"
	checkPlacement(t, dir, want, 4)
}

func TestPlacementReadLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio"; "strings"; "io")
func main() {
 r:=bufio.NewReaderSize(strings.NewReader("123456789012345678901\nend"),16)
 var p []byte
 for {
  var e error
  p,e=r.ReadSlice(10)
  println(len(p),e==bufio.ErrBufferFull)
  if e!=nil&&e!=bufio.ErrBufferFull{println(e==io.EOF);break}
 }
 println(len(p))
}`)
	const want = "16 true\n6 false\n3 false\ntrue\n3\n"
	checkProfiles(t, dir, want)
}

func TestPlacementResultOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type Batch struct{N, Saved int; err error}
func (s *Batch) Fill(){s.N,s.Saved,s.err=42,19,io.EOF}
func (s *Batch) Peek()(int,int,error){return s.N,s.Saved,s.err}
func (s *Batch) Rotate(n int)(int,int,error){m:=s.N;s.N=n;return m,s.N,s.err}
func main(){
 var s Batch
 s.Fill()
 n:=3
 var e error
 n,m,e:=s.Rotate(n)
 if n!=42||m!=3||e!=io.EOF{return}
 m,m,e=s.Peek()
 if m==19&&e==io.EOF{println("ok")}
}`)
	const want = "ok\n"
	checkProfiles(t, dir, want)
}

func TestPlacementImported(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "bytes"
func Batch(b []byte, count int)(rows [][]byte, tail []byte, size int, err error){
 for i:=0;i<count;i++ {rows=append(rows,bytes.Clone(b));size+=len(b)}
 return rows,b,size,err
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){s:=[]byte{1,2};rows,last,n,e:=leaf.Batch(s,4);for _,r:=range rows{n+=len(r)};println(len(last),n,e==nil)}`)
	const want = "2 16 true\n"
	checkPlacement(t, dir, want, 4)
}

func TestPlacementUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func run(n int) int {
 defer func(){recover()}()
 s:=[]byte{1,2,3}
 var rows [][]byte
 rows=append(rows,bytes.Clone(s))
 out:=make([]byte,n)
 for _,r:=range rows {copy(out,r)}
 return len(out)
}
func main(){a,b,c:=run(-1),run(2),run(1<<48+1);println(a,b,c)}`)
	const want = "0 2 0\n"
	checkPlacement(t, dir, want, 4)
}

func TestPlacementReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"aliased elements", "return rows,rows"},
		{"borrow escapes", "return rows,[][]byte{s}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "bytes"
func Pair(s []byte)([][]byte,[][]byte){
 var rows [][]byte
 rows=append(rows,bytes.Clone(s))
 `+tc.body+`
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){s:=[]byte{1,2};a,b:=leaf.Pair(s);println(len(a),len(b))}`)
			rejectProfiles(t, dir)
		})
	}
}

// Replacing the same header repeatedly is valid. Keeping the preceding
// loan across another refill of its backing storage is not.
func TestPlacementStaleWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bufio";"strings")
func main(){
 r:=bufio.NewReaderSize(strings.NewReader("abcdefghijklmno\nqrstuvwxyz"),16)
 var p []byte
 var e error
 p,e=r.ReadSlice(10)
 if e!=nil{return}
 q,f:=r.ReadSlice(10)
 println(len(q),f==nil,len(p))
}`)
	rejectProfiles(t, dir)
}

// Repeated calls must release the copied rows and both result buffers.
// The total number of generations grows with the request count. The
// bound on simultaneously live allocations is independent of that count.
func TestPlacementRefills(t *testing.T) {
	const input = "1234567890123456789012345678901234567890\nlast-record-over-a-buffer"
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"strings";"io")
func read(s string) int {
 defer func(){ recover() }()
 r:=bufio.NewReaderSize(strings.NewReader(s),16)
 p,e:=r.ReadBytes('\n')
 q,f:=r.ReadString('\n')
 if e!=nil||f!=io.EOF{return -1}
 return len(p)+len(q)
}
func main(){
 sum:=0
 for range 256 {
  sum+=read(`+fmt.Sprintf("%q", input)+`)
 }
 println(sum)
}`)
	want := fmt.Sprintln(256 * len(input))
	checkProfiles(t, dir, want)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, want, func(generation, uint64) {})
		if err == nil && (stats.acquired < 256*3 || stats.peakObjects > 12) {
			return fmt.Errorf("unexpected refill lifetimes: %+v", stats)
		}
		t.Logf("refills: %+v", stats)
		return err
	})
}
