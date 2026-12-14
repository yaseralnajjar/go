// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const stringViews = `package leaf
func Tail(s string) string {
 if len(s)>0{return s[1:]}
 return s
}
func Short(s string)string{return s[:0]}
func Strip(s,t string)string{
 if len(t)<=len(s)&&s[:len(t)]==t{return s[len(t):]}
 return s
}
`

func TestStringViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringViews)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "strings"
)
func tail(s string) string{
 if len(s)>=2{return s[2:]}
 return s
}
func main(){
 x:="λ"
 prefix:=x+x
 s:=prefix+"π"+prefix
 left:=strings.TrimPrefix(s,prefix)
 right:=strings.TrimSuffix(left,prefix)
 if right!="π"||strings.TrimPrefix(s,"x")!=s||strings.TrimSuffix(s,"")!=s{return}
 if leaf.Strip(s,prefix)!=left||leaf.Strip(s,s)!=""||leaf.Tail("")!=""{return}
 for range 3{
  v:=tail(left)
  w:=leaf.Tail(v)
  if v!="λλ"||len(w)!=3||leaf.Short(w)!=""{return}
 }
 if strings.Index(left,"π")==0&&strings.LastIndex(s,prefix)==6{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestStringViewReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"escape", `func main(){x:="hi";var dst string;{s:=x+x;dst=leaf.Tail(s)};println(dst)}`},
		{"return", `func f(x string)string{s:=x+x;y:=leaf.Tail(s);return y};func main(){println(f("hi"))}`},
		{"capture", `func main(){x:="hi";s:=x+x;y:=leaf.Tail(s);f:=func(){println(y)};f()}`},
		{"replace", `func main(){x:="hi";s:=x+x;y:=leaf.Tail(s);y=x;println(y)}`},
		{"length", `func main(){b:=make([]byte,8);s:=string(b);v:=leaf.Short(s);if v[0]==0{println("wrong")}}`},
		{"other parameter", `func f(x,y string)string{if len(x)>1{return x[1:]};return y};func main(){x:="a";s:=x+x;v:=f("",s);println(leaf.Tail(v))}`},
		{"defer", `func main(){x:="hi";s:=x+x;defer leaf.Tail(s)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", stringViews)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flag := range []string{"-gcflags=all=-N -l", "-gcflags=all=-l"} {
				if out, err := build(t, dir, "-ownership", flag); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%s: want rejection: %v %s", flag, err, out)
				}
			}
		})
	}
}
