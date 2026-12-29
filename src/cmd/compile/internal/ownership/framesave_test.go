// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestFrameSliceSave(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"alias", "s:=leaf.New();v:=s;defer note(s);s=append(s,2);s[0]=42;note(v)", "7 42\n7 42\n"},
		{"imported", "s:=leaf.New();defer note(s);s[0]=42", "7 42\n"},
		{"spare capacity", "s:=leaf.New();defer note(s);s=append(s,9);s[0]=8;note(s)", "8 8\n7 8\n"},
		{"grow", "s:=leaf.Full();s[0]=3;defer note(s);s=append(s,9);s[0]=4;note(s)", "9 4\n8 3\n"},
		{"conditional", "s:=leaf.Full();s[0]=3;if yes{defer note(s)};s=append(s,9);s[0]=4;note(s)", "9 4\n8 3\n"},
		{"nested return", "s:=leaf.Full();s[0]=3;if yes{defer note(s);s=append(s,9);s[0]=4;return};note(s)", "8 3\n"},
		{"unwind", "defer func(){recover()}();s:=leaf.Full();s[0]=3;defer note(s);s=append(s,9);s[0]=4;panic(1)", "8 3\n"},
		{"multiple", "s:=leaf.Full();a:=leaf.Full();s[0]=1;a[0]=2;defer both(s,a);s=append(s,1);s[0]=3;a[0]=4", "8 1\n8 4\n"},
		{"repeat", "s:=leaf.Full();s[0]=1;defer note(s);s=append(s,s...);s[0]=2;defer note(s);s=append(s,s...);s[0]=3", "16 2\n8 1\n"},
		{"early", "s:=leaf.Full();s[0]=7;defer note(s);if yes{return};defer note(s);s=append(s,2)", "8 7\n"},
		{"large", "s:=make([]leaf.Word,65536);s[0]=4;defer note(s);s=append(s,9);s[0]=5", "65536 4\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/main.go", fixedLeaf+"\n//go:noinline\nfunc Full() []Word {return make([]Word,8)}\n")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func note(s []leaf.Word){if len(s)>0{println(len(s),s[0])}}
func both(s,t []leaf.Word){note(s);note(t)}
func run(yes bool){`+tc.body+`}
func main(){run(true)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestSizedSliceSave(t *testing.T) {
	for _, tc := range []struct{ name, init string }{
		{"sized", "s:=make([]byte,len(source));copy(s,source)"},
		{"clone", "s:=append([]byte(nil),source...)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func show(b []byte){if len(b)>0{println(len(b),b[0])}else{println(len(b))}}
func run(source []byte,save bool){
 `+tc.init+`
 if save{defer show(s)}
 s=append(s,0,0,0,0,0,0,0,0,0)
 if len(s)>0{s[0]=7}
}
func main(){
 b:=[]byte{42,43,44,45,46,47,48,49}
 run(b,true);run(b,false)
 var empty []byte
 run(empty,true);run(empty,false)
}`)
			checkProfiles(t, dir, "8 42\n0\n")
		})
	}
}

func TestFrameSliceSaveReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"repeated alias", "s:=leaf.New();defer note(s);for range 2{v:=s;s=append(s,2);note(v)}"},
		{"overlap", "s:=leaf.New();defer put(s,s);s=append(s,3)"},
		{"loop", "s:=leaf.New();for range 2{defer note(s);s=append(s,5)}"},
		{"nested", "if yes{s:=leaf.New();defer note(s);s=append(s,7)}"},
		{"range", "s:=leaf.New();defer note(s);for range s{s=append(s,3)}"},
		{"replace", "s:=leaf.New();defer note(s);s=leaf.New();note(s)"},
		{"move", "s:=leaf.New();defer note(s);q:=s;q=append(q,2);note(q)"},
		{"scope", "s:=leaf.New();if yes{q:=make([]leaf.Word,len(s));defer note(q)}"},
		{"clone", "s:=leaf.New();q:=append([]leaf.Word(nil),s...);defer note(q);v:=q;q=append(q,1);note(v)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/main.go", fixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func note(s []leaf.Word){println(len(s))}
func put(a,b []leaf.Word){if len(a)>0&&len(b)>0{a[0]=b[0]}}
func run(yes bool){`+tc.body+`}
func main(){run(true)}`)
			rejectProfiles(t, dir)
		})
	}
}
