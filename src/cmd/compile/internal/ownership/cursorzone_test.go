// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path"
	"strings"
	"testing"
)

// Enumerate every path through length eight over the three byte
// classes distinguished by Clean. Include longer paths with arbitrary
// bytes and compare the result with the host standard library.
func TestCursorPaths(t *testing.T) {
	dir := setup(t)
	var src, want strings.Builder
	src.WriteString(`package main
import "path"
func clean(s string){
 x:=path.Clean(s)
 y:=path.Clean(x)
 if x!=y{println("unstable")}
 println(x)
}
func main(){
 limit:=1
 for size:=0;size<=8;size++{
  for code:=0;code<limit;code++{
   b:=make([]byte,8)
   n:=code
   for j:=range b{
    if n%3==0{b[j]='/'}else if n%3==1{b[j]='.'}else{b[j]='x'}
    n/=3
   }
   s:=string(b[:size])
   clean(s)
  }
  limit*=3
 }
`)
	limit := 1
	for size := 0; size <= 8; size++ {
		for code := range limit {
			b := make([]byte, size)
			n := code
			for j := range b {
				b[j] = "/.x"[n%3]
				n /= 3
			}
			fmt.Fprintln(&want, path.Clean(string(b)))
		}
		limit *= 3
	}
	for _, s := range []string{"../../a/../b/../../x", "/v1/a/./b/../../c//", "雪/..//δ/\x00/\xff/../", "//./\xff..///.x/", strings.Repeat("x/", 128) + strings.Repeat("../", 129)} {
		fmt.Fprintf(&src, "clean(%q)\n", s)
		fmt.Fprintln(&want, path.Clean(s))
	}
	src.WriteString("}\n")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, want.String())
}

func TestCursorLookahead(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func scan(s string)int{
 count:=0
 for i:=0;i<len(s);{
  if s[i]=='x' && (i+1==len(s)||s[i+1]=='/') {i++;continue}
  if s[i]=='x' && s[i+1]=='x' && (i+2==len(s)||s[i+2]=='/') {count++;i+=2;continue}
  i++
 }
 return count
}
func main(){println(scan("xx/x/xx/a/xxx"),scan("x"),scan("xxx/xx"),scan(""))}
`)
	checkProfiles(t, dir, "3 0 2 0\n")
}

// Invalidating a remembered predicate must expose the possible
// bounds failure. None of these programs should run.
func TestCursorPartitionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"header", `if len(s)>0 && s[0]=='x'{s="z";if s[0]!='x'{println(s[len(s)])}}`},
		{"position", `if len(s)>1{i:=0;if s[i]=='x'{i++;if s[i]!='x'{println(s[len(s)])}}}`},
		{"step", `if len(s)>2{i:=0;if s[i+2]=='z'{i++;if s[i]!='z'{println(s[len(s)])}}}`},
		{"tuple", `if len(s)>1{i,j:=0,1;if s[i]=='x'{i,j=j,i;if s[i]!='x'{println(s[len(s)])}}}`},
		{"mutable bytes", `b:=[]byte(s);if len(b)>0&&b[0]=='x'{b[0]='z';if b[0]!='x'{println(b[len(b)])}}`},
		{"slice reset", `b:=make([]byte,len(s));if b!=nil{b=nil;if b==nil{println(b[0])}}`},
		{"advance", `for i:=0;i<len(s);i+=2{println(s[i+1])}`},
		{"lookahead", `for i:=0;i<len(s);i++{if i+1==len(s){return};println(s[i+2])}`},
		{"overflow", `n:=int(^uint(0)>>1);if len(s)>1{n--;if n+2<len(s){println(s[n+2])}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc work(s string){"+tc.body+"}\nfunc main(){work(\"xyzzx\")}\n")
			rejectProfiles(t, dir)
		})
	}
}

// The boolean records what the comparison established at the
// assignment, even after the operands change.
func TestCursorSavedComparison(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func span(s string,n int)int{
 neg:=n<0
 long:=n>len(s)
 if !neg&&!long{return len(s[:n])}
 return -1
}
func scan(s string)int{
 n:=0
 for {
  more:=n<len(s)
  if !more{return n}
  if s[n]==0{return n}
  n++
 }
}
func main(){
 println(span("ab",-1),span("ab",0),span("ab",2),span("ab",3))
 println(scan("ab"),scan("ab\x00d"),scan(""))
}`)
	checkProfiles(t, dir, "-1 0 2 -1\n2 2 0\n")
}

func TestCursorSavedComparisonReject(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"index", "n=len(s)"},
		{"header", "s=s[:0]"},
		{"truth", "ok=true"},
		{"tuple", "n,ok=len(s),true"},
		{"join", "if n==1{n=len(s)}"},
		{"loop", "for n<len(s){n++}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func read(s string,n int)byte{
 if n<0{return 0}
 ok:=n<len(s)
 `+tc.change+`
 if ok{return s[n]}
 return 0
}
func main(){println(read("ab",1),read("ab",2))}`)
			rejectProfiles(t, dir)
		})
	}
}
