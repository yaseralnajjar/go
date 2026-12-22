// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// The standard decoder passes a fresh local to a private accumulating
// helper. Cover all single words, all valid pairs and malformed boundaries.
func TestDecodeUTF16(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf16"
func main(){
 empty:=utf16.Decode(nil)
 if empty==nil||len(empty)!=0{return}
 bad:=utf16.Decode([]uint16{0xdc00,0xd800,65,0xd800,0xd800,0xdc00,0xdbff})
 if len(bad)!=6{return}
 for i,r:=range bad{
  want:=0xfffd
  if i==2{want=65}
  if i==4{want=0x10000}
  if int(r)!=want{return}
 }
 var words []uint16
 for i:=range 0x110000{
  if i<0x10000{
   words=append(words,uint16(i))
   words=append(words,0)
  }else{
   v:=i-0x10000
   words=append(words,uint16(0xd800+(v>>10)),uint16(0xdc00+(v&1023)))
  }
 }
 got:=utf16.Decode(words)
 if len(got)!=0x120000{return}
 for i,r:=range got{
  want:=i-0x10000
  if i<0x20000{
   want=i>>1
   if i&1!=0{want=0}else if want>=0xd800&&want<0xe000{want=0xfffd}
  }
  if int(r)!=want{return}
 }
 println("ok")
}`)
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var largest uint64
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			largest = max(largest, g.size)
		})
		if err == nil && (largest < 4*0x120000 || stats.peakBytes < 4*0x120000+2*0x220000) {
			return fmt.Errorf("missing decoded storage: largest %d, stats %+v", largest, stats)
		}
		return err
	})
}

func TestSliceTail(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func digit(x int)int{println(x);return x}
func Encode(s []byte)[]byte{
 b:=make([]byte,1,4101)
 b[0]=42
 return put(digit(1),b,s,digit(2))
}
func put(a int,b,s []byte,z int)[]byte{
 for _,v:=range s{
  if v==0{return b}
  b=append(b,v+byte(a+z))
 }
 return b
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 b:=leaf.Encode([]byte{4,5,0,6})
 c:=leaf.Encode([]byte{1})
 for _,x:=range b{println(x)}
 for _,x:=range c{println(x)}
}`)
	checkProfiles(t, dir, "1\n2\n1\n2\n42\n7\n8\n42\n4\n")
}

func TestSliceTailReject(t *testing.T) {
	const grow = `func grow(b []byte)[]byte{b=append(b,1);return b}
`
	for _, tc := range []struct{ name, helpers, body string }{
		{"borrowed input", grow, "return grow(s)"},
		{"view", grow, "b:=s[:];return grow(b)"},
		{"defer", grow, "b:=make([]byte,0,4);defer func(){println(len(b))}();return grow(b)"},
		{"two uses", grow, "a:=grow(s);return grow(a)"},
		{"overlap", `func both(a,b []byte)[]byte{a=append(a,2);b=append(b,3);return a}
`, "b:=make([]byte,0,4);return both(b,b)"},
		{"retained", `func hold(b []byte)[]byte{q:=b[:];b=append(b,1);println(q[0]);return b}
`, "b:=make([]byte,1);return hold(b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.helpers+`
func f(s []byte)[]byte{`+tc.body+`}
func main(){b:=f([]byte{42});println(len(b))}`)
			rejectProfiles(t, dir)
		})
	}
}
