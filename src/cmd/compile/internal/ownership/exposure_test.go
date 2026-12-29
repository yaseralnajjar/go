// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The only selectors for the leaf and standard library methods
// occur in main, which imports neither of those packages.
func TestResultReceiverGraph(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
type Code int
func(c Code) Unused()any{return new(int)}
`
	write(t, dir, "leaf/leaf.go", leaf+`func(c Code) Number()int{return int(c)+2}`)
	write(t, dir, "bridge/bridge.go", `package bridge
import ("example.org/check/leaf"; "time")
type Response struct {Status leaf.Code; Delay time.Duration}
type Header struct {leaf.Code}
func Get() Response {return Response{40,42*time.Millisecond}}
func History() [1]leaf.Code {return [1]leaf.Code{40}}
func Default() Header {return Header{40}}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){
 r:=bridge.Get()
 println(r.Status.Number(),r.Delay.Milliseconds())
 println(bridge.Default().Number(),bridge.History()[0].Number())
}`)
	checkProfiles(t, dir, "42 42\n42 42\n")

	// Same selectors and signatures, different method effects. An
	// indirectly reached method must go through the normal alias check.
	write(t, dir, "leaf/leaf.go", leaf+`
func add(a,b *int) int { *a+=*b;return *a }
func(c Code) Number()int{p:=new(int(c));return add(p,p)}
`)
	rejectProfilesWith(t, dir, "overlapping exclusive borrows in call")
}
