// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const viewStorageLibrary = `package scan
func Edges[T ~byte](s []T) ([]T, []T, int) {
 scratch:=make([]int,32768)
 scratch[0]=len(s)
 original:=s
 for len(s)>0 && s[0]==' ' { s=s[1:] }
 if len(s)==0 { return original,nil,scratch[0] }
 field:=s
 for len(field)>=2 && field[0]=='(' && field[len(field)-1]==')' {
  field=field[1:len(field)-1]
 }
 field=field[:len(field):len(field)]
 return original,field,scratch[0]
}
func Parse(s []byte) ([]byte,[]byte,int) {
 scratch:=make([]int,32768)
 scratch[0]=len(s)
 if len(s)==0{return nil,s,scratch[0]}
 if s[0]==':'{s=s[1:]}
 return Edges(s)
}
func First(s []byte) []byte {
 p:=s
 if len(p)>0{p=p[:1]}
 return p
}`

func TestViewStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", viewStorageLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/scan"
func main(){
 data:=[]byte{':',' ','(','(','x',')',')'}
 old,field,n:=scan.Parse(data)
 if len(field)>0{field[0]='y'}
 println(n,len(old),len(field),cap(field),data[4])
 h:=scan.First(old)
 println(len(h),cap(h))
 a,b,k:=scan.Parse(data[1:2])
 println(len(a),b==nil,k)
 x,y,z:=scan.Parse(data[:0])
 println(x==nil,y==nil,z)
}`)
	checkProfiles(t, dir, "6 6 1 1 121\n1 6\n1 true 1\ntrue false 0\n")
}

// The calls must run in order. Like stock Go, read ordinary indexed
// results after the final call, while the scratch allocation is live.
func TestViewStorageOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func mark(s []int) int { if len(s)>0{s[0]++};return len(s) }
func change(s []int) []int {if len(s)>0{s[0]*=3};return s}
func edit(s []int)(int,int,[]int,int){
 scratch:=make([]int,32768)
 scratch[0]=len(s)
 if len(s)==0{return 0,0,nil,0}
 return mark(s),s[0],change(s),scratch[0]
}
func main(){s:=[]int{2};a,b,v,n:=edit(s);println(a,b,len(v),n,s[0])}`)
	checkProfiles(t, dir, "1 9 1 1 9\n")
}

func TestViewStorageReject(t *testing.T) {
	for _, tc := range []struct{ name, body, diagnostic string }{
		{"overlap", "old:=s[1:2:2]; s=s[1:];write(old,s[:1:1]);return s", "overlapping exclusive borrows in call"},
		{"nested overlap", "p:=s; old:=p[1:2:2];p=p[1:];write(old,p[:1:1]);return p", "overlapping exclusive borrows in call"},
		{"other parameter", "p:=s;p=t;return p", ""},
		{"local allocation", "p:=s;p=tmp;return p", ""},
		{"loop prefix", "p:=s;for range 2{p=p[:1];p=p[1:]};return p", "cannot prove remaining length"},
		{"join prefix", "p:=s;if len(t)>0{p=p[:0]};p=p[:1];return p", "cannot prove remaining length"},
		{"full slice", "p:=s;p=p[:0:1];p=p[:2];return p", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func write(x,y []byte){if len(x)>0{x[0]++};if len(y)>0{y[0]++}}
func edit(s,t []byte)[]byte{
 tmp:=make([]byte,70000)
 if len(s)<2||len(tmp)<2{return s}
 `+tc.body+`
}
func main(){s:=make([]byte,4);t:=make([]byte,3);v:=edit(s,t);println(len(v))}`)
			rejectProfilesWith(t, dir, tc.diagnostic)
		})
	}
}

func TestViewStorageLengthReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", `package scan
func Strip(s []byte)[]byte{p:=s;p=p[:0];q:=p;return q}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/scan";"slices")
func main(){s:=[]byte{1};v:=scan.Strip(s);println(slices.Min(v))}`)
	rejectProfilesWith(t, dir, "cannot prove required slice length")
}
