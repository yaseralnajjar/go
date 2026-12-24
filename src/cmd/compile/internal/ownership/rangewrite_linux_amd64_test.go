// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// Two out-of-range positive values reserve two words each, but only
// emit one. The receiver must release the entire original allocation.
func TestEncodeUTF16(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf16"
func main(){
 empty:=utf16.Encode(nil)
 if empty==nil||len(empty)!=0{return}
 src:=make([]rune,0x110004)
 for i:=range src{src[i]=rune(i)}
 src[0x110001]=0x7fffffff
 src[0x110002]=-1
 src[0x110003]=-0x80000000
 words:=utf16.Encode(src)
 if len(words)!=0x210004{return}
 for i,w:=range words{
  want:=0xfffd
  if i<0x10000 {
   if i<0xd800||i>=0xe000{want=i}
  }else if i<0x210000{
   v:=(i-0x10000)>>1
   if i&1==0{want=0xd800+(v>>10)}else{want=0xdc00+(v&1023)}
  }
  if int(w)!=want{return}
 }
 decoded:=utf16.Decode(words)
 if len(decoded)!=0x110004{return}
 for i,r:=range decoded{
  want:=i
  if i>=0x110000||i>=0xd800&&i<0xe000{want=0xfffd}
  if int(r)!=want{return}
 }
 println("ok")
}`)
	checkProjection(t, dir, 2*0x210006, 1)
}

const expandRange = `package main
func expand(s []int64)[]byte{
 n:=len(s)
 for _,v:=range s{if v<=-8||v>=123{n++}}
 a:=make([]byte,n)
 n=0
 for _,v:=range s{
  if 123<=v||v < -9 {
   a[n]=byte(v)
   a[n+1]=42
   n+=2
  }else{
   a[n]=byte(v)
   n++
  }
 }
 return a[:n]
}
func main(){
 a:=expand([]int64{-1<<63,-10,-9,-8,122,123,1<<63-1})
 for _,v:=range a{println(v)}
}`

func TestRangeWrite(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", expandRange)
	checkProfiles(t, dir, "0\n42\n246\n42\n247\n248\n122\n123\n42\n255\n42\n")
}

func TestRangeWriteReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, from, to string }{
		{"one value", "v>=123", "v>123"},
		{"negative boundary", "v<=-8", "v < -10"},
		{"last element", "v>=123", "v>=123 && v!=1<<63-1"},
		{"first element", "v<=-8", "v<=-8 && v!= -1<<63"},
		{"excess write", "a[n+1]", "a[n+2]"},
		{"negative offset", "a[n+1]", "a[n-1]"},
		{"excess advance", "n+=2", "n+=3"},
		{"short advance", "n+=2", "n++"},
		{"input mutation", "n=0", "s[2]=123;n=0"},
		{"alias mutation", "n=0", "alias:=s;alias[2]=123;n=0"},
		{"different source", "range s{\n  if", "range []int64{123,123}{\n  if"},
		{"missing reset", "n=0", "n=1"},
		{"cursor alias", "n=0", "p:=&n;*p=1"},
		{"changed element", "if 123", "v=123;if 123"},
		{"changed cursor", "a[n]=byte(v)", "n,v=100,v;a[n]=byte(v)"},
		{"late change", "return a", "n++;return a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := strings.Replace(expandRange, tc.from, tc.to, 1)
			if s == expandRange {
				t.Fatal("missing replacement")
			}
			write(t, dir, "main.go", s)
			rejectProfiles(t, dir)
		})
	}
}

// Returning the entire buffer deliberately removes the prefix check.
// The stores themselves must retain bounds checks if either decision
// tree can reach a wider arm for even one unreserved value.
func TestClassifiedRange(t *testing.T) {
	dir := setup(t)
	const source = `package main
func classify(x int64)int{
 if x==1<<63-1 || x<=-9{return 2}
 return 1
}
func pair(x int64)(byte,byte){return byte(x),byte(x>>8)}
func encode(s []int64)[]byte{
 n:=len(s)
 for _,v:=range s{if v < -8 || v==1<<63-1 {n++}}
 out:=make([]byte,n)
 n=0
 for _,v:=range s{
  switch classify(v){
  default:
   out[n]=byte(v)
   n++
  case 2,3:
   a,b:=pair(v)
   out[n]=a
   out[n+1]=b
   n+=2
  }
 }
 return out
}
func main(){
 a:=encode([]int64{-9,-8,0,1<<63-1})
 for _,v:=range a{println(v)}
}`
	write(t, dir, "main.go", source)
	checkProfiles(t, dir, "247\n255\n248\n0\n255\n255\n")
	for _, tc := range []struct{ name, from, to string }{
		{"wider classifier", "x<=-9", "x<=-8"},
		{"wrong return", "return 1", "return 3"},
		{"nonconstant tag", "return 1", "return int(x)"},
		{"fallthrough", "n++\n  case", "n++;fallthrough\n  case"},
		{"argument change", "classify(v)", "classify(-v)"},
		{"write past cursor", "out[n+1]", "out[n+2]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := strings.Replace(source, tc.from, tc.to, 1)
			if s == source {
				t.Fatal("missing replacement")
			}
			write(t, dir, "main.go", s)
			rejectProfiles(t, dir)
		})
	}

	t.Run("mutate unread input", func(t *testing.T) {
		s := strings.NewReplacer("pair(x int64)(byte,byte){", "pair(x int64,s []int64)(byte,byte){if len(s)>1{s[1]=-9};", "pair(v)", "pair(v,s)").Replace(source)
		write(t, dir, "main.go", s)
		rejectProfiles(t, dir)
	})
}

func TestDecodeScanLifetime(t *testing.T) {
	dir := setup(t)
	decoder, _, _ := strings.Cut(decodeProgram, "func show")
	write(t, dir, "main.go", decoder+fmt.Sprintf(`
func main(){
 for range 64 {
  v,ok:=decode(%q)
  if !ok || len(v)!=131072 || v[0]!='b' || v[131071]!='a' {return}
  _,valid:=decode("!ab#")
  if valid {return}
 }
 println("done")
}`, strings.Repeat("!ab", 65536)))
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err == nil && (stats.acquired < 128 || stats.peakObjects < 2 || stats.peakObjects > 3) {
			return fmt.Errorf("unexpected decoder lifetimes: %+v", stats)
		}
		t.Logf("decoded buffers: %+v", stats)
		return err
	})
}
