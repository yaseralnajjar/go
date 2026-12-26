// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func find(s,t string)int{
 n:=len(t)
 for i:=range len(s){
  if i+1>=n && s[i+1-n:i+1]==t{return i+1-n}
 }
 return -1
}
func ends(s,t string)bool{
 return len(t)<=len(s)&&s[:len(t)]==t&&s[len(s)-len(t):]==t
}
func read(s,t []byte)int{
 n:=0
 for i:=range s{
  if i>=len(t){n+=int(s[i-len(t)])}
  l:=s[:i+1]
  r:=s[i:]
  if len(l)+len(r)!=len(s)+1{return -1}
 }
 return n
}
func main(){
 if find("0123","23")!=2||find("0123","0123")!=0||find("0","01")!=-1||find("","X")!=-1{return}
 if !ends("abab","ab")||!ends("","")||ends("1","12")||ends("abac","ab"){return}
 if read([]byte{1,2,3},[]byte{1})==3{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"reverse wrong base", "for i:=range len(a){_=b[len(a)-1-i]}"},
		{"reverse wrong length", "for i:=range len(a){_=a[len(b)-1-i]}"},
		{"reverse wrong key", "for i:=range len(b){_=a[len(a)-1-i:]}"},
		{"reverse off by one", "for i:=range len(a){_=a[len(a)-2-i]}"},
		{"reverse rebound", "for i:=range len(a){a=b;_=a[len(a)-1-i]}"},
		{"wrong source", "for i:=range len(a){if i>=len(b){_=c[i-len(b)]}}"},
		{"wrong window", "for i:=range len(a){if i>=len(b){_=a[i-len(c)]}}"},
		{"off by one", "for i:=range len(a){if i+1>=len(b){_=a[i-len(b):i]}}"},
		{"empty width", "for i:=range len(a){if i+1>=len(b){_=a[i+1-len(b)]}}"},
		{"wrong high", "for i:=range len(a){if i+1>=len(b){_=a[i+1-len(b):i]}}"},
		{"arbitrary high", "for i:=range len(a){if i>=len(b){_=a[i-len(b):i+2]}}"},
		{"changed key", "for i:=range len(a){i++;_=a[i+1:]}"},
		{"other arm", "for i:=range len(a){if i>=len(b){}else{_=a[i-len(b)]}}"},
		{"wider at use", "for i:=range len(a){if i>=len(b){b=c;_=a[i-len(b)]}}"},
		{"narrower base", "for i:=range len(a){a=c;_=a[:i+1]}"},
		{"false comparison", "if len(a)<=len(b){_=a[:len(b)]}"},
		{"or", "for i:=range len(a){if i>=len(b)||a[i-len(b)]==0{return}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n//go:noinline\nfunc f(a,b,c string){"+tc.body+"}\nfunc main(){f(\"abc\",\"X\",\"\")}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestGuardedInterval(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(s string, b []byte,lo,hi int)bool{
 if 0<=lo && lo<=hi && hi<=len(s) && len(s)==len(b) && hi<=len(b) {
  if len(s[lo:hi])!=hi-lo||len(b[lo:hi])!=hi-lo{return false}
 }
 if hi>=0 && hi<=len(s) && len(s[:hi])!=hi{return false}
 if lo<0||lo>len(b){return true}
 return len(b[lo:])==len(b)-lo
}
func main(){
 b:=[]byte{0,1,2,3}
 for i:=range 8{for j:=range 8{if !check("abcd",b,i-2,j-2){return}}}
 if check("abcd",b,-1<<63,1<<63-1)&&check("",nil,0,0){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestGuardedIntervalReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing lower", "if lo<=hi&&hi<=len(s){_=s[lo:hi]}"},
		{"missing order", "if lo>=0&&hi<=len(s){_=s[lo:hi]}"},
		{"missing upper", "if lo>=0&&lo<=hi{_=s[lo:hi]}"},
		{"wrong header", "if lo>=0&&lo<=hi&&hi<=len(t){_=s[lo:hi]}"},
		{"stale lower", "if lo>=0&&lo<=hi&&hi<=len(s){lo--;_=s[lo:hi]}"},
		{"stale upper", "if lo>=0&&lo<=hi&&hi<=len(s){hi++;_=s[lo:hi]}"},
		{"stale string", "if lo>=0&&lo<=hi&&hi<=len(s){s=t;_=s[lo:hi]}"},
		{"other arm", "if lo>=0&&lo<=hi&&hi<=len(s){}else{_=s[lo:hi]}"},
		{"index at end", "if 0<=hi&&hi<=len(s){_=s[hi]}"},
		{"negative prefix", "if hi<=len(s){_=s[:hi]}"},
		{"negative suffix", "if lo<=len(s){_=s[lo:]}"},
		{"alias", "p:=&lo;if lo>=0&&lo<=hi&&hi<=len(s){*p=-1;_=s[lo:hi]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc f(s,t string,lo,hi int){"+tc.body+"}\nfunc main(){f(\"abc\",\"\",1,2)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// The smaller operand does not establish a lower bound. Nor does a
// bound proved for one string authorize a slice of a shorter string.
func TestClampedWindowFault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cut(s string, k int) (n int) {
	defer func(){ if recover() != nil { n = -1 } }()
	end := min(len(s)/2, k)
	return len(s[:end])
}
func other(s, t string) (n int) {
	defer func(){ if recover() != nil { n = -1 } }()
	end := min(len(s)/2, 6)
	return len(t[:end])
}
func main() {
	println(cut("abcdefgh", 2), cut("abcdefgh", -1), other("abcdefgh", "a"))
}`)
	checkProfiles(t, dir, "2 -1 -1\n")
}
