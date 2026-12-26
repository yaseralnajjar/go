// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const transferCountCaller = `package main
import "example.org/check/stream"
func take(p []byte,fail bool) int {
 n,_:=stream.Transfer(p,fail)
 return len(p[:n])
}
func main(){
 p:=make([]byte,17)
 println(take(p,false),take(p,true),take(nil,false))
}`

func TestAccumulatedCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", transferCountCaller)
	write(t, dir, "stream/count.go", `package stream
import "io"
func chunk(p []byte)(int,error){return copy(p,"abc"),nil}
func Transfer(p []byte,fail bool)(int,error){
 total:=0
 for len(p)>0 {
  n,e:=chunk(p)
  if e!=nil{return total,e}
  total+=n
  if fail{return total,io.ErrShortWrite}
  if n==len(p){return total,nil}
  p=p[n:]
 }
 return total,nil
}`)
	checkProfiles(t, dir, "17 3 0\n")
}

func TestAccumulatedCountReject(t *testing.T) {
	for _, tc := range []struct{ name, step string }{
		{"repeat", "total+=n;total+=n;p=p[n:]"},
		{"reassign", "total+=n;n=0;p=p[n:]"},
		{"header", "total+=n;p=p[:cap(p)];p=p[n:]"},
		{"path", "total+=n;if fail{continue};p=p[n:]"},
		{"skipped cut", "total+=n;if fail{p=p[n:]}"},
		{"overwrite", "total+=n;total=42;p=p[n:]"},
		{"unchecked sign", "n,_=bad(p);total+=n;if n<0{return total,nil};p=p[n:]"},
		{"stale length", "if fail{p=p[:0]};total+=n;if fail{return total,nil};p=p[n:]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", transferCountCaller)
			write(t, dir, "stream/count.go", `package stream
import "syscall"
func bad(p []byte)(int,error){return syscall.Read(-1,p)}
func Transfer(p []byte,fail bool)(int,error){
 total:=0
 for len(p)>0 {
  n:=copy(p,"abc")
  `+tc.step+`
 }
 return total,nil
}`)
			rejectProfiles(t, dir)
		})
	}
}
