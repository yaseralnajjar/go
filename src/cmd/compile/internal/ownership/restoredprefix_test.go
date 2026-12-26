// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestRestoredPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func edit(s []int,flag bool)[]int{
 if len(s)<4{return s}
 if flag{s=s[:1]}else{s=s[:2]}
 s=s[:4]
 s[3]++
 return s
}
func local(s []int) []int {
 if len(s)<3{return s}
 p:=s[:3]
 p=p[:0]
 p=p[:2]
 return p
}
func main(){
 s:=[]int{1,2,3,4}
 a:=edit(s,true)
 b:=edit(s,false)
 c:=local(s)
 println(len(a),cap(b),s[3],len(c),cap(c))
}`)
	checkProfiles(t, dir, "4 4 6 2 4\n")
}

func TestRestoredPrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, edit string }{
		{"indexed read", "s=s[:1];println(s[3])"},
		{"clipped", "s=s[:1];s=s[:len(s):len(s)];s=s[:4]"},
		{"conditional clip", "s=s[:1];if flag{s=s[:len(s):len(s)]};s=s[:4]"},
		{"advanced", "s=s[:2];s=s[1:];s=s[:4]"},
		{"branch", "if flag{s=s[1:]}else{s=s[:1]};s=s[:4]"},
		{"backedge", "for range 2{s=s[:4];s=s[1:]}"},
		{"too far", "s=s[:1];s=s[:5]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func edit(s []int,flag bool)[]int{
 if len(s)<4{return s}
 `+tc.edit+`
 return s
}
func main(){s:=[]int{1,2,3,4};p:=edit(s,true);println(len(p))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A nonescaping returned view can still expose capacity, including
// after an intermediate function forwards it to another reader.
func TestRestoredCapacityReject(t *testing.T) {
	for _, tc := range []struct{ name, read string }{
		{"direct", "return cap(s)"},
		{"forwarded", "return measure(s)"},
		{"clipped alias", "q:=s[:0];return cap(q)"},
		{"resliced", "t:=s[:3];return len(t)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "slices"
func measure(s []byte)int{return cap(s)}
func edit(s []byte)int{
 if len(s)>=4 {
  s=slices.Delete(s,0,2)
  `+tc.read+`
 }
 return 0
}
func main(){data:=[]byte("abcd");println(edit(data))}`)
			rejectProfilesWith(t, dir, "capacity affected by slice lowering")
		})
	}
}
