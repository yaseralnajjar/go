// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestInitialAllocationCounts(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 src:=make([]byte,3,10)
 s:="abc"
 n:=len(src)
 k:=len(src)+1+len(s)+1
 src=append(src,42)
 b:=make([]byte,n,k)
 println(len(b),cap(b))
 c:=make([]byte,0,3*len(s)/2)
 println(cap(c))
 var empty []byte
 d:=make([]byte,len(empty),len(empty)+len(s)+2)
 println(len(d),cap(d))
}`)
	checkProfiles(t, dir, "3 8\n4\n0 5\n")
}

func TestInitialAllocationCountsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"branch", "if flag{b=append(b,4)};a:=make([]byte,len(b),3);println(len(a))"},
		{"backedge", "for range 2{a:=make([]byte,len(b),3);println(len(a));b=append(b,4)}"},
		{"rewrite", "n:=len(b);n++;a:=make([]byte,n,3);println(len(a))"},
		{"short", "a:=make([]byte,len(b)+1,cap(b));println(len(a))"},
		{"overflow", "a:=make([]byte,0,len(b)*(1<<62));println(len(a))"},
		{"width", "a:=make([]uint64,0,len(b)*(1<<44));println(len(a))"},
		{"conversion", "x:=[]byte(\"abc\");a:=make([]byte,0,cap(x)+len(b));println(len(a))"},
		{"negative", "a:=make([]byte,len(b)-4);println(len(a))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc test(flag bool){b:=make([]byte,3);"+tc.body+"}\nfunc main(){test(true)}")
			rejectProfiles(t, dir)
		})
	}
}
