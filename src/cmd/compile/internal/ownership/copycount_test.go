// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestCopyCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Move(d,s []byte)int{return copy(d,s)}
func Both(d,s []byte)int{
 n:=copy(d,s)
 k:=n
 return len(d[:k])+len(s[k:])
}
func Join(d,s []byte,backwards bool)int{
 var n int
 if backwards{n=copy(s,d)}else{n=copy(d,s)}
 return len(d[n:])+len(s[n:])
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 d:=make([]byte,5)
 s:=make([]byte,7)
 n:=leaf.Move(d,s)
 if len(d[:n])!=5{return}
 if leaf.Both(d,s)!=7 || leaf.Both(s,d)!=5 || leaf.Both(d,nil)!=0{return}
 if leaf.Join(d,s,true)!=2 || leaf.Join(s,d,false)!=2{return}
 k:=copy(d,s)
 d=d[:0]
 a:=make([]byte,k)
 if len(a)==5{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestCopyCountReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body string }{
		{"shortened destination", "d=d[:0];println(len(d[n:]))"},
		{"shortened source", "s=s[:0];println(len(s[n:]))"},
		{"shortened branch", "if flag{d=d[:0]};println(len(d[n:]))"},
		{"shortened backedge", "for range 2{println(len(d[n:]));d=d[:0]}"},
		{"strict index", "println(d[n])"},
		{"unknown count", "if flag{n++};println(len(d[n:]))"},
		{"wrong header", "p:=make([]byte,0);println(len(p[n:]))"},
		{"width", "p:=make([]int,n);println(len(p))"},
		{"mutable cursor", "i:=0;for i<len(s){i++;s=s[:0]};println(len(s[i:]))"},
		{"stale guard", "if n>0{d=d[:0];println(d[n-1])}"},
		{"tuple", "n,d=n,d[:0];println(len(d[n:]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
func run(d,s []byte,flag bool){
 n:=copy(d,s)
 _=n
 `+tc.body+`
}
func main(){d:=make([]byte,5);s:=make([]byte,7);run(d,s,true)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Keep ownership of the backing array throughout. Only the generation
// of the slice header distinguishes the valid and invalid queries.
func TestCopyHeaderLifetime(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"before", "if flag{d=d[:0]};n:=copy(d,s);k:=n;return len(d[k:])", true},
		{"after", "n:=copy(d,s);k:=n;v:=len(d[k:]);d=d[:0];return v", true},
		{"branch", "n:=copy(d,s);k:=n;if flag{d=d[:0]};return len(d[k:])", false},
		{"backedge", "n:=copy(d,s);k:=n;v:=0;for range 2{v+=len(d[k:]);d=d[:0]};return v", false},
		{"cursor", "i:=0;for i<len(d){i=len(d);d=d[:0]};return len(d[i:])", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
func process(s []byte, flag bool)int{
 var d []byte
 d=append(d,s...)
 `+tc.body+`
}
func main(){s:=make([]byte,7);println(process(s,true))}`)
			if tc.valid {
				checkProfiles(t, dir, "0\n")
			} else {
				rejectProfilesWith(t, dir, "runtime.panicBounds")
			}
		})
	}
}
