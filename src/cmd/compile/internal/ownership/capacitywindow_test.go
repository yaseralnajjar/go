// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const windowLeaf = `package leaf
func Sum(p []byte)int{
	n:=0
	for _,b:=range p{n+=int(b)}
	return n
}
func Space(p []byte)int{return cap(p)}
`

func TestCapacityWindows(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"blocks", `n:=0;for len(p)>=4{n+=leaf.Sum(p[:4]);p=p[4:]};return n+leaf.Sum(p)`, "15"},
		{"suffix", `if len(p)>1{return leaf.Sum(p[1:])};return 0`, "14"},
		{"branch", `if len(p)<3{return 0};return leaf.Sum(p[1:3])`, "5"},
		{"clamped", `return leaf.Space(p[:len(p):len(p)])`, "5"},
		{"clipped tail", `if len(p)>=4{return leaf.Space(p[2:4:len(p)])};return -1`, "3"},
		{"join", `if len(p)<5{return 0};if len(p)==5{p=p[1:]}else{p=p[2:]};return leaf.Sum(p[:3])`, "9"},
		{"loop", `n:=0;for len(p)>=3{p=p[1:];n+=leaf.Sum(p[:2])};return n`, "21"},
		{"step", `if len(p)>=5{p=p[1:];return leaf.Sum(p[:4])};return 0`, "14"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", windowLeaf)
			write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Read(p []byte)int{`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/mid"
func read(s string)int{b:=[]byte(s);return mid.Read(b)}
func main(){println(read("\x01\x02\x03\x04\x05"))}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestCapacityWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"suffix", `if len(p)>1{return leaf.Space(p[1:])};return 0`},
		{"prefix", `if len(p)>1{return leaf.Space(p[:1])};return 0`},
		{"offset", `if len(p)>1{p=p[1:]};return leaf.Space(p)`},
		{"clipped elsewhere", `n:=leaf.Space(p[:len(p):len(p)]);return n+cap(p)`},
		{"result", `if cap(p)>=6{return leaf.Sum(p[:6])};return 0`},
		{"unguarded", `return leaf.Sum(p[:4])`},
		{"stale", `if len(p)>=4{p=p[1:];return leaf.Sum(p[:4])};return 0`},
		{"short join", `if len(p)<5{return 0};if len(p)==5{p=p[2:]}else{p=p[1:]};return leaf.Sum(p[:4])`},
		{"branch advance", `if len(p)<3{return 0};if p[0]==0{p=p[1:]};return leaf.Sum(p[:3])`},
		{"short loop", `n:=0;for len(p)>0{n+=leaf.Sum(p[:4]);p=p[1:]};return n`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", windowLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(p []byte)int{`+tc.body+`}
func check(s string)int{p:=[]byte(s);return read(p)}
func main(){println(check("abcde"))}`)
			rejectProfiles(t, dir)
		})
	}
}
