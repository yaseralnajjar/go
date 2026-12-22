// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestRangeReservation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Reserve(s []uint64)([]uint16,int){
 n:=len(s)
 for _,v:=range s{
  if v<10{n+=2;continue}
  if v>12{n+=3}else{n++}
 }
 a:=make([]uint16,0,n)
 for _,v:=range s{a=append(a,uint16(v))}
 return a,n
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 s:=make([]uint64,10000)
 for i:=range s{s[i]=uint64(i)}
 a,n:=leaf.Reserve(s)
 if len(a)==10000&&a[9999]==9999&&n==39984{println("ok")}
}`)
	// The three increments are mutually exclusive. Each input element
	// can require at most four output elements including its initial slot.
	checkProjection(t, dir, 2*39984, 1)

	// A bound on the reservation says nothing about the number appended.
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 s:=make([]uint64,10000)
 a,_:=leaf.Reserve(s)
 println(a[9999])
}`)
	rejectProfilesWith(t, dir, "runtime.panicBounds")
}

func TestRangeCountPasses(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func reserve(s []uint64) []uint16 {
 var n int
 for _,x:=range s{if x>10{n++}}
 for _,x:=range s{if x<20{n+=3}}
 a:=make([]uint16,n)
 return a
}
func main(){
 s:=make([]uint64,10000)
 for i:=range s{s[i]=uint64(i)}
 a:=reserve(s)
 if len(a)==10049{println("ok")}
}`)
	checkProjection(t, dir, 2*10049, 1)
}

func TestRangeCountReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body string }{
		{"too large", "n+=4"},
		{"negative", "n--"},
		{"input dependent", "n+=int(v)"},
		{"same path", "if v==1{n+=2};n+=2"},
		{"backedge", "for range 4{n++}"},
		{"alias", "p:=&n;*p=-1"},
		{"different operation", "n*=2"},
		{"replacement", "n=1; n++"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
func reserve(s []uint64)[]uint16{
 n:=len(s)
 for _,v:=range s{_=v;`+tc.body+`}
 a:=make([]uint16,n)
 return a
}
func main(){a:=reserve([]uint64{1});println(len(a))}`)
			rejectProfiles(t, dir)
		})
	}
}
