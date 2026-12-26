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

func TestSliceUpdates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func digit(x int) int { println(x);return x }
func write(b []byte, x,y int) []byte {
 b=append(b,'[')
 for i:=0;i<x;i++{
  if i==y{return append(b,'!')}
  b=append(b,byte('A'+i))
 }
 return append(b,']')
}
func wrap(p []byte,n int) []byte {
 p=append(p,'#')
 p=write(p,n,2)
 return p
}
func Render(n int)string{
 b:=make([]byte,0,1)
 b=write(b,digit(2),digit(3))
 for i:=0;i<n;i++ { b=wrap(b,i) }
 return string(b)
}
func Start(n int)string { return string(write(nil,n,3)) }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Render(4));println(leaf.Start(6))}`)
	checkProfiles(t, dir, "2\n3\n[AB]#[]#[A]#[AB]#[AB!\n[ABC!\n")
}

func TestSliceUpdatesInitialCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func grow(b []int,n int)[]int{
 spare:=cap(b)-len(b)
 for i:=0;i<n;i++{b=append(b,spare)}
 return b
}
func main(){b:=make([]int,1,5);b=grow(b,2000);if len(b)>1{println(len(b),b[1])}}`)
	checkProfiles(t, dir, "2001 4\n")
}

func TestSliceUpdatesReject(t *testing.T) {
	for _, tc := range []struct{ name, body, main string }{
		{"borrowed", "b=append(b,1);return b", "v:=b[:];v=grow(v);println(len(v))"},
		{"live view", "b=append(b,2);v:=b[:];b=append(b,1);println(len(v));return b", "b=grow(b)"},
		{"captured", "b=append(b,1);return b", "defer func(){println(len(b))}();b=grow(b)"},
		{"second trip", "println(cap(b));b=append(b,1);return b", "for range 2{b=grow(b)}"},
		{"other arm", "if len(b)>0{b=append(b,1)};println(cap(b));return b", "b=grow(b)"},
		{"exception", "defer println(42);b=append(b,1);return b", "b=grow(b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc grow(b []int)[]int{"+tc.body+"}\nfunc main(){b:=make([]int,1);"+tc.main+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestQuoteRuneOwnership(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strconv"
func run(r rune)bool{
 a:=strconv.QuoteRune(r)
 b:=strconv.QuoteRuneToASCII(r)
 c:=strconv.QuoteRuneToGraphic(r)
 if r==0x2600{return a=="'☀'"&&b=="'\\u2600'"&&c=="'☀'"}
 if r==0xa0{return a=="'\\u00a0'"&&b==a&&c=="' '"}
 if r==39{return a=="'\\''"&&b==a&&c==a}
 if r==10{return a=="'\\n'"&&b==a&&c==a}
 if r==0x1f600{return a=="'😀'"&&b=="'\\U0001f600'"&&c==a}
 return a=="'�'"&&b=="'\\ufffd'"&&c==a
}
func main(){
 for range 16{
  if !run(39)||!run(10)||!run(0xa0)||!run(0x2600)||!run(0x1f600)||!run(-1)||!run(0xd800)||!run(0x110000){return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err == nil && (stats.acquired < 16 || stats.peakObjects > 16) {
			return fmt.Errorf("unexpected allocation lifetime across calls: %+v", stats)
		}
		return err
	})
}

const groupLookup = `package main
var spans=[]uint16{0,3,5,6}
func find[S ~[]E,E ~uint16](s S, k E)(int,bool) {
 n:=len(s)
 i,j:=0,n
 for i<j{
  h:=i+(j-i)>>1
  if s[h]<k{i=h+1}else{j=h}
 }
 return i,i<n && s[i]==k
}
`

func TestSearchGroup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", groupLookup+`
func has(k int)bool{
 v,a:=uint16(k),spans
 i,_:=find(a,v)
 return i<len(a)&&a[i&^1]<=v&&v<=a[i|1]
}
func main(){for i:=0;i<8;i++{println(has(i))}}`)
	checkProfiles(t, dir, "true\ntrue\ntrue\ntrue\nfalse\ntrue\ntrue\nfalse\n")
}

func TestSliceUpdatesStackView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func grow(b []int)[]int{
 v:=b[:]
 b=append(b,1)
 if len(b)>0{b[0]=2}
 if len(v)>0{println(v[0])}
 return b
}
func main(){
 a:=make([]int,1)
 a=grow(a)
 b:=make([]int,1,2)
 b=grow(b)
}`)
	checkProfiles(t, dir, "0\n2\n")
}

func TestSearchGroupReject(t *testing.T) {
	for _, tc := range []struct{ name, from, to, body string }{
		{"partial group", "0,3,5,6", "0,3,5", ""},
		{"wrong mask", "i|1", "i|4", ""},
		{"unguarded", "i<len(a)", "i<=len(a)", ""},
		{"reassigned", "i,_:=find(a,v)", "i,_:=find(a,v);i=-1", ""},
		{"another result", "return i,i<n", "return -1,i<n", ""},
		{"early exit", "n:=len(s)", "if k==4{return -2,false};n:=len(s)", ""},
		{"bad distance", "j-i", "i-j", ""},
		{"other header", "i<len(a)", "i<8", ""},
		{"table store", "", "", "a[0]=1"},
		{"generic store", "", "", "change(a)"},
		{"indirect store", "", "", "relay(a)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := groupLookup + `
func change[T ~uint16](s []T){if len(s)>0{s[0]=1}}
func relay[T ~uint16](s []T){change(s)}
func has(k int)bool{
 v,a:=uint16(k),spans
 ` + tc.body + `
 i,_:=find(a,v)
 return i<len(a)&&a[i|1]>=v
}
func main(){println(has(6))}`
			if tc.from != "" {
				source = strings.Replace(source, tc.from, tc.to, 1)
			}
			write(t, dir, "main.go", source)
			rejectProfiles(t, dir)
		})
	}
}
