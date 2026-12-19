// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The iterator borrows the loop body. A saved scalar must survive the
// iteration and an outer deferred reader must keep its page until the
// enclosing frame exits, including after a second panic during replay.
func TestForwardingRangeLifetime(t *testing.T) {
	for _, tc := range []struct{ name, exit, output, events string }{
		{"break", "break", "pass\npass\n", "1 write write -1"},
		{"return", "return", "pass\npass\n", "1 write write -1"},
		{"panic", "defer mark(i);panic(i)", "pass\npass\npass\n", "1 write write write -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func seq(next func(int)bool){for i:=range 4{if !next(i){return}}}
func check(p *leaf.Page){if p[0]==42{println("pass")}}
func mark(i int){
 if i==1{println("pass")}
 if i==2{panic(2)}
}
func main(){
 p:=leaf.New(42)
 defer check(p)
 defer func(){if recover()!=nil{println("pass")}}()
 for i:=range seq {
  if i==2{`+tc.exit+`}
  defer mark(i)
 }
}`)
			compareOutputs(t, dir, tc.output)
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// A recovered panic from a deferred iteration must not cancel Goexit.
// The caller must run its own defers without resuming after the call.
func TestForwardingRangeGoexit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import ("runtime";"sync";"example.org/check/leaf")
func seq(next func(int)bool){for i:=range 4{if !next(i){return}}}
func check(p *leaf.Page){if p[0]==42{println("pass")}}
func mark(i int){
 if i==0{println("pass");return}
 panic(i)
}
func quit(){runtime.Goexit()}
func task(){
 p:=leaf.New(42)
 defer check(p)
 defer func(){if recover()!=nil{println("pass")}}()
 for i:=range seq{
  defer mark(i)
  if i==2{quit()}
 }
 println("wrong")
}
func main(){
 var wg sync.WaitGroup
 wg.Go(func(){
  defer println("pass")
  task()
  println("wrong")
 })
 wg.Wait()
}`)
	compareOutputs(t, dir, "pass\npass\npass\npass\n")
	checkUnwindTrace(t, dir, "A B 1 write write write -1 write -B -A")
}
