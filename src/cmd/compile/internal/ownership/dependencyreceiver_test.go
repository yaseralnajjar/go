// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The same method name occurs on two local types and in another
// import. A selected unsupported body must still fail compilation.
func TestDependencyReceiver(t *testing.T) {
	dir := setup(t)
	write(t, dir, "port/port.go", `package port
type Count struct{N int}
type Other int
func (v Count) Read() int { return v.N }
func (Other) Read()int {panic("unexpected")}
func New(n int)Count {return Count{n}}
func init(){println("port")}`)
	write(t, dir, "side/side.go", `package side
type Counter int
func (Counter) Read()int {panic("unexpected")}
func Limit()int{return 31}
func init(){println("side")}`)
	const header = `package main
import("example.org/check/port";"example.org/check/side")
func main(){
 c:=port.New(side.Limit())
 println(c.Read())
`
	write(t, dir, "main.go", header+"}")
	checkProfiles(t, dir, "port\nside\n31\n")
	for _, stmt := range []string{
		"println(port.Other(1).Read())",
		"println(side.Counter(2).Read())",
		"var x port.Other;println(x.Read())",
		"if true {c:=side.Counter(3);println(c.Read())}",
		"var x interface{Read()int}=port.Other(0);println(x.Read())",
	} {
		write(t, dir, "main.go", header+stmt+"}")
		rejectProfilesWith(t, dir, "panic requires")
	}
}

// A type-only import in an unrelated method must not keep the method's
// executable dependency. The second build promotes the same edge.
func TestDependencyReceiverImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Value()int {panic("unsupported")}`)
	write(t, dir, "source/source.go", `package source
import "example.org/check/leaf"
type Local int
type Remote int
func (x Local) Value()int{return int(x)}
func (x Remote) Value()int{return leaf.Value()}`)
	const header = `package main
import "example.org/check/source"
func main(){
`
	write(t, dir, "main.go", header+"println(source.Local(13).Value())}")
	checkProfiles(t, dir, "13\n")
	write(t, dir, "main.go", header+"println(source.Remote(13).Value())}")
	rejectProfilesWith(t, dir, "call to panicking helper requires")
}

func TestDependencyReceiverStreaming(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"strings";"io";"encoding/json";"net")
func main(){
 r:=bufio.NewReaderSize(strings.NewReader("π.example:80"),16)
 var b strings.Builder
 for {
  ch,_,err:=r.ReadRune()
  if err==io.EOF {break}
  if err!=nil {return}
  b.WriteRune(ch)
 }
 a:=b.String()
 host,port,err:=net.SplitHostPort(a)
 if err!=nil{return}
 p,e:=json.Marshal(host)
 if e==nil{println(string(p),port)}
}`)
	checkProfiles(t, dir, "\"π.example\" 80\n")
}
