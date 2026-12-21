// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const errorState = `
type State struct{ Count int; err, saved error }
func(s *State) Stop(){s.err=io.EOF}
func(s *State) Save(){s.saved=s.err}
func(s *State) Restore(){s.err=s.saved}
func(s *State) Peek()error{return s.err}
func(s *State) Take()error{x:=s.err;s.err=nil;return x}
func(s *State) Other() error { return io.ErrClosedPipe }
`

func TestErrorSnapshots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Read(n int) (int,error) { if n==0{return n,io.EOF};return n,nil }
func Copy(n int)(int,error){
 i,e:=Read(n)
 a:=e
 b:=a
 a=nil
 e=io.ErrUnexpectedEOF
 if a!=nil||e!=io.ErrUnexpectedEOF{return 0,e}
 return i,b
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){
 for i:=range 8{
  n,e:=leaf.Copy(i)
  saved:=e
  e=io.ErrClosedPipe
  if n!=i||e!=io.ErrClosedPipe{return}
  if i==0{
   if saved!=io.EOF||saved.Error()!="EOF"{return}
  }else if saved!=nil{return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordAccess(t *testing.T) {
	const body = `
 s.Count=42
 s.Stop()
 s.Save()
 first:=s.Take()
 empty:=s.Take()
 if first!=io.EOF||empty!=nil||s.Count!=42{return}
 s.Restore()
 if e:=s.Take();e!=io.EOF||e.Error()!="EOF"{return}
 s.Restore()
 s.Take()
 if s.Peek()!=nil{return}
 s.Restore()
 if s.Take()!=io.EOF||s.Take()!=nil{return}
 for i:=range 4 {
  s.Stop()
  if i==0&&s.Take()!=io.EOF{return}
  e:=s.Peek()
  if (i==0)!=(e==nil){return}
  if i!=0||s.Take()!=nil{continue}
 }
 println("ok")
}`
	for _, tc := range []struct {
		name, decl string
		imported   bool
	}{
		{"local", "var s State", false},
		{"pointer", "s:=new(State)", false},
		{"imported", "var s leaf.State", true},
		{"imported pointer", "s:=new(leaf.State)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := "package main\nimport \"io\"\n"
			if tc.imported {
				write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+errorState)
				src += "import \"example.org/check/leaf\"\n"
			} else {
				src += errorState
			}
			write(t, dir, "main.go", src+"func main(){"+tc.decl+"\n"+body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecordAccessReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained address", "p:=&s;s.Stop();p.err=nil"},
		{"defer", "defer s.Stop()"},
		{"method value", "f:=s.Take;e:=f();println(e==nil)"},
		{"capture", "f:=func(){s.err=nil};s.Stop();f()"},
		{"stale guard", "s.Stop();if s.err!=nil{s.Take();println(s.err.Error())}"},
		{"guard on source", "s.Stop();e:=s.err;if s.err!=nil{println(e.Error())}"},
		{"guard on copy", "s.Stop();e:=s.err;s.err=nil;if e!=nil{println(s.err.Error())}"},
		{"captured copy", "s.Stop();e:=s.err;f:=func(){println(e==nil)};f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"io\"\n"+errorState+"func main(){var s State;"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordAccessWithinPackage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+errorState+`
func Result() error {
 var s State
 s.Stop()
 return s.Take()
}
func Checked() bool {
 s:=new(State)
 s.Stop()
 return s.Take()==io.EOF && s.Take()==nil
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){
 var s leaf.State
 s.Stop()
 if s.Take()==io.EOF && leaf.Result()==io.EOF && leaf.Checked(){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
