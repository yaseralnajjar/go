// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestPublishedValues(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Settings struct{ Width int; Pair [2]int }
var offset = seed()
func seed() int { println("seed"); return 20 }
var config = Settings{offset+1, [2]int{10,11}}
func init() { config.Pair[0]++; println("config") }
func Read() Settings { return config }
func Offset() int { return offset }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
var zero int
var extra = leaf.Offset()+1
var enabled = true
var state = leaf.Read()
func read(out chan int) {
 v:=leaf.Read()
 n:=zero
 if enabled && state.Pair[1]==11 && v.Width==extra {
   n=leaf.Offset()+v.Pair[0]+state.Pair[1]
 }
 out<-n
}
func main(){
 a:=make(chan int)
 b:=make(chan int,1)
 go read(a)
 go read(b)
 x:=<-a
 y:=<-b
 if x==42 && y==42 {println("pass")}
}
`)
	checkProfiles(t, dir, "seed\nconfig\npass\n")
}

func TestMutablePackageValue(t *testing.T) {
	const prelude = `package main
type State struct { Count int; Slots [2]int }
var x = 7
var state = State{1,[2]int{2,3}}
func two()(int,int){return 1,2}
func read(out chan int){out<-state.Slots[0]+x}
`
	const suffix = `
 out:=make(chan int)
 go read(out)
 println(<-out)
}
`
	for _, tc := range []struct{ name, body string }{
		{"assign", "x=1"},
		{"increment", "x++"},
		{"call", "change()"},
		{"defer", "defer change()"},
		{"field", "state.Count++"},
		{"array", "state.Slots[1]=2"},
		{"copy", "v:=state;state=v"},
		{"parallel", "state.Count,x=two()"},
		{"swap", "state.Slots[1],state.Count=state.Count,state.Slots[1]"},
		{"range", "for x=range 3{}"},
		{"range value", "for _,state.Count=range [2]int{1,2}{}"},
		{"capture", "f:=func(){state.Count++};f()"},
		{"receive", "c:=make(chan int,1);c<-1;state.Count=<-c"},
		{"select", "c:=make(chan int,1);c<-1;select{case x=<-c:default:}"},
		{"address", "p:=&state.Slots[1];*p=1"},
		{"slice", "p:=state.Slots[:];p[1]=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			if tc.body == "change()" || tc.body == "defer change()" {
				write(t, dir, "change.go", "package main\nfunc change(){x++}")
			}
			write(t, dir, "main.go", prelude+"func main(){"+tc.body+suffix)
			rejectProfiles(t, dir)
		})
	}
}

// Calling main from init is legal in ordinary Go. The worker scheduler
// has a single entry, and no worker may observe a partially initialized
// package. Check this even when stack sizing also rejects the cycle.
func TestPublishedStartup(t *testing.T) {
	for _, tc := range []struct{ name, entry string }{
		{"direct", "func init(){main()}"},
		{"helper", "func init(){again()}\n//go:noinline\nfunc again(){main()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.entry+`
var level = 4
func init(){level++}
func read(out chan int){out<-level}
//go:noinline
func main(){
 c:=make(chan int)
 go read(c)
 println(<-c)
}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "may not reenter main.main") {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
			}
		})
	}
}

// A dense switch in the launcher has private references to interior
// instruction addresses. It must not conceal a real call from init.
func TestPublishedDispatch(t *testing.T) {
	const body = `
var level=6
func init(){level++}
func read(c chan int){c<-level}
//go:noinline
func main(){
 c:=make(chan int)
 go read(c)
 x:=<-c
 switch x {
 case 0:println("0")
 case 1:println("1")
 case 2:println("2")
 case 3:println("3")
 case 4:println("4")
 case 5:println("5")
 case 6:println("6")
 case 7:println("pass")
 case 8:println("8")
 case 9:println("9")
 default:println("bad")
 }
}`
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+body)
	checkProfiles(t, dir, "pass\n")
	write(t, dir, "main.go", "package main\nfunc init(){main()}\n"+body)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "may not reenter main.main") {
		t.Fatalf("reentry with switch: %v %s", err, out)
	}
}
