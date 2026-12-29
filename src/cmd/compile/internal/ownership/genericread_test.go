// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const genericReader = `package main
func load[T string|[]byte](s T)uint64{
    return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 | uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
}
`

func TestGenericRead(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", genericReader+`
func change(b []byte)uint64{
    if len(b)>0{b[0]=1}
    return 0
}
func scan(s string,b []byte)bool{
    if len(s)<9 || len(b)<8{return false}
    return load(s[1:])==0x0807060504030201 && load(b)+change(b)==0x0102030405060708 && b[0]==1
}
func main(){
    b:=[]byte{8,7,6,5,4,3,2,1}
    if !scan("short",b)&&scan("x\x01\x02\x03\x04\x05\x06\x07\x08",b){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestGenericReadReject(t *testing.T) {
	const scan = `
func check(s string)bool{return len(s)>=8 && load(s)!=0}
func main(){if check("abcdefgh"){println("ok")}}
`
	for _, tc := range []struct{ name, from, to string }{
		{"short input", ">=8", ">=7"},
		{"suffix", "load(s)", "load(s[1:])"},
		{"other call", "load(s)!=0", "load(s)!=0||load(s)!=1"},
		{"wrong source", "load(s)", "load(\"x\")"},
		{"unguarded", "len(s)>=8 && ", ""},
		{"different offset", "s[7]", "s[8]"},
		{"missing byte", "s[6]", "s[5]"},
		{"wrong shift", "<<56", "<<48"},
		{"impure", "return uint64", "println(\"extra\");return uint64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := strings.Replace(genericReader+scan, tc.from, tc.to, 1)
			if source == genericReader+scan {
				t.Fatal("unchanged source")
			}
			write(t, dir, "main.go", source)
			rejectTable(t, dir)
		})
	}
}

func TestStringCursorReject(t *testing.T) {
	for _, body := range []string{
		`if s!="x"{s=s[1:]}`,
		`if s==""{s=s[1:]}`,
		`if s=="ab"{s=s[3:]}`,
		`if ""!=s{s=s[1:];s=s[1:]}`,
		`n:=len(s);n=1;if n>0{s=s[1:]}`,
		`n:=len(s);if n>0{s=s[1:]};if n>0{s=s[1:]}`,
		`n:=len(s);for range 2{if n>0{s=s[1:]}}`,
		"s=s[1:]",
		"if s=s[1:];len(s)>0{_=s[0]}",
		"if len(s)>0{if s=\"\";true{_=s[0]}}",
		"if len(s)>0{s=s[1:];if s=\"\";true{_=s[0]}}",
		"if len(s)>0{s=s[1:];_=s[0]}",
		"if len(s)>0{s=\"\";_=s[0]}",
		"if len(s)>0{s,s=\"\",\"\";_=s[0]}",
		"if len(s)>0{for range 2{s=s[1:]}}",
		"for ;len(s)>0;s=s[1:]{s=s[1:];continue}",
		"if len(s)>0{if s[0]==1{s=s[1:]};_=s[0]}",
		"if len(s)>0{for len(s)>0{s=s[1:]};_=s[0]}",
		"for i:=range s{s=s[1:];_=s[i]}",
		"if len(s)>0{n:=len(s);s=s[n:];_=s[0]}",
		"if len(s)>0{n:=len(s);s=s[n:];s=s[n:]}",
		"n:=len(s);if len(s)>0{s=s[1:];s=s[n:len(s)]}",
		"n:=len(s);n++;s=s[n:]",
		"if len(s)>0{n:=int(s[0]);if n<=len(s){n--;s=s[n:]}}",
	} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n//go:noinline\nfunc scan(s string){"+body+"}\nfunc main(){scan(\"abcdefgh\")}")
			rejectTable(t, dir)
		})
	}
}
