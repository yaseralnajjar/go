// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestInterfaceSwitch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Port int
type Score interface{Score() int}
type Points int
func (p Points) Score() int { return int(p) }
func Read(x any) int {
 switch v:=x.(type) {
 default: return -2
 case nil: return -1
 case int: return v
 case Score: return 59+v.Score()
 case Points: return 62
 case string: return len(v)
 case Port: return int(v)+1
 case *int: *v++; return *v
 case []byte: return len(v)
 case byte,uint16: return 5
 }
}`)
	write(t, dir, "via/via.go", `package via
import "example.org/check/leaf"
func Read(x any) int {return leaf.Read(x)}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/via")
func main(){
 x:=new(10)
 b:=make([]byte,3)
 println(via.Read(12),via.Read("p"),via.Read(leaf.Port(50)),via.Read(x),via.Read(b))
 println(*x,via.Read(leaf.Points(2)),via.Read(true),via.Read(byte(4)))
}`)
	checkProfiles(t, dir, "12 1 51 11 3\n11 61 -2 5\n")
}

func TestInterfaceSwitchFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func ignore(x any) {}
func next(p *int) int {*p++;return *p}
func score(x any,n *int) int {
 sum:=0
outer:
 switch i:=next(n); v:=x.(type){
 case int:
  p:=new(i+v)
  sum=*p
  if *p>5 {break outer}
  sum++
 case string:
  q:=new(len(v))
  sum=*q
 }
 return sum
}
func main(){
 n:=new(int)
 println(score(5,n),score(1,n),score(true,n),score("text",n))
 ignore(next(n))
 println(*n)
}`)
	checkProfiles(t, dir, "6 4 0 4\n5\n")
}

func TestInterfaceSwitchAssertions(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Port int
func PortNumber(x any) int {
 v,ok:=x.(Port)
 if ok {return int(v)}
 if n,ok:=x.(int);ok{return n+1}
 return int(v)-1
}
func NonNil(x any) bool {
 switch x.(type){case nil:return false;case []byte:return true}
 return false
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 var b []byte
 println(leaf.PortNumber(leaf.Port(2)),leaf.PortNumber(2),leaf.PortNumber("no"),leaf.NonNil(b))
}`)
	checkProfiles(t, dir, "2 3 -1 true\n")
}

func TestInterfaceSwitchReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"borrow", "func use(x any,p *int){switch v:=x.(type){case *int:*v=1;*p=2}}", "p:=new(int);use(p,p)"},
		{"slice", "func use(x any,p []byte){switch v:=x.(type){case []byte:copy(v,p)}}", "p:=make([]byte,3);use(p,p)"},
		{"capture", "func use(x any){switch v:=x.(type){case *int:go func(){*v++}()}}", "p:=new(int);use(p)"},
		{"reassign", "func use(x any){x=true;switch x.(type){case int:println(1)}}", "use(2)"},
		{"defer", "func use(x any){switch x.(type){case *int:println(1)}}", "p:=new(int);defer use(p)"},
		{"unknown", "func use(x any){switch x.(type){case int:println(1)}}", "use(nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestInterfaceSwitchMethodRoots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "kind/kind.go", `package kind
type Units int
func(u Units) Value()int{return int(u)+1}`)
	write(t, dir, "leaf/leaf.go", `package leaf
type Value interface { Value() int }
func Count(x any)int{
 switch v:=x.(type){
 case Value: return v.Value()
 }
 return -1
}`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/leaf"
func Count(x any)int{return leaf.Count(x)}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/bridge";"example.org/check/kind")
func main(){println(bridge.Count(kind.Units(41)),bridge.Count(41))}`)
	checkProfiles(t, dir, "42 -1\n")

	// An unchanged method set does not imply the same checked body.
	// The next build must validate the replacement in the receiver package.
	write(t, dir, "kind/kind.go", `package kind
type Units int
func(Units) Value()int{var p *int;return *p}`)
	rejectProfilesWith(t, dir, "pointer binding")
}
