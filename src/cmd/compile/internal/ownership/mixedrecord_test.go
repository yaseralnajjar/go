// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const windowPackage = `package view
type Window struct {left,right string; data []byte; at int}
func New(a string, data []byte, b string, at int) *Window { return &Window{b, a, data, at} }
func (w *Window) Reset(data []byte, a string, n int,b string) { *w = Window{a, b, data, n} }
func (w *Window) Step() int {
 p:=w.data
 w.at++
 n:=len(w.left)*10+len(w.right)+w.at
 if len(p)>0{p[0]=byte(n)}
 return n
}
`

func TestMixedRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "view/view.go", windowPackage)
	write(t, dir, "client/client.go", `package client
import "example.org/check/view"
func Run(x string,n int){
 a:=x+x
 b:=x+x+x
 p:=make([]byte,131073)
 q:=make([]byte,7)
 w:=view.New(a,p,b,n)
 println(w.Step(),w.Step())
 w.Reset(q,a,n,b)
 println(p[0],w.Step())
 println(q[0])
 w.Reset(nil,b,1,b)
 println(w.Step())
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/client"
func main(){client.Run("ab",2)}`)
	checkProfiles(t, dir, "67 68\n68 49\n49\n68\n")
}

func TestMixedRecordReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", "p[0]++;println(w.Step())"},
		{"replacement", "w.Reset(q,a,3,b);clear(q);println(w.Step())"},
		{"second loan", "v:=view.New(b,p,a,0);println(v.Step(),w.Step())"},
		{"address", "s:=&a;println(len(*s),w.Step())"},
		{"capture", "f:=func()int{return w.Step()};println(f())"},
		{"delayed use", "defer w.Step()"},
		{"conditional reset", "if len(a)>0{w.Reset(q,a,0,b)};println(w.Step())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "view/view.go", windowPackage)
			write(t, dir, "main.go", `package main
import "example.org/check/view"
func run(x string){
 a:=x+x
 b:=x+x+x
 p:=make([]byte,31)
 q:=make([]byte,7)
 println(len(q))
 w:=view.New(a,p,b,0)
 `+tc.body+`
}
func main(){run("a")}`)
			rejectProfiles(t, dir)
		})
	}
}
