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
		{"indirect", `a:=make([]int,6);f:=leaf.Expand;fp:=&f;(*fp)(a,[]int{3})`},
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
	proof := summaryPrefix + "\x02\x12\x03\x02"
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
		// With a source and bitmap there is no room for a trim count.
		{"bounded projection", summaryPrefix + string([]byte{2, 15, 1, 2}), "invalid bitmap length"},
		{"bounded mutable projection", summaryPrefix + string([]byte{2, 23, 0, 2}), "invalid bitmap length"},
		{"projection", summaryPrefix + string([]byte{2, 14, 0, 2}), "result kind does not match signature"},
		{"mutable projection", summaryPrefix + string([]byte{2, 22, 0, 2}), "result kind does not match signature"},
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

func TestStrideLengthGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "encoding/hex"
func encode(dst,src []byte)int{
	if len(src)>len(dst)/2{return -1}
	return hex.Encode(dst,src)
}
func encodeWide(dst,src []byte)int{
	need:=len(src)*3
	if len(dst)>=need{return hex.Encode(dst,src)}
	return -1
}
func encodeExact(dst,src []byte)bool{
	return 2*len(src)==len(dst)&&hex.Encode(dst,src)==len(dst)
}
func expand(dst,src []byte)int{
	if len(src)<=len(dst)/3{
		for i,v:=range src{
			dst[3*i+2]=v
		}
		return 3*len(src)
	}
	return -1
}
func main(){
	a:=make([]byte,6)
	b:=[]byte{10,255}
	if encode(a[:3],b)!=-1||encode(a[:4],b)!=4||string(a[:4])!="0aff"{return}
	if encodeWide(a[:5],b)!=-1||encodeWide(a,b)!=4{return}
	if encodeExact(a,b)||!encodeExact(a[:4],b)||!encodeExact(nil,nil){return}
	if expand(a[:5],b)!=-1||expand(a,b)!=6||a[2]!=10||a[5]!=255{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStrideLengthGuardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"reversed", `if len(src)>=len(dst)/2{return hex.Encode(dst,src)}`},
		{"insufficient", `if len(src)<=len(dst){return hex.Encode(dst,src)}`},
		{"wrong_direction", `if 2*len(dst)<=len(src){return hex.Encode(dst,src)}`},
		{"rounded", `if len(src)/2<=len(dst){return hex.Encode(dst,src)}`},
		{"narrow", `if int32(len(src))*2<=int32(len(dst)){return hex.Encode(dst,src)}`},
		{"overflow", `if (1<<62)*len(src)<=len(dst){return hex.Encode(dst,src)}`},
		{"capacity", `if 2*len(src)<=cap(dst){return hex.Encode(dst,src)}`},
		{"or", `if 2*len(src)<=len(dst)||len(dst)==0{return hex.Encode(dst,src)}`},
		{"outside", `if 2*len(src)<=len(dst){println(1)};println(hex.Encode(dst,src))`},
		{"other", `if 2*len(other)<=len(dst){return hex.Encode(dst,src)}`},
		{"resliced", `if len(src)<=len(dst)/2{dst=dst[:0];return hex.Encode(dst,src)}`},
		{"stale", `n:=len(dst)/2;dst=dst[:0];if len(src)<=n{return hex.Encode(dst,src)}`},
		{"loop", `if len(src)<=len(dst)/2{for range 2{hex.Encode(dst,src);dst=dst[:0]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "encoding/hex"
func check(dst,src,other []byte)int{`+tc.body+`;return -1}
func main(){a:=make([]byte,4);println(check(a,[]byte{1,2},nil))}`)
			rejectProfiles(t, dir)
		})
	}
}

// The count is checked at allocation. Its relationship to src holds
// only while the saved count and both headers are unchanged.
func TestAllocationOffset(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func expand(src []byte) int {
	n:=2+len(src)
	if n<2||n>8192{return -1}
	dst:=make([]int,n)
	for i,v:=range src{dst[2+i]=int(v)}
	dst[len(src)]++
	return dst[len(src)+1]+dst[0]
}
func main(){println(expand(nil),expand([]byte{4,5,6}))}`)
	checkProfiles(t, dir, "1 6\n")
}

func TestAllocationOffsetReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"range one past", "for i:=range src{dst[i+2]++}"},
		{"length one past", "dst[len(src)+1]++"},
		{"different source", "for i:=range other{dst[i+1]++}"},
		{"count reassigned", "n=1;d:=make([]int,n);d[len(src)]++"},
		{"truncation", "dst=dst[:1];dst[len(src)]++"},
		{"loop", "for range 2{dst[len(src)]++;dst=dst[:1]}"},
		{"short alternative", "short:=make([]int,1);s:=dst;if flag{s=short};s[len(src)]++"},
		{"capacity only", "d:=make([]int,0,n);d[len(src)]++"},
		{"narrow count", "k:=int(uint8(len(src)+1));d:=make([]int,k);d[len(src)]++"},
		{"different offset", "m:=len(src);if m>4096{return};d:=make([]int,m);d[len(src)]++"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func check(src,other []byte,flag bool){
	n:=len(src)+1
	if n<1||n>4096{return}
	dst:=make([]int,n)
	clear(dst)
	`+tc.body+`
}
func main(){check([]byte{1,2},[]byte{3,4,5},true)}`)
			rejectProfiles(t, dir)
		})
	}
}

// An initializer moves into a block during statement checking. The
// reassignment oracle must still see its writes inside the block.
func TestInitializerBoundsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"if", "if n=1;n>0&&n<4096{ @ }"},
		{"nested", "if n=1;flag{if n>0&&n<4096{ @ }}"},
		{"switch", "switch n=1;flag{case true:if n>0&&n<4096{ @ }}"},
		{"tuple", "if n,flag=1,true;flag{if n>0&&n<4096{ @ }}"},
		{"increment", "if n--;n>0&&n<4096{ @ }"},
		{"saved length", "m:=len(other);if m=3;m>2{other[2]++}"},
		{"index", "k:=0;if k=3;k>=0&&k<len(src){other[k]++}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			body := strings.ReplaceAll(tc.body, "@", "dst:=make([]int,n);dst[len(src)]=42;println(dst[0])")
			write(t, dir, "main.go", `package main
func check(src,other []byte,flag bool){
	n:=len(src)+1
	println(n)
	`+body+`
}
func main(){check([]byte{1,2,3,4},[]byte{0},true)}`)
			rejectProfiles(t, dir)
		})
	}
}
