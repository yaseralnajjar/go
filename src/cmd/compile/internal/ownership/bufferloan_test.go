// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestByteReader(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bytes"; "io")
func main(){
 b:=make([]byte,5)
 b[0]=0xe2
 b[1]=0x82
 b[2]=0xac
 b[3]=0xff
 b[4]=90
 r:=bytes.NewReader(b)
 println(r.Len(),r.Size())
 x,n,e:=r.ReadRune()
 println(x,n,e==nil)
 u:=r.UnreadRune()
 println(u==nil)
 d:=make([]byte,3)
 a,f:=io.ReadFull(r,d)
 println(a,f==nil,d[0])
 a,f=r.ReadAt(d,4)
 println(a,f==io.EOF,d[0])
 a,f=r.ReadAt(d,-1)
 println(a,f!=nil)
 x,n,e=r.ReadRune()
 println(x,n,e==nil)
 c,g:=r.ReadByte()
 println(c,g==nil,r.Len())
 u=r.UnreadByte()
 println(u==nil,r.Len())
 p,h:=r.Seek(0,io.SeekStart)
 println(p,h==nil)
 total,j:=io.Copy(io.Discard,r)
 println(total,j==nil,r.Len())
 b[0]=4
 println(b[0])
}`)
	checkProfiles(t, dir, "5 5\n8364 3 true\ntrue\n3 true 226\n1 true 90\n0 true\n65533 1 true\n90 true 0\ntrue 1\n0 true\n5 true 0\n4\n")
}

func TestBufferLoan(t *testing.T) {
	dir := setup(t)
	write(t, dir, "cursor/cursor.go", `package cursor
type Source struct{ data []byte; calls int }
func New(b []byte)*Source{return &Source{data:b}}
func(s *Source) Change(v byte)int{
 b:=s.data
 s.calls++
 if len(b)>0{b[0]=v}
 return s.calls
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/cursor"
func run(b []byte, left bool){
 s:=cursor.New(b)
 if left {
  println(s.Change(1),s.Change(2))
 }else{
  for range 3{println(s.Change(3))}
 }
}
func main(){
 b:=make([]byte,2)
 run(b,true)
 println(b[0])
 run(b,false)
 println(b[0])
 s:=cursor.New(b)
 println(s.Change(4))
 b[0]++
 t:=cursor.New(b)
 println(t.Change(8))
 println(b[0])
}`)
	checkProfiles(t, dir, "1 2\n2\n1\n2\n3\n3\n1\n1\n8\n")
}

func TestBufferLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"write", "r:=bytes.NewReader(b);b[0]=4;println(r.Len())"},
		{"branch", "r:=bytes.NewReader(b);if flag{b[0]++};println(r.Len())"},
		{"backedge", "r:=bytes.NewReader(b);for range 2{println(r.Len());b[0]++}"},
		{"range", "r:=bytes.NewReader(b);for _,v:=range b{println(v)};println(r.Len())"},
		{"overlap", "r:=bytes.NewReader(b);n,e:=r.Read(b);println(n,e==nil)"},
		{"sibling", "r:=bytes.NewReader(b);q:=bytes.NewReader(b);println(q.Len(),r.Len())"},
		{"address", "p:=&b[0];r:=bytes.NewReader(b);*p=2;println(r.Len())"},
		{"other view", "a:=b[:];r:=bytes.NewReader(b);a[0]=2;println(r.Len())"},
		{"retained", "r:=bytes.NewReader(b);defer r.Len()"},
		{"callback", "r:=bytes.NewReader(b);f:=func(){println(r.Len())};f()"},
		{"alias overlap", "r:=bytes.NewReader(b);p:=r;b[0]++;println(p.Len())"},
		{"alias backedge", "r:=bytes.NewReader(b);p:=r;for range 2{println(p.Len());b[0]++}"},
		{"growth", "r:=bytes.NewReader(b);b=append(b,1);println(r.Len())"},
		{"rebind", "r:=bytes.NewReader(b);if flag{r.Reset(b)};println(r.Len())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "bytes"
func check(flag bool){b:=make([]byte,4);`+tc.body+`}
func main(){check(true)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestBufferProjectionReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, expr string }{
		{"change field", "func act(r *reader){r.b=make([]byte,4)}", "act(r)"},
		{"address", "func act(r *reader){a:=&r.b;println(len(*a))}", "act(r)"},
		{"two headers", "func act(r *reader){a:=r.b;t:=r.b;println(len(a),len(t))}", "act(r)"},
		{"forward in branch", "func act(r *reader){a:=r.b;if len(a)>0{touch(r)};println(len(a))}", "act(r)"},
		{"loop backedge", "func act(r *reader){a:=r.b;for range 2{println(len(a));touch(r)}}", "act(r)"},
		{"derived view", "func act(r *reader){a:=r.b;q:=a[:];touch(r);println(len(q))}", "act(r)"},
		{"element address", "func act(r *reader){a:=r.b;if len(a)>0{x:=&a[0];touch(r);println(*x)}}", "act(r)"},
		{"overlapping projections", "func act(r *reader){a:=r.b;b:=r.b;clear(a);clear(b)}", "act(r)"},
		{"forward after", "func act(r *reader){a:=r.b;touch(r);println(len(a))}", "act(r)"},
		{"return loan", "func act(r *reader)[]byte{a:=r.b;return a}", "a:=act(r);println(len(a))"},
		{"defer", "func act(r *reader){defer touch(r)}", "act(r)"},
		{"take twice", "func act(a,b *reader){touch(a);touch(b)}", "act(r,r)"},
		{"append", "func act(r *reader){a:=r.b;a=append(a,1);println(len(a))}", "act(r)"},
		{"reader returned", "func act(r *reader)*reader{return r}", "p:=act(r);touch(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type reader struct{b []byte}
func touch(r *reader){a:=r.b;clear(a)}
`+tc.helper+`
func main(){b:=make([]byte,8);r:=&reader{b:b};`+tc.expr+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestNilReader(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bytes";"io")
func main(){
 r:=bytes.NewReader(nil)
 b:=make([]byte,1)
 n,e:=r.Read(b)
 println(n,e==io.EOF,r.Len(),r.Size())
 x,f:=io.Copy(io.Discard,r)
 println(x,f==nil)
}`)
	checkProfiles(t, dir, "0 true 0 0\n0 true\n")
}

// The projection and the next call can share the same lexical scope.
// On a backedge the declaration starts a new loan.
func TestBufferReborrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type reader struct{ b []byte; at int }
func clearBuffer(r *reader){b:=r.b;clear(b)}
func run(r *reader, flag bool){
 clearBuffer(r)
 for range 3 {
  a:=r.b
  r.at++
  if len(a)>0 {a[0]=byte(r.at)}
  if flag { clearBuffer(r) } else { println(len(a)) }
  b:=r.b
  if len(b)>0 {println(b[0])}
 }
 clearBuffer(r)
}
func main(){
 data:=make([]byte,4)
 r:=&reader{b:data}
 run(r,true)
 run(r,false)
 println(data[0])
}`)
	checkProfiles(t, dir, "0\n0\n0\n4\n4\n4\n5\n4\n6\n0\n")
}

// Copies of a borrowed record pointer share the cursor and the loan.
// Only the last use across all aliases releases the input.
func TestBufferLoanAliases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func use(b []byte, advance bool){
 if len(b)==0{return}
 r:=bytes.NewReader(b)
 p:=r
 q:=p
 if advance{
   x,e:=q.ReadByte()
   println(x,e==nil,r.Len())
 }else{println(p.Len())}
 b[0]++
}
func main(){
 b:=make([]byte,4)
 use(b,false)
 use(b,true)
 println(b[0])
}`)
	checkProfiles(t, dir, "4\n1 true 3\n2\n")
}
