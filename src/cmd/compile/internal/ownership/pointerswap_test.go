// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestPointerSwap(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"fixed", "s[0],s[2]=s[2],s[0]"},
		{"same", "s[1],s[1]=s[1],s[1];s[2],s[0]=s[0],s[2]"},
		{"from end", "s[0],s[len(s)-1]=s[len(s)-1],s[0]"},
		{"narrow", "s[uint8(0)],s[uint32(2)]=s[2],s[0]"},
		{"expired", "q:=s[0];if *q!=1{return};s[0],s[2]=s[2],s[0]"},
		{"guard", "if len(s)>=3{s[0],s[2]=s[2],s[0]}"},
		{"loop", "for range 257{s[0],s[2]=s[2],s[0]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+`func main(){
	s:=[]*int{cell(1),cell(2),cell(3)}
	`+tc.body+`
	if *s[0]==3 && *s[1]==2 && *s[2]==1{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestPointerSwapReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "s[0],s[1]=s[1],s[1]"},
		{"non permutation", "s[0],s[1]=s[1],s[2]"},
		{"other header", "v:=[]*int{cell(4)};s[0],v[0]=v[0],s[0]"},
		{"effectful", "s[0],s[index()]=s[index()],s[0]"},
		{"stale", "s=s[:1];s[0],s[1]=s[1],s[0]"},
		{"before start", "s[0],s[len(s)-4]=s[len(s)-4],s[0]"},
		{"end", "s[0],s[len(s)]=s[len(s)],s[0]"},
		{"borrow first", "q:=s[0];s[0],s[1]=s[1],s[0];add(q)"},
		{"borrow last", "q:=s[1];s[0],s[1]=s[1],s[0];add(q)"},
		{"range value", "for _,p:=range s{s[0],s[1]=s[1],s[0];add(p)}"},
		{"deferred", "defer add(s[1]);s[0],s[1]=s[1],s[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+`func index()int{println("index");return 1}
func main(){s:=[]*int{cell(1),cell(2),cell(3)};`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
