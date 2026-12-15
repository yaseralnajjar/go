// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/hex"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const strideWriter = `package leaf
func Expand(dst,src []int)int{
	for i,v:=range src{
		dst[i*3]=v
		dst[3*i+1]=v+1
		dst[3*i+2]=v+2
	}
	return 3*len(src)
}`

func TestStrideWriter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", strideWriter)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a:=make([]int,7)
	b:=[]int{1,4}
	n:=leaf.Expand(a,b)
	if n!=6||a[6]!=0{return}
	for i:=range 6{if a[i]!=i+1{return}}
	if leaf.Expand(nil,nil)!=0{return}
	if leaf.Expand(a[:3:3],b[1:2])!=3||a[0]!=4||a[2]!=6{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStrideWriterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short", `a:=make([]int,5,8);leaf.Expand(a,[]int{1,2})`},
		{"aliased", `a:=make([]int,8);leaf.Expand(a,a[:2])`},
		{"changed", `a:=make([]int,3);b:=[]int{1};b=append(b,2);leaf.Expand(a,b)`},
		{"indirect", `a:=make([]int,6);f:=leaf.Expand;f(a,[]int{3})`},
		{"deferred", `a:=make([]int,3);defer leaf.Expand(a,[]int{1})`},
		{"resliced", `a:=make([]int,6);a=a[:5];leaf.Expand(a,[]int{1,2})`},
		{"loop", `a:=make([]int,3);b:=[]int{1};for range 2{leaf.Expand(a,b);b=append(b,2)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", strideWriter)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestStrideBodyReject(t *testing.T) {
	for _, tc := range []struct{ name, old, repl string }{
		{"next", "3*i+2", "3*i+3"},
		{"negative", "3*i+2", "3*i-1"},
		{"other_width", "3*i+2", "4*i+2"},
		{"changed_key", "dst[3*i+2]", "i++;dst[3*i+2]"},
		{"shortened", "dst[3*i+2]", "dst=dst[:0];dst[3*i+2]"},
		{"other_loop", "dst[3*i+2]=v+2", "for j:=range dst{dst[3*j+2]=v+2}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", strings.Replace(strideWriter, tc.old, tc.repl, 1))
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){a:=make([]int,6);println(leaf.Expand(a,[]int{1,2}),a[5])}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestHexEncoding(t *testing.T) {
	var input [256]byte
	for i := range input {
		input[i] = byte(i)
	}
	want := hex.EncodeToString(input[:])
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "encoding/hex"
func main(){
	var empty []byte
	x:=hex.EncodeToString(empty)
	if x!=""||hex.Encode(nil,nil)!=0{return}
	s:=make([]byte,256)
	for i:=range s{s[i]=byte(i)}
	dst:=make([]byte,513)
	dst[512]=77
	for range 1024{
		text:=hex.EncodeToString(s)
		n:=hex.Encode(dst,s)
		if len(text)!=512||n!=hex.EncodedLen(len(s))||hex.DecodedLen(n+1)!=len(s)||dst[512]!=77{return}
		encoded:=string(dst)
		if encoded[:512]!=text||text!="`+want+`"{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStrideArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", strideWriter)
	write(t, dir, "use.go", `package use
import "leaf"
func Read()int{a:=make([]int,6);return leaf.Expand(a,[]int{1,2})}`)
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	data, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	const proof = summaryPrefix + "\x02\x12\x03\x02"
	if bytes.Count(data, []byte(proof)) != 1 {
		t.Fatal("missing unique writer stride")
	}
	for _, tc := range []struct{ name, wire, want string }{
		{"valid", proof, ""},
		{"too short", summaryPrefix + "\x02\x12\x04\x02", "cannot prove destination length"},
		{"zero", summaryPrefix + "\x02\x12\x00\x02", "invalid writer stride"},
		{"read-only destination", summaryPrefix + "\x02\x12\x03\x03", "invalid fixed-rate writer signature"},
		{"unit", summaryPrefix + "\x02\x12\x01\x02", "invalid writer stride"},
		{"overlong", summaryPrefix + "\x02\x12\x83\x00", "invalid writer stride"},
		{"overflow", summaryPrefix + "\x02\x12\x81\x01", "invalid writer stride"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(data, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}
