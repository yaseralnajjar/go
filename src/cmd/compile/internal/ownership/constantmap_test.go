// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestConstantMap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "lookup/lookup.go", `package lookup
type Code uint64
var tags=map[Code]string{^Code(0):"end",2:"next",0:"start"}
var units=map[string]uint64{"ns":1,"s":1000000000,"ms":1000000,"μs":1000,"µs":1000}
var flags=map[string]bool{"x":false,"y":true}
var empty=map[int]int{}
func key() int {println("key");return 5}
func Describe(i Code)string{return tags[i]}
func Scale(key string)uint64{n,ok:=units[key];if !ok{return 0};return 1000000000/n}
func Show(){
 x,ok:=flags["x"]
 y,found:=flags["z"]
 z,exists:=empty[key()]
 println(x,ok,y,found,z,exists,len(tags),len(units))
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/lookup"
func main(){
 lookup.Show()
 println(lookup.Describe(0),lookup.Describe(2),lookup.Describe(^lookup.Code(0)))
 println(lookup.Scale("ns"),lookup.Scale("μs"),lookup.Scale("µs"),lookup.Scale("ms"),lookup.Scale("s"),lookup.Scale("bad"))
}`)
	checkProfiles(t, dir, "key\nfalse true false false 0 false 3 5\nstart next end\n1000000000 1000000 1000000 1000 1 0\n")
}

func TestConstantMapUse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var table=map[int]int{-20:4,1:0,2:3,7:2}
func key(n int)int{println(n);return n}
func main(){
 n,ok:=table[key(1)]
 println(n,ok,len(table)+table[key(-20)])
 n,ok=table[key(9)]
 if !ok {println(n,ok)}
 if v,ok:=table[table[7]];ok {println(v)}
}`)
	checkProfiles(t, dir, "1\n-20\n0 true 8\n9\n0 false\n3\n")
}

func TestConstantMapReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"update", "m[1]++"},
		{"write", "m[1]=0"},
		{"delete", "delete(m,1)"},
		{"clear", "clear(m)"},
		{"range", "for k:=range m{println(k)}"},
		{"alias", "p:=m;p[1]=0"},
		{"replace", "m=nil"},
		{"address", "p:=&m;*p=nil"},
		{"parallel", "m[2],m[1]=m[1],m[2]"},
		{"worker", "go func(){m[1]++}()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nvar m=map[int]int{1:1,2:2}\nfunc main(){"+tc.body+";println(m[1])}")
			rejectProfiles(t, dir)
		})
	}
}

func TestGuardedPair(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func find(i int)(int,bool){if i<0{return -2,true};if i>0{return 5,true};return 0,false}
func scale(i int)int{d,ok:=find(i);if !ok{return 0};return 100/d}
func main(){println(scale(-1),scale(0),scale(1))}`)
	checkProfiles(t, dir, "-50 0 20\n")
}

func TestGuardedPairReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"wrong arm", "if !ok{return 10/d}"},
		{"reassigned value", "d=0;if ok{return 10/d}"},
		{"reassigned flag", "ok=true;if ok{return 10/d}"},
		{"other flag", "_,other:=find(i+1);if other{return 10/d}"},
		{"shadow", "if ok{d:=d-2;return 10/d}"},
		{"join", "if ok{println(d)};return 10/d"},
		{"backedge", "for ok{println(10/d);d--}"},
		{"narrow", "if ok{return int(10/int8(d))}"},
		{"disjunction", "if ok || i==0{return 10/d}"},
		{"short circuit", "if ok || 10/d>1{return 1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func find(i int)(int,bool){if i>0{return 256,true};return 0,false}
func divide(i int)int{d,ok:=find(i);_=ok;`+tc.body+`;return 0}
func main(){println(divide(0))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestConstantMapInitialization(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type reader struct{}
func (reader) read()int{return m[1]}
type lookup interface{read()int}
func call(x lookup)int{return x.read()}
var first=call(reader{})
var m=map[int]int{1:5}
func main(){println(first,m[1])}`)
	rejectProfiles(t, dir)
}

func TestGuardedPairZero(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var m=map[string]int{"x":0,"y":1}
func scale(s string)int{n,ok:=m[s];if !ok{return -1};return 3/n}
func main(){println(scale("x"))}`)
	rejectProfiles(t, dir)
}

func TestScanEndpoint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", `package scan
func End(s string)int{
 i:=0
 for ;i<len(s);i++{if s[i]=='a'{continue};if s[i]==':'{break}}
 return i
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/scan"
func show(s string){i:=scan.End(s);println(s[:i],s[i:])}
func main(){show("");show(":");show("aaa");show("ab:cd")}`)
	checkProfiles(t, dir, " \n :\naaa \nab :cd\n")
}

func TestScanEndpointReject(t *testing.T) {
	for _, tc := range []struct{ name, loop, use string }{
		{"zero trip", "i:=2;for ;i<len(s);i++{}", "println(s[:i])"},
		{"stride", "i:=0;for ;i<len(s);i+=2{}", "println(s[:i])"},
		{"counter write", "i:=0;for ;i<len(s);i++{i++;continue}", "println(s[:i])"},
		{"input write", "i:=0;for ;i<len(s);i++{s=\"\"}", "println(s[:i])"},
		{"subscript", "i:=0;for ;i<len(s);i++{}", "println(s[i])"},
		{"other slice", "i:=0;for ;i<len(s);i++{}", "println(t[:i])"},
		{"replaced", "i:=0;for ;i<len(s);i++{}", "s=t;println(s[:i])"},
		{"early return", "i:=0;for ;i<len(s);i++{if i==2{return len(s)+1}}", "println(s[:i])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func end(s string)int{`+tc.loop+`;return i}
func show(s,t string){i:=end(s);`+tc.use+`}
func main(){show("abc","");show("","")}`)
			rejectProfiles(t, dir)
		})
	}
}
