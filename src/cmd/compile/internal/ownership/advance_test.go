// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestAdvance(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", `package scan
import "encoding/binary"
func Sum(b []byte)uint64{
 var total uint64
 for len(b)>=16{
  total+=binary.LittleEndian.Uint64(b[0:8:len(b)])
  total+=binary.LittleEndian.Uint64(b[8:16:len(b)])
  b=b[16:len(b):len(b)]
 }
 for ;len(b)>=4;b=b[4:]{
  if b[0]==0{continue}
  total+=uint64(binary.LittleEndian.Uint32(b[:4]))
 }
 if len(b)>=2{
  total+=uint64(binary.LittleEndian.Uint16(b[:2]))
  b=b[2:]
 }
 if len(b)>0{total+=uint64(b[0])}
 return total
}
func Tail(b []byte)int{
 if len(b)<8{return -1}
 b=b[8:]
 return cap(b)
}
func Trim(b []byte)int{
 if len(b)<8{return -1}
 b=b[8:len(b):len(b)]
 return cap(b)
}`)
	const main = `package main
import "example.org/check/scan"
func main(){
 a:=make([]byte,80)
 for i:=range a{a[i]=byte(i%19)}
 var sum uint64
 for n:=range 80{
  sum+=scan.Sum(a[:n])
  if n>=8{
   if scan.Tail(a[:n])!=72||scan.Trim(a[:n])!=n-8{return}
  }
 }
 if sum==4177961514067789982{println("ok")}
}`
	for _, storage := range []string{"a:=make([]byte,80)", "var a [80]byte"} {
		write(t, dir, "main.go", strings.Replace(main, "a:=make([]byte,80)", storage, 1))
		checkProfiles(t, dir, "ok\n")
	}
}

func TestAdvanceReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body string }{
		{"empty", "if len(b)>=4{};b=b[4:]"},
		{"negated", "if !(len(b)>=4){b=b[4:]}"},
		{"skipped", "if len(b)==0 || !(len(b)<4) {b=b[4:]}"},
		{"short circuit", "if len(b)==0 && len(b)>=4{};b=b[4:]"},
		{"negated loop", "for !(len(b)>=4){b=b[4:]}"},
		{"negated post", "for ;!(len(b)>=4);b=b[4:]{continue}"},
		{"unchecked", "b=b[1:]"},
		{"short", "if len(b)>=3{b=b[4:]}"},
		{"twice", "if len(b)>=4{b=b[4:];b=b[1:]}"},
		{"loop", "if len(b)>=4{for range 2{b=b[4:]}}"},
		{"post", "for ;len(b)>=4;b=b[4:]{if len(b)==5{b=b[4:];continue}}"},
		{"conditional", "if len(b)>=4{if b[0]==0{b=b[4:]};b=b[4:]}"},
		{"capacity", "if len(b)>=8{b=b[8:];inspect(b[:8])}"},
		{"stale", "if len(b)>=8{b=b[8:];_=b[7]}"},
		{"max", "if len(b)>=8{inspect(b[:len(b):8])}"},
		{"range", "for i:=range b{b=b[1:];_=b[i]}"},
		{"stored", "if len(b)>=2{p:=&b[1];b=b[1:];*p=3}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
func inspect(b []byte){if len(b)>0{b[0]++}}
//go:noinline
func bad(b []byte){`+tc.body+`}
func main(){bad(make([]byte,9))}
`)
			if out, err := build(t, dir); err != nil {
				t.Fatal(err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Errorf("expected rejection with %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestAdvanceDecoder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", `package scan
import "encoding/binary"
func Word(b []byte)uint64{return read(b)}
func read(b []byte)uint64{return binary.LittleEndian.Uint64(b)}
func Sum(b []byte)uint64{
 var sum uint64
 for len(b)>=8{
  sum+=Word(b[:8])
  b=b[8:]
 }
 return sum
}`)
	const header = `package main
import "example.org/check/scan"
func main(){
 b:=make([]byte,17)
 b[0]=9
 b[8]=7
`
	write(t, dir, "main.go", header+`if scan.Sum(b)==16&&scan.Word(b)==9{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	for _, arg := range []string{"b[:7]", "b[10:]", "b[:0:17]"} {
		write(t, dir, "main.go", header+"_ = scan.Word("+arg+")}")
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove required slice length") {
			t.Fatalf("%s: %v %s", arg, err, out)
		}
	}
}

// The post statement runs on fallthrough and on every continue.
// A worker must make progress even when it skips all the payloads.
func TestAdvanceWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func scan(b []byte)int{
 sum:=0
 for ;len(b)>=4;b=b[4:]{
  if b[0]==0{continue}
  sum+=int(b[3])
 }
 return sum+len(b)
}
func worker(ch chan int){
 s:=make([]byte,19)
 s[8]=1
 s[11]=39
 ch<-scan(s)
}
func main(){
 ch:=make(chan int)
 go worker(ch)
 if <-ch==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A cut at the end of the body is also a progress argument for
// workers, including when the code lives in a separate package.
func TestWorkerAdvance(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", `package scan
//go:noinline
func Sum(b []byte)int{
	n:=0
	for len(b)>=32{
		n+=int(b[31])
		b=b[32:len(b):len(b)]
	}
	for len(b)>0{
		n+=int(b[0])
		b=b[1:]
	}
	return n
}
//go:noinline
func Count(s string)int{
	n:=0
	for len(s)>1{
		if s[0]==0{break}
		n++
		s=s[2:]
	}
	return n
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/scan"
func worker(out chan<- int){
	s:=make([]byte,129)
	for i:=range s{s[i]=1}
	n:=0
	for i:=range 130{
		if scan.Sum(s[:i])!=i/32+i%32{out<-0;return}
		n++
	}
	out<-n+scan.Count("abcde")
}
func main(){out:=make(chan int);go worker(out);if <-out==132{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestWorkerAdvancePoll(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"continue", "for len(b)>0{if b[0]==0{continue};b=b[1:]}"},
		{"labeled", "outer:for len(b)>0{for range 1{if b[0]==0{continue outer}};b=b[1:]}"},
		{"case", "for len(b)>0{switch b[0]{case 0:continue};b=b[1:]}"},
		{"conditional", "for len(b)>0{if b[0]!=0{b=b[1:]}}"},
		{"other", "for len(b)>0{if len(s)==0{return};s=s[1:]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func scan(b,s []byte){`+tc.body+`}
func worker(out chan<- int){b:=make([]byte,4);s:=make([]byte,4);scan(b,s);out<-1}
func main(){out:=make(chan int);go worker(out);<-out}`)
			checkPolledHelper(t, dir)
		})
	}
}

func TestAdvanceConditions(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negation", "if !(len(b)<4){b=b[4:]}"},
		{"disjunction", "if !ready || len(b)<4{return len(b)};b=b[4:]"},
		{"conjunction", "if ready && !(len(b)<4){b=b[4:]}"},
		{"fallback", "if !ready || !(len(b)>=4){return len(b)}else{b=b[4:]}"},
		{"nested", "if !(!ready || !(len(b)>=4)){b=b[4:]}"},
		{"loop", "for ;!(len(b)<4);b=b[4:]{if ready{continue}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func scan(b []byte,ready bool)int{`+tc.body+`;return len(b)}
func main(){short:=make([]byte,3);full:=make([]byte,5);println(scan(short,true),scan(full,true))}`)
			checkProfiles(t, dir, "3 1\n")
		})
	}
}

// A header's minimum length must come from the operand actually
// tested, even for a switch or when two headers advance together.
func TestAdvanceHeaders(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"independent", "if !(len(s)<3 || len(b)<2){s=s[3:];b=b[2:]}"},
		{"switch", "switch {case len(s)<3, len(b)<2:return -1;default:s=s[3:];b=b[2:]}"},
		{"both loops", "for !(len(s)<3){s=s[3:]};for !(len(b)<2){b=b[2:]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func scan(s string,b []byte)int{`+tc.body+`;return 10*len(s)+len(b)}
func main(){b:=make([]byte,3);println(scan("abcd",b))}`)
			checkProfiles(t, dir, "11\n")
		})
	}
}

func TestAdvanceHeaderReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty string guard", "if len(s)>0{};s=s[1:]"},
		{"negated string guard", "if !(len(s)>0){s=s[1:]}"},
		{"other header", "if len(s)>0 {b=b[1:]}"},
		{"other length", "if len(b)>0 {s=s[1:]}"},
		{"short circuit", "if len(b)>0 || len(s)>0 {s=s[1:]}"},
		{"switch", "switch {case len(s)>0,len(b)>0:s=s[1:]}"},
		{"two steps", "if !(len(b)<2){b=b[2:];b=b[1:]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func scan(s string,b []byte)int{`+tc.body+`;return len(s)+len(b)}
func main(){b:=make([]byte,3);println(scan("abcd",b))}`)
			rejectProfilesWith(t, dir, "cannot prove remaining length for slice advance")
		})
	}
}

// A step may come from an arbitrary function. Its bounds must still
// hold for the remaining input every time the loop consumes a prefix.
func TestGuardedAdvance(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", `package scan
func step(b byte) int { return int(b)-1 }
func Count(p []byte) int {
	n := 0
	for len(p) > 0 {
		width := step(p[0])
		if width <= 0 || len(p) < width { return -1 }
		p = p[width:]
		n++
	}
	return n
}
func Remaining(p []byte, n int, first bool) int {
	if first {
		if n < 0 || n > len(p) { return -1 }
	} else if !(len(p) >= n && 0 <= n) { return -1 }
	p = p[n:]
	return len(p)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/scan"
func main() {
	p := []byte{3,0,2}
	println(scan.Count(p),scan.Count(p[:1]),scan.Count(p[1:]))
	println(scan.Remaining(p,0,true),scan.Remaining(p,3,false),
		scan.Remaining(p,-1,false),scan.Remaining(p,4,true))
}`)
	checkProfiles(t, dir, "2 -1 -1\n3 0 -1 -1\n")
}

func TestRejectGuardedAdvance(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "if n<=len(p){p=p[n:]}"},
		{"capacity", "if n>=0 && n<=cap(p){p=p[n:]}"},
		{"wrong header", "if n>=0 && n<=len(q){p=p[n:]}"},
		{"changed step", "if n>=0 && n<=len(p){n++;p=p[n:]}"},
		{"one past end", "if n>=0 && n<=len(p){p=p[n+1:]}"},
		{"changed before increment", "if n>=0 && n<len(p){n=len(p);p=p[n+1:]}"},
		{"spare capacity", "if n>=0 && n<len(p){p=p[n+1:cap(p):cap(p)]}"},
		{"wrap", "k:=int8(n);if k>=0 && int(k)<len(p){p=p[k+1:]}"},
		{"changed length", "if n>0 && n<=len(p) && len(p)>0{p=p[1:];p=p[n:]}"},
		{"backedge", "if n>0 && n<=len(p){for range 2{p=p[n:]}}"},
		{"missing edge", "if n<0 || n>len(p) && len(q)>0{return 0};p=p[n:]"},
		{"narrowing", "if n>=0 && int8(n)<=int8(len(p)){p=p[n:]}"},
		{"post", "for ;len(p)>0;p=p[n:]{if len(q)>0{continue};if n<=0 || n>len(p){break}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func rest(p,q []byte,n int)int{`+tc.body+`;return len(p)}
func main(){p:=make([]byte,2,8);q:=make([]byte,8);println(rest(p,q,3))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A switch chooses the width, a guard limits it to the remaining
// input, and the decoder can return from the middle of the digit loop.
func TestAdvanceEscapes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strconv"
func show(s string){
 r,m,rest,e:=strconv.UnquoteChar(s,'"')
 println(r,m,rest,e==nil)
}
func main(){
 show("\\u0041go")
 show("\\xfF+")
 show("\\U0001F642...")
 show("\\400")
 show("\\7")
 show("Zed")
 show("Äbc")
}
`)
	checkProfiles(t, dir, "65 true go true\n255 false + true\n128578 true ... true\n0 false  false\n0 false  false\n90 false ed true\n196 true bc true\n")
}
