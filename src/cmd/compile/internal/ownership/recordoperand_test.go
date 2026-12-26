// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// The same operations run through method expressions in the defining
// package and through private copies imported into a caller.
const cursorMethods = `package cursor
import "io"
type Cursor struct{ N int; err error }
func(c *Cursor) Next(limit int) bool {
 if c.err!=nil {return false}
 c.N++
 if c.N>limit {c.err=io.EOF;return false}
 return true
}
func(c *Cursor) Add(i int) int {
 if c.err!=nil{return -1}
 c.N+=i
 return c.N
}
func(c *Cursor) Advance(limit int) error {
 c.N++
 if c.N>limit {c.err=io.EOF}
 return c.err
}
func(c *Cursor) Err()error{return c.err}

func(c *Cursor) Sum(limit int) int {
 n:=0
 for i:=0;c.Next(limit);i++ {
  if i==2{continue}
  n+=c.N
 }
 return n
}
`

func TestRecordOperands(t *testing.T) {
	dir := setup(t)
	write(t, dir, "cursor/cursor.go", cursorMethods)
	write(t, dir, "main.go", `package main
import ("example.org/check/cursor";"io")
func main(){
 var c cursor.Cursor
 n:=0
 for i:=0; i<20 && c.Next(7);i++ {
  if i%2==0 {continue}
  n+=i
 }
 println(n,c.N,c.Err()==io.EOF)
 var d cursor.Cursor
 for i:=0; !(i==2 || d.Next(3)) || d.Advance(5)==nil && d.Next(8);i++ {
  if i>6 {break}
  println(i,d.N)
 }
 println(d.N,d.Err()==io.EOF)
 var e cursor.Cursor
 println(e.Sum(17),e.N,e.Err()==io.EOF)
 var f cursor.Cursor
 for f.Advance(6)!=io.EOF {}
 println(f.N,f.Err()==io.EOF)
 var g cursor.Cursor
 println(g.Add(1)+g.Add(3)*g.Add(5),g.N)
 a,b:=g.Add(2)+1,g.Next(12)
 println(a,b,g.N)
 if v:=g.Add(1); v==13 && (g.Add(1)>2 || g.Advance(7)==io.EOF) {println(g.N)}
 println(g.Err()==io.EOF)
}
`)
	checkProfiles(t, dir, "9 8 true\n0 3\n1 4\n5 true\n150 18 true\n7 true\n37 9\n12 true 12\n14\nfalse\n")
}

// A flush failure must skip the loop body and post, even when a
// previous iteration took a continue edge. Keep successful writes in
// order across buffer boundaries and a final short batch.
func TestRecordOutputGuards(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io")
type Sink int
func (s Sink) Write(p []byte)(int,error){
 if s==0 {return 0,nil}
 for _,b:=range p{print(b," ")}
 println()
 return len(p),nil
}
func run(s Sink){
 w:=bufio.NewWriterSize(s,3)
 n:=0
 for i:=0;i<8 && w.WriteByte(byte(i+1))==nil;i++{
  if i==2 {continue}
  n++
 }
 err:=w.Flush()
 println(n,w.Buffered(),err==io.ErrShortWrite)
}
func main(){run(0);run(1)}
`)
	checkProfiles(t, dir, "2 3 true\n1 2 3 \n4 5 6 \n7 8 \n7 0 false\n")
}

func TestRecordOperandReject(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"retained address", "p:=&s;for s.Take()!=nil{p.Stop()}"},
		{"stale test", "if s.err!=nil && s.Take()!=nil {println(s.err.Error())}"},
		{"stale loop", "for s.err!=nil && s.Take()!=nil {println(s.err.Error())}"},
		{"capture", "f:=func(){s.Stop()};for s.Take()!=nil{f()}"},
		{"indirect", "f:=s.Take;for f()!=nil{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+errorState+"func main(){var s State;s.Stop();"+tc.stmt+"}")
			rejectProfiles(t, dir)
		})
	}
}

// A successful test may store through a borrowed header. Both the
// store and the increment belong to the test, including on a continue.
// The projected call must still prove the actual index on every path.
func TestRecordOperandStore(t *testing.T) {
	const src = `package main
type frame struct{ p []byte; at int; err error }
func(f *frame) put(n int)bool{
 if f.at<0 || f.at>=len(f.p){return false}
 f.p[f.at]=byte(n)
 f.at++
 return true
}
func main(){
 b:=frame{p:make([]byte,4)}
 p:=b.p[:]
 for i:=254;b.put(i);i++{
  if i==255{continue}
 }
 println(p[0],b.at,b.p[0],b.p[1],b.p[2],b.p[3])
}
`
	dir := setup(t)
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "254 4 254 255 0 1\n")
	for _, bad := range []string{
		strings.Replace(src, "f.at>=len(f.p)", "f.at>len(f.p)", 1),
		strings.Replace(src, "f.p[f.at]", "f.p[f.at+1]", 1),
	} {
		write(t, dir, "main.go", bad)
		rejectProfiles(t, dir)
	}
}
