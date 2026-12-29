// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// Model replay with an explicit stack of registrations. A condition can
// be false, a return can skip later registrations, and a later defer can
// panic while unwinding. Record the order and which handler recovered.
func TestRecoveryBranches(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fail(){panic(1)}
func run(m int)(v int){
 defer func(){if recover()!=nil{v=v*10+1}else{v=v*10+2}}()
 if m&1!=0 {defer func(){if recover()!=nil{v=v*10+3}else{v=v*10+4}}()}
 if m&2!=0 {defer fail()}
 if m&4!=0 {return}
 switch m&24{
 case 8:
  defer func(){if recover()!=nil{v=v*10+5}}()
 case 16:
  defer func(){if recover()==nil{v=v*10+6}else{v=v*10+7}}()
 case 24:
  if m&1!=0{defer func(){recover();v=v*10+8}()}
 }
 if m&32!=0{defer fail()}
 if m&64!=0{panic(2)}
 return
}
func main(){for i:=range 128{println(run(i))}}
`)
	var want strings.Builder
	for m := range 128 {
		stack := []int{1}
		if m&1 != 0 {
			stack = append(stack, 3)
		}
		if m&2 != 0 {
			stack = append(stack, 0)
		}
		pending := false
		if m&4 == 0 {
			switch m & 24 {
			case 8:
				stack = append(stack, 5)
			case 16:
				stack = append(stack, 7)
			case 24:
				if m&1 != 0 {
					stack = append(stack, 8)
				}
			}
			if m&32 != 0 {
				stack = append(stack, 0)
			}
			pending = m&64 != 0
		}
		v := 0
		for i := len(stack) - 1; i >= 0; i-- {
			k := stack[i]
			if k == 0 {
				pending = true
				continue
			}
			if !pending {
				switch k {
				case 1, 3:
					k++
				case 5:
					continue
				case 7:
					k--
				}
			}
			v = 10*v + k
			pending = false
		}
		fmt.Fprintln(&want, v)
	}
	checkProfiles(t, dir, want.String())
}

func TestRecoverySnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type pair struct{ A int; B [2]int }
func run(inner,fail bool)(v int) {
 x:=pair{3,[2]int{4,5}}
 defer func(p pair){if recover()!=nil{v=p.A}else{v+=p.B[1]}}(x)
 if inner{
  x.A=7
  defer func(p pair){if recover()!=nil{v=p.A+x.B[0]}else{v=p.B[1]}}(x)
 }
 x.A=9
 x.B[0]=10
 x.B[1]=11
 if fail{panic(1)}
 return
}
func main(){
 println(run(false,false))
 println(run(false,true))
 println(run(true,false))
 println(run(true,true))
}`)
	checkProfiles(t, dir, "5\n3\n10\n22\n")
}

func TestRecoveryBranchReject(t *testing.T) {
	const fallback = `defer func(){recover()}();`
	for _, tc := range []struct{ name, body string }{
		{"no fallback", `if b{defer func(){recover()}()};panic(1)`},
		{"late", `if b{defer func(){recover()}()};panic(1);` + fallback},
		{"loop", fallback + `for range 2{if b{defer func(){recover()}()}};panic(1)`},
		{"backedge", fallback + `again: if b{defer func(){recover()}();b=false;goto again};panic(1)`},
		{"payload", fallback + `if b{defer func(){if p:=recover();p!=nil{println(p)}}()};panic(1)`},
		{"pointer field", fallback + `s:=struct{P *int}{new(int)};if b{defer func(x struct{P *int}){recover();*x.P++}(s)};panic(1)`},
		{"argument call", fallback + `if b{defer func(v int){recover()}(fail())};panic(1)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc run(b bool){"+tc.body+"}\nfunc main(){run(true)}")
			if tc.name == "argument call" {
				write(t, dir, "fail.go", "package main\nfunc fail()int{panic(1)}")
			}
			rejectProfiles(t, dir)
		})
	}
}

// The caller protects the paths that do not register a local handler.
// Recovery after a failed assignment must preserve the old destination.
func TestRecoveryBranchForward(t *testing.T) {
	const leaf = `
func Forward(m int)(x,y int) {
 x,y=3,4
 if m&1!=0{defer func(){if recover()!=nil{x+=10}else{y+=10}}()}
 if m&2!=0{defer func(){if recover()!=nil{y+=20}}()}
 if m&4!=0{panic(7)}
 return
}
`
	const invoke = `
func call(m int)(v int) {
 x,y:=1,2
 defer func(){if recover()!=nil{v=100*x+y}}()
 x,y=Forward(m)
 return 100*x+y
}
func main(){for i:=range 8{println(call(i))}}
`
	for _, mode := range []string{"local", "imported"} {
		t.Run(mode, func(t *testing.T) {
			dir := setup(t)
			if mode == "local" {
				write(t, dir, "main.go", "package main\n"+strings.ReplaceAll(leaf+invoke, "Forward", "forward"))
			} else {
				write(t, dir, "leaf/leaf.go", "package leaf\n"+leaf)
				write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+strings.ReplaceAll(invoke, "Forward", "leaf.Forward"))
			}
			checkProfiles(t, dir, "304\n314\n304\n314\n102\n1304\n324\n334\n")
		})
	}
}

func TestRecoveryBranchBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(i int,active bool)(v int){
 if active{
  defer func(){if recover()!=nil{v=8}}()
 }
 b:=[2]int{3,5}
 return b[i]
}
func outer(i int,active bool)(v int){
 defer func(){if recover()!=nil{v=9}}()
 return read(i,active)
}
func main(){
 println(outer(0,true))
 println(outer(1,false))
 println(outer(2,true))
 println(outer(-1,false))
}`)
	checkProfiles(t, dir, "3\n5\n8\n9\n")
}
