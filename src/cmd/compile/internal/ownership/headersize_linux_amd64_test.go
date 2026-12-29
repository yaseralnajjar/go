// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestHeaderSize(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strconv"

// The first wrapper forwards a size requirement. The second
// discharges it locally and accepts an arbitrary string.
func Field(tag, s string)string{
 q:=strconv.QuoteToASCII(s)
 return tag+"="+q
}
func Record(s string)string{
 if len(s)>4096{return "oversize"}
 return "["+Field("request",s)+"]"
}
func Encode(s string)string{
 if len(s)>4096{return "oversize"}
 b:=make([]byte,0,2*len(s)+1)
 b=append(b,'!')
 b=append(b,s...)
 return strconv.Quote(string(b))
}
`)
	write(t, dir, "main.go", `package main
import (
 "bufio"
 "strings"
 "strconv"
 "example.org/check/leaf"
)
func logInput(s string)int{
 r:=bufio.NewReader(strings.NewReader(s))
 n:=0
 for {
  b,err:=r.ReadString(10)
  if err!=nil{return n}
  line:=leaf.Record(b)
  if n==0 && line!="[request=\"GET / HTTP/1.1\\r\\n\"]" {return -1}
  if n==1 && line!="[request=\"X-Note: caf\\u00e9\\r\\n\"]" {return -2}
  n++
 }
}
func walk(s string)bool{
 if 256<len(s){return false}
 for len(s)>0 {
  _,_,tail,err:=strconv.UnquoteChar(s,34)
  if err!=nil{return false}
  q:=strconv.Quote(tail)
  if len(q)<2{return false}
  b:=make([]byte,0,len(s)-1)
  if cap(b)!=len(s)-1{return false}
  s=tail
 }
 return true
}
func main(){
 for range 32{
  if logInput("GET / HTTP/1.1\r\nX-Note: café\r\n")!=2{return}
  if !walk("a\\x21π")||walk("\\"){return}
  a:=leaf.Encode("G\n")
  if a!="\"!G\\n\"" {return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired == 0 || stats.acquired != stats.released {
			return fmt.Errorf("unbalanced text owners: %+v", stats)
		}
		t.Logf("text owners: %+v", stats)
		return nil
	})
}

func TestHeaderSizeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"different input", "if len(t)>100{return};println(strconv.Quote(s))"},
		{"stale", "if len(s)>100{return};s=t;println(strconv.Quote(s))"},
		{"backedge", "if len(s)>100{return};for range 2{println(strconv.Quote(s));s=t}"},
		{"growth", "if len(s)>100{return};for range 60{println(strconv.Quote(s));s=s+s}"},
		{"join", "if len(s)>100 && len(t)>100{return};println(strconv.Quote(s))"},
		{"reslice", "if len(b)>100{return};v:=b[:cap(b)];println(strconv.Quote(string(v)))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"strconv\"\nfunc show(s,t string,b []byte){"+tc.body+"}\nfunc main(){b:=make([]byte,3,4);show(\"test\",\"longer\",b)}")
			rejectProfilesWith(t, dir, "cannot prove the required upper bound on string length")
		})
	}
}

func TestHeaderSizeOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func part(n *int,s string)string{
 *n++
 if *n==1{return s+"1"}
 return s+"2"
}
func pair(a,b string)string{return a+":"+b}
func main(){
 i:=0
 s:="["+pair(part(&i,"a"),part(&i,"b"))+"]"
 if i==2&&s=="[a1:b2]"{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
