// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestByteView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "reader/reader.go", `package reader
func Same(a,b string)bool{return a==b}
func Window(s string)bool{return len(s)==3&&s[1]==0xff}
func Forward(s string)bool{return Window(s)}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/reader"
	"unicode/utf8"
	"strings"
)
type Bytes []byte
func inspect(s string)bool{return reader.Forward(s)}
func main(){
	b:=Bytes{1,2,255,4,5}
	var empty []byte
	if !reader.Same(string(empty),"") || !reader.Same(string(b),string(b)) {return}
	if !inspect(string(b[1:4:5])) || !reader.Window(string(b[1:4])){return}
	if !strings.EqualFold(string(b),string(b))||utf8.RuneCount(b)!=5{return}
	b[2]=1
	if inspect(string(b[1:4])){return}
	for range 30{
		b[2]=255
		if !reader.Forward(string(b[1:4])){return}
		b[2]=0
		if reader.Forward(string(b[1:4])){return}
	}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestByteViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"retain", "println(reader.Relay(string(b)))", "may retain borrowed bytes"},
		{"substring", "println(reader.Tail(string(b)))", "may retain borrowed bytes"},
		{"forward", "println(forward(string(b)))", "may retain borrowed bytes"},
		{"mutable sibling", "mutate(string(b),b)", "temporary byte string"},
		{"argument effects", "use(string(b),poke(b))", "temporary byte string"},
		{"bound effects", "pair(string(b),string(b[poke(b):]))", "temporary byte string"},
		{"defer", "defer read(string(b));b[0]=42", "temporary byte string"},
		{"defer loop", "for range 2{defer read(string(b))};b[0]=42", "temporary byte string"},
		{"worker", "go read(string(b));b[0]=42", "unsupported for this worker signature"},
		{"capture", "f:=func(x string){b[0]=2;read(x)};f(string(b))", "stored local closure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "reader/reader.go", `package reader
func Relay(s string)string{return s}
func Tail(s string)string{if len(s)>1{return s[1:]};return s}
`)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/reader"
func forward(s string)string{return reader.Relay(s)}
func read(s string){println(s)}
func poke(b []byte)int{if len(b)>0{b[0]=9};return 0}
func mutate(s string,b []byte){if len(b)>0{b[0]=88};println(s)}
func use(s string,n int){if n==0{println(s)}}
func pair(s,t string){if s==t{println(s)}}
func main(){b:=[]byte{1,2,3};%s}`, tc.body))
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(out, tc.want) || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestByteViewWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"unicode/utf8")
func worker(c chan int){
	b:=[]byte{0,0x61,0xc2,0xa2,0xff}
	n:=utf8.RuneCount(b)
	c<-n+bytes.IndexRune(b,utf8.RuneError)
}
func main(){
	c:=make(chan int)
	go worker(c)
	go worker(c)
	a:=<-c
	b:=<-c
	if a+b==16{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestByteComparison(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func test(b []byte,s string)bool{
	return string(b)==s&&s<=string(b)&&string(b)>=s&&!(s>string(b))&&!(string(b)<s)
}
func main(){
	var empty []byte
	if !test(empty,""){return}
	b:=[]byte{'o','k','o','k'}
	if !test(b,"okok")||string(b[:2])!=string(b[2:4:4]){return}
	b[2]='x'
	if string(b[:2])>=string(b[2:])||string(b)=="okok"{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
