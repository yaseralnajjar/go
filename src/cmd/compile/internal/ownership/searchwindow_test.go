// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func TestNetworkSources(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "net")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated network package: %v %s", err, out)
	}
}

// Compare every prefix of each input against the ordinary net package.
// Include arbitrary bytes and delimiters on either side of word boundaries.
func TestNetworkEndpoints(t *testing.T) {
	dir := setup(t)
	var src, want strings.Builder
	src.WriteString(`package main
import "net"
//go:noinline
func split(s string) {
 h,p,e:=net.SplitHostPort(s)
 println(len(h),len(p),e==nil)
 if e==nil {a:=net.JoinHostPort(h,p);println(a)}
}
func prefixes(s string) {
 split("")
 for j:=range len(s){split(s[:j+1])}
}
func main(){
`)
	inputs := []string{"localhost:8080", "::1:80", ":", "[]:x", "[::1%lo0]:443", "[[a]:b", "[]]:", "a]:x", "[a]:x:y", "[a]b:", "[a]:[", "[a]:]", "[a:b", "\xff\x00:\xff", "host:服务"}
	for i := range 18 {
		inputs = append(inputs, "["+strings.Repeat("x", i)+"]:80")
	}
	for _, input := range inputs {
		fmt.Fprintf(&src, "prefixes(%q)\n", input)
		for n := 0; n <= len(input); n++ {
			host, port, err := net.SplitHostPort(input[:n])
			fmt.Fprintln(&want, len(host), len(port), err == nil)
			if err == nil {
				fmt.Fprintln(&want, net.JoinHostPort(host, port))
			}
		}
	}
	src.WriteString("}")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, want.String())
}

func TestSearchPosition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/find.go", `package leaf
func Find(s string,c uint8) int {
 size:=len(s)
 for ;len(s)>0;s=s[1:] {
    if s[0]==c {return size-len(s)}
 }
 return -1
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(s string) int {
 i:=leaf.Find(s,'!')
 if i<0 || s[0]!='@' {return -1}
 if i+1==len(s){return 0}
 return len(s[1:i])+int(s[i+1])
}
func main(){println(read(""),read("!a"),read("@!"),read("@xyz!A"))}`)
	checkProfiles(t, dir, "-1 -1 0 68\n")
}

func TestSearchPositionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"absent", `i:=strings.IndexByte(s,':');return int(s[i])`},
		{"empty", `i:=strings.IndexByte(s,':');if i<0{return int(s[0])};return 0`},
		{"first byte", `i:=strings.IndexByte(s,':');if i>=0 && s[0]==':'{return len(s[1:i])};return 0`},
		{"last byte", `i:=strings.IndexByte(s,':');if i<0{return 0};return int(s[i+1])`},
		{"other input", `i:=strings.IndexByte(s,':');if i<0 || i+1==len(t){return 0};return int(s[i+1])`},
		{"stale position", `i:=strings.IndexByte(s,':');if i<0 || i+1==len(s){return 0};i=len(s)-1;return int(s[i+1])`},
		{"stale header", `i:=strings.IndexByte(s,':');if i<0{return 0};s=t;return int(s[0])`},
		{"loop generation", `i:=-1;for j:=range len(s){u:=s[j:];if i>=0{return int(u[i])};i=strings.IndexByte(u,':')};return 0`},
		{"case fallthrough", `i:=strings.IndexByte(s,':');if i<0{return 0};switch i+1{case len(s):fallthrough;default:return int(s[i+1])}`},
		{"mutable needle", `i:=changed(s,':');if i>=0 && s[0]=='x'{return len(s[1:i])};return 0`},
		{"different exits", `i:=mixed(s,':');if i>=0 && s[0]=='x'{return len(s[1:i])};return 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "strings"
func changed(s string,c byte)int{c='x';return strings.IndexByte(s,c)}
func mixed(s string,c byte)int{if len(s)==1{return 0};return strings.IndexByte(s,c)}
//go:noinline
func read(s,t string)int{`+tc.body+`}
func main(){println(read("x:", ""))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestClosedFunctionTuple(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 f:=func(s string)(string,string){return s,s}
 a,b:=f("ok")
 c,d:=f("again")
 println(a,b,c,d)
}`)
	checkProfiles(t, dir, "ok ok again again\n")
}

func TestClosedFunctionReject(t *testing.T) {
	for _, body := range []string{
		`g:=f;_,_=g("a")`,
		`defer f("x")`,
		`go f("x")`,
		`_=func(){_,_=f("x")}`,
	} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
func main(){f:=func(s string)(string,string){return s,s};`+body+`}`)
		rejectProfiles(t, dir)
	}
}
func TestNetworkErrorProjection(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "net"
func main(){_,_,err:=net.SplitHostPort("bad");if err!=nil{println(err.Error())}}`)
	rejectProfiles(t, dir)
}
