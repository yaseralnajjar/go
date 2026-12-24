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
		{"copy", `q:=p;r:=q;return leaf.Sum(r)`, "15"},
		{"project copy", `q:=p;if len(q)<2{return 0};r:=q[1:];return leaf.Sum(r)`, "14"},
		{"partition", `n:=len(p); k:=n/2; return leaf.Sum(p[:k])+leaf.Sum(p[k:])`, "15"},
		{"blocks", `n:=0;for len(p)>=4{n+=leaf.Sum(p[:4]);p=p[4:]};return n+leaf.Sum(p)`, "15"},
		{"suffix", `if len(p)>1{return leaf.Sum(p[1:])};return 0`, "14"},
		{"trim", `if len(p)>=3{return leaf.Sum(p[1:len(p)-2])};return 0`, "5"},
		{"relative", `if len(p)>=4{return leaf.Sum(p[len(p)-4:len(p)-1])};return 0`, "9"},
		{"branch", `if len(p)<3{return 0};return leaf.Sum(p[1:3])`, "5"},
		{"clamped", `return leaf.Space(p[:len(p):len(p)])`, "5"},
		{"clipped tail", `if len(p)>=4{return leaf.Space(p[2:4:len(p)])};return -1`, "3"},
		{"join", `if len(p)<5{return 0};if len(p)==5{p=p[1:]}else{p=p[2:]};return leaf.Sum(p[:3])`, "9"},
		{"loop", `n:=0;for len(p)>=3{p=p[1:];n+=leaf.Sum(p[:2])};return n`, "21"},
		{"regrow", `if len(p)<3{return 0};p=p[:1];p=p[:2];return leaf.Sum(p)`, "3"},
		{"keep", `if len(p)<3{return 0};p=p[:3];p=p[1:];return leaf.Sum(p)`, "5"},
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
		{"partition space", `n:=len(p); k:=n/2; return leaf.Space(p[:k])+leaf.Sum(p[k:])`},
		{"tail space", `if len(p)>=3{return leaf.Space(p[1:len(p)-2])};return 0`},
		{"clipped elsewhere", `n:=leaf.Space(p[:len(p):len(p)]);return n+cap(p)`},
		{"result", `if cap(p)>=6{return leaf.Sum(p[:6])};return 0`},
		{"unguarded", `return leaf.Sum(p[:4])`},
		{"stale", `if len(p)>=4{p=p[1:];return leaf.Sum(p[:4])};return 0`},
		{"short join", `if len(p)<5{return 0};if len(p)==5{p=p[2:]}else{p=p[1:]};return leaf.Sum(p[:4])`},
		{"branch advance", `if len(p)<3{return 0};if p[0]==0{p=p[1:]};return leaf.Sum(p[:3])`},
		{"clipped regrow", `if len(p)<3{return 0};p=p[:1];p=p[:len(p):len(p)];p=p[:2];return leaf.Sum(p)`},
		{"copy capacity", `q:=p;r:=q;return cap(r)+leaf.Sum(r)`},
		{"copy forward", `q:=p;r:=q;return leaf.Space(r)`},
		{"copy extend", `q:=p;r:=q;return leaf.Sum(r[:6])`},
		{"copy backedge", `q:=p;for len(q)>0{if len(q)==1{return cap(q)+leaf.Sum(q)};q=q[1:]};return 0`},
		{"prefix space", `if len(p)<3{return 0};p=p[:3];return leaf.Space(p)`},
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

const snapshotWindows = `package leaf
func Tail(p []byte) string {
	if len(p)>=3 { return string(p[len(p)-3:]) }
	return ""
}
func Middle(p []byte) string {
	if len(p)>=2 { return string(p[1:len(p)-1]) }
	return ""
}
func LastPair(p []byte) string {
	if len(p)>=2 { q:=p[len(p)-2:]; return string(q) }
	return ""
}
func Prefix(p []byte) string {
	if len(p)>=2 { return string(p[:2]) }
	return ""
}`

func TestCapacityWindowSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", snapshotWindows)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(s string)bool{
	b:=[]byte(s)
	tail:=leaf.Tail(b)
	mid:=leaf.Middle(b)
	prefix:=leaf.Prefix(b)
	pair:=leaf.LastPair(b)
	if len(b)==0 {return tail=="" && mid=="" && prefix=="" && pair==""}
	if len(b)<3{return false}
	local:=string(b[1:len(b)-1])
	b[1]='X'
	b[2]='Y'
	return tail=="cde" && mid=="bcd" && prefix=="ab" && pair=="de" && local==mid
}
func main(){if check("abcde")&&check(""){println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCapacityWindowSnapshotReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", `if cap(p)>len(p){return string(p[:len(p)])};return ""`},
		{"spare", `return string(p[:4])`},
		{"upper", `return string(p[:len(p)+1])`},
		{"other", `return string(p[:len(other)-1])`},
		{"alias", `if len(p)>0 {q:=p[:len(p)-1];if cap(q)==0{return ""}};return string(p)`},
		{"stale", `if len(p)>=3 {p=p[1:];return string(p[:3])};return ""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Copy(p,other []byte) string {`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){b:=[]byte("abc");x:=[]byte("abcde");s:=leaf.Copy(b,x);println(s)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Each conversion has a fresh header. Bounds on one must not carry over
// to a shorter input or to a different conversion in the same invocation.
func TestLocalCapacityWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", windowLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(s string){
	b:=[]byte(s)
	empty:=string(b[:0])
	if empty!="" {println("unexpected")}
	if len(b)<3{return}
	prefix:=string(b[:2])
	q:=b[1:3]
	middle:=string(q)
	n:=leaf.Sum(b[1:3])
	for _,c:=range b[:2]{n+=int(c)}
	b[1]='!'
	println(prefix,middle,n)
}
func main(){
	literal:=[]byte("xyz")
	part:=string(literal[1:3])
	println(part)
	check("")
	check("a")
	check("abc")
	check("012345")
}`)
	checkProfiles(t, dir, "yz\nab bc 392\n01 12 196\n")
}

func TestLocalCapacityWindowLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(s string) {
	for i:=0;i<3;i++ {
		b:=[]byte(s)
		if len(b)<2 {continue}
		t:=string(b[:2])
		b[0]++
		println(t)
	}
}
func main(){check("abc");check("a")}`)
	checkProfiles(t, dir, "ab\nab\nab\n")
}

func TestLocalCapacityWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short", `if len(b)>=1 {t:=string(b[:2]);println(t)}`},
		{"other", `x:=[]byte("abc");if len(x)>=2{t:=string(b[:2]);println(t)}`},
		{"join", `if len(b)==0{return};if len(b)==2{println(1)};t:=string(b[:2]);println(t)`},
		{"either", `if len(b)>=2||len(s)==0{t:=string(b[:2]);println(t)}`},
		{"replaced", `if len(b)>=2 {b=b[:0];t:=string(b[:2]);println(t)}`},
		{"multiple", `if len(b)>=2 {x:=string(b[:2]);y:=string(b[:3]);println(x,y)}`},
		{"alias", `if len(b)>=2 {q:=b[:2];println(cap(q))}`},
		{"borrower", `if len(b)>=2 {println(space(b[:2]))}`},
		{"range", `if len(b)>0 {for _,c:=range b[:2]{println(c)}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func space(p []byte)int{return cap(p)}
func run(s string){b:=[]byte(s);`+tc.body+`}
func main(){run("abc")}`)
			rejectProfilesWith(t, dir, "cannot observe a capacity")
		})
	}
}
