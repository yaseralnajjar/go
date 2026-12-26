// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const cursorLibrary = `package scan
func Trim[T ~byte](p []T) []T {
 for len(p)>0 && p[0]==' ' {p=p[1:]}
 for len(p)>0 && p[len(p)-1]==' ' {p=p[:len(p)-1]}
 return p
}
func Inside(p []byte) []byte {
 if len(p)<3 {return p}
 p=p[1:len(p)-2]
 return p
}
func Field(p []byte) []byte {
 p=p[:len(p):len(p)]
 if len(p)>0 && p[0]==':' {p=p[1:]}
 return p
}
func Split(p []byte) ([]byte,bool) {
 for len(p)>0 {
  if p[0]=='=' {p=p[1:];return p,true}
  p=p[1:]
 }
 return p,false
}`

func TestCursorView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", cursorLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/scan"
func main(){
 p:=[]byte{' ',' ',':','a','=','1',' ',' '}
 a:=scan.Trim(p)
 b:=scan.Field(a)
 c,ok:=scan.Split(b)
 if !ok||len(c)!=1||cap(c)!=1{return}
 c[0]='2'
 d:=scan.Inside(p)
 println(len(a),cap(a),len(d),cap(d),p[5])
 empty:=scan.Trim(p[:2])
 missing,ok:=scan.Split(p[:3])
 println(len(empty),cap(empty),len(missing),cap(missing),ok)
}`)
	checkProfiles(t, dir, "4 6 5 7 50\n0 6 0 5 false\n")
}

func TestCursorViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"different source", "s=t"},
		{"replacement", "s=make([]byte,4)"},
		{"alias", "if len(s)>0{p:=&s[0];s=s[1:];*p=1}"},
		{"too short", "if len(s)>=2{s=s[1:len(s)-2]}"},
		{"twice", "if len(s)>=2{s=s[:len(s)-2];s=s[1:]}"},
		{"overflow", "s=s[1:len(s)-(1<<63-1)]"},
		{"wrong length", "if len(t)>0{s=s[:len(t)-1]}"},
		{"branch", "if len(s)>0{if len(t)>0{s=s[1:]};s=s[:len(s)-1]}"},
		{"backedge", "if len(s)>2{for range 4{s=s[:len(s)-1]}}"},
		{"multiple", "s,t=t,s"},
		{"tuple", "s,_=other(t)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func other(t []byte)([]byte,bool){return t,true}
func move(s,t []byte) []byte{`+tc.body+`;return s}
func main(){a:=make([]byte,3);b:=make([]byte,5);c:=move(a,b);println(len(c))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A returned cursor may be empty even when its original input was not.
func TestCursorLengthReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", cursorLibrary)
	write(t, dir, "main.go", `package main
import ("example.org/check/scan";"slices")
func main(){s:=[]byte{' '};v:=scan.Trim(s);println(slices.Min(v))}`)
	rejectProfilesWith(t, dir, "cannot prove required slice length")
}

// The temporary window must remain a loan of the original argument.
// A second mutable argument cannot overlap it at the call or later.
func TestCursorWindowOverlap(t *testing.T) {
	for _, body := range []string{
		"v:=shift(s[:2],s);println(len(v))",
		"v:=shift(s[:2],t);write(v,s)",
		"v,ok:=split(s[:2]);if ok{write(v,s)}",
	} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
func shift(p,q []byte)[]byte {
 if len(q)>0{q[0]++}
 if len(p)>0{p[0]++;p=p[1:]}
 return p
}
func split(p []byte)([]byte,bool) {
 if len(p)==0{return p,false}
 p=p[1:]
 return p,true
}
func write(p,q []byte){
 if len(p)>0{p[0]++}
 if len(q)>0{q[0]++}
}
func main(){
 s:=make([]byte,4)
 t:=make([]byte,4)
 t[0]=1
 `+body+`
}`)
		rejectProfiles(t, dir)
	}
}
