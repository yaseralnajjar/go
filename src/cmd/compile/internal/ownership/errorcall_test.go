// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// An empty message is still a non-nil error. Mutations distinguish
// skipped calls, repeated evaluations and reversed arguments.
func TestErrorCallOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "steps/steps.go", `package steps
import "errors"
var empty=errors.New("")
func Step(n *int)error{
 *n++
 if *n%2==1{return empty}
 return nil
}
func Check[T ~int](n T)error{
 if n==0{return empty}
 return nil
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/steps"
func pair(a,b bool){println(a,b)}
func main(){
 var n int
 println(steps.Step(&n)!=nil || steps.Step(&n)!=nil)
 println(n)
 println(nil!=steps.Step(&n) && steps.Step(&n)==nil)
 println(n)
 for steps.Step(&n)!=nil{println("loop")}
 println(n)
 pair(steps.Step(&n)==nil,steps.Step(&n)==nil)
 println(n)
 println(steps.Check(0)!=nil,nil==steps.Check(1))
}`)
	checkProfiles(t, dir, "true\n1\nfalse\n2\nloop\n4\nfalse true\n6\ntrue true\n")
}

func TestErrorCallLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func update(a,b *int)error{*a=1;*b=2;return nil}
func main(){var n int;println(update(&n,&n)==nil)}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
		t.Fatalf("want conflicting loans: %v %s", err, out)
	}
}

func TestErrorCallFrame(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
func check(x *int)error{
 *x++
 if *x==2{return io.EOF}
 return nil
}
func main(){
 buf:=make([]byte,4096)
 var n int
 if check(&n)!=nil||io.EOF!=check(&n){return}
 buf[0]=byte(n)
 println(buf[0])
}`)
	checkProfiles(t, dir, "2\n")
}
