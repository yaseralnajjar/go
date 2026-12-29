// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestCloneTextAndBytes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
import "bytes"
func main(){
 var absent []byte
 nilCopy:=bytes.Clone(absent)
 empty:=make([]byte,0)
 emptyCopy:=bytes.Clone(empty)
 if nilCopy!=nil || emptyCopy==nil {return}
 src:=make([]byte,3,7)
 src[0]=255;src[1]=0;src[2]=65
 b:=bytes.Clone(src)
 if len(b)!=3{return}
 src[0]=1
 b[1]=2
 s:=string(b)
 text:=strings.Clone(s)
 if len(text)!=3{return}
 b[0]=3
 s2:=strings.Clone("")
 println(len(b),cap(b),src[0],src[1],text[0],text[1],text[2],len(s2))
}`)
	checkProfiles(t, dir, "3 8 1 0 255 2 65 0\n")
}

func TestRepeatProduct(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Copy(n int,s string)string{return strings.Repeat(s,n)}`)
	write(t, dir, "main.go", `package main
import "strings"
import "example.org/check/leaf"
func main(){
 for i:=range 6{
    t:=leaf.Copy(i,"\xffA")
    println(len(t))
 }
 x:=strings.Repeat("x",65536)
 y:=strings.Repeat("",1<<63-1)
 z:=strings.Repeat(x,2)
 if len(z)!=131072{return}
 println(len(x),len(y),len(z),z[65536])
}`)
	checkProfiles(t, dir, "0\n2\n4\n6\n8\n10\n65536 0 131072 120\n")
}

func TestRejectRepeatProduct(t *testing.T) {
	for _, tc := range []struct{ name, count string }{
		{"negative", "-1"}, {"overflow", "1<<62"}, {"unchecked", "n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "strings"
func run(n int){s:=strings.Repeat("ab",`+tc.count+`);println(len(s))}
func main(){run(2)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove required integer argument range") {
				t.Fatalf("missing product rejection: %v %s", err, out)
			}
		})
	}
}

// Exercise every path through the doubling loop for up to twelve bits.
// Compare the bytes, including NULs and malformed UTF-8, with ordinary Go.
func TestRepeatBinarySteps(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func main(){
 const pattern="a\x00\xff"
 for i:=range 4096{
   s:=strings.Repeat(pattern,i)
   if len(s)!=3*i{return}
   for j:=range len(s){
     if s[j]!=pattern[j%3]{return}
   }
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
