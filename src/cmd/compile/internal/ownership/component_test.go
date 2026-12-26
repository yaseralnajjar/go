// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLengthComponent(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"last", "return 42,len(p)"},
		{"bare", "r=42;n=len(p);return"},
		{"guard", "if len(p)<2{return 42,0};return 42,2"},
		{"read", "if len(p)<2{return 42,0};b:=p[1];return int(b),2"},
		{"forward", "return helper(p)"},
		{"tuple", "r,n=helper(p);return"},
		{"copy", "_,k:=helper(p);j:=k;return 42,j"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func helper(p []byte)(int,int){return 42,len(p)}
func Size(p []byte)(r,n int){`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func take(p []byte)int{_,n:=leaf.Size(p);return len(p[:n])}
func main(){p:=make([]byte,2);if take(p)==2 && take(p[:0])==0 {println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectLengthComponent(t *testing.T) {
	for _, tc := range []struct{ name, body, use string }{
		{"sibling", "return 42,len(p)", "a"},
		{"negative", "return 42,len(p)-1", "b"},
		{"partial", "if len(p)>1{return 42,1};return 42,2", "b"},
		{"bypass", "if len(p)>1{r=int(p[1])};return r,2", "b"},
		{"replaced", "r,n=helper(p);n=42;return", "b"},
		{"swapped", "n,r=helper(p);return", "b"},
		{"branch", "r,n=helper(p);if len(p)==0{n=r};return", "b"},
		{"defer", "defer func(){n=42}();return 42,len(p)", "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func helper(p []byte)(int,int){return 42,len(p)}
func size(p []byte)(r,n int){`+tc.body+`}
func take(p []byte)int{a,b:=size(p);return a+b+len(p[:`+tc.use+`])}
func main(){p:=make([]byte,0);println(take(p))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestRuneWidths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf8"
func width(p []byte)int{_,n:=utf8.DecodeRune(p);return len(p[:n])}
func widthString(s string)int{_,n:=utf8.DecodeRuneInString(s);return len(s[:n])}
func check(s string,n int)bool{
 p:=make([]byte,len(s));copy(p,s)
 return width(p)==n && widthString(s)==n
}
func main(){if check("",0)&&check("a",1)&&check("π!",2)&&check("水",3)&&check("🌊.",4)&&check("\xff",1)&&check("\xe2\x82",1){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStrictLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Match(p []byte)int{match:=-1;for i,b:=range p{if b=='x'{match=i}};return match}
func Last(p []byte)int{return len(p)-1}
func Value(p []byte)(bool,int){n:=Match(p);return n>=0,n}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func valid(p []byte)bool{
 _,n:=leaf.Value(p)
 if n<0{return leaf.Last(p)<0}
 j:=n
 if p[j]!='x'||len(p[:j+1])!=4{return false}
 k:=leaf.Last(p)
 if k<0{return false}
 return p[k]=='z'&&len(p[j+1:])==1
}
func main(){p:=[]byte("xπxz");if valid(p)&&valid(p[:0]){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectStrictLength(t *testing.T) {
	for _, tc := range []struct{ name, body, use string }{
		{"endpoint", "return len(p)", "if n>=0{return int(p[n])}"},
		{"past", "return len(p)", "if n>=0{return len(p[:n+1])}"},
		{"sentinel", "return len(p)-1", "return int(p[n])"},
		{"loop exit", "k:=0;for i:=range p{k=i};return k", "return int(p[n])"},
		{"wrong header", "return len(q)-1", "if n>=0{return int(p[n])}"},
		{"partial", "if len(p)>1{return len(p)-1};return len(p)", "if n>=0{return int(p[n])}"},
		{"replaced", "return len(p)-1", "if n>=0{n=len(p);return int(p[n])}"},
		{"two past", "return len(p)-1", "if n>=0{return len(p[n+2:])}"},
		{"skipped", "if len(q)==0 || p[0]==1{return 1};return 0", "return len(p[:n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func index(p,q []byte)int{`+tc.body+`}
func take(p,q []byte)int{n:=index(p,q);`+tc.use+`;return 0}
func main(){p:=make([]byte,0);q:=make([]byte,3);println(take(p,q))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStaleLengthComponent(t *testing.T) {
	const decl = "//go:noinline\nfunc Find(p []byte)(int,int){return "
	for _, tc := range []struct{ name, before, after, use string }{
		{"position", "42,len(p)", "len(p),42", "len(p[:n])==2"},
		{"upper", "42,len(p)-1", "42,len(p)", "n>=0&&p[n]==0"},
		{"lower", "42,len(p)", "42,len(p)-1", "len(p[:n])==2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStaleEffect(t, decl+tc.before+"}", decl+tc.after+"}",
				"p:=make([]byte,2);_,n:=leaf.Find(p);if "+tc.use, "runtime.panicBounds")
		})
	}
}
