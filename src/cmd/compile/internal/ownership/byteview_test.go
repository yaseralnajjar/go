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
		{"local cursor escapes", "println(reader.Last(string(b)))", "may retain borrowed bytes"},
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
func Last(s string)string{x:=s;for len(x)>1{x=x[1:]};return x}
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

func TestByteSwitch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func tag(p []byte)int{
 switch string(p) {
 case "": return 0
 case "x","y": p[0]='z';return 1
 case "abc":return 2
 case "a\xffb":return 3
 default:return 4
 }
}
func window(p []byte)int{
 if len(p)<3{return -1}
 switch string(p[1:3]){
 case "bc":return 2
 }
 return 0
}
func snapshot(p []byte)bool{
 s:=string(p)
 if len(p)>0{p[0]='x'}
 switch s{
 case "abc":
  switch "abc"{case s:return true}
 }
 return false
}
func main(){
 p:=make([]byte,3);copy(p,"abc")
 if tag(p)!=2||tag(p[:0])!=0||window(p)!=2||!snapshot(p){return}
 if tag(p[:1])!=1||p[0]!='z'{return}
 copy(p,"a\xffb")
 if tag(p)==3{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestByteSwitchReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func mutate(p []byte)string{if len(p)>0{p[0]='y'};return "x"}
func match(p []byte)bool{switch string(p){case mutate(p):return true};return false}
func main(){p:=make([]byte,1);p[0]='x';println(match(p))}`)
	rejectProfiles(t, dir)
}

func TestSwitchLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func code(s string)byte{
 switch s {case "π","word":return s[1];case "X":return s[0]}
 return 0
}
func main(){if code("π")==0x80&&code("word")=='o'&&code("X")=='X'&&code("")==0{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSwitchLengthReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"fallthrough", `switch string(p){case "":fallthrough;case "abc":return p[2]}`},
		{"shorter", `switch string(p){case "abc","a":return p[2]}`},
		{"default", `switch string(p){case "abc":return p[2];default:return p[0]}`},
		{"after", `switch string(p){case "abc":return p[2]};return p[1]`},
		{"replacement", `switch string(p){case "abc":p=p[:0];return p[0]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc code(p []byte)byte{"+tc.body+";return 0}\nfunc main(){p:=make([]byte,0);println(code(p))}")
			rejectProfiles(t, dir)
		})
	}
}
