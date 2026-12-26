// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The nil edge owns only q. On success p must be released with the
// updated value. A subsequent failure must not release it again.
func TestNullableSlotRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func fresh(n int)*int{p:=new(int);*p=n;return p}
//go:noinline
func run(n int)(result int){
 q:=fresh(9)
 var p *int
 if n!=0{p=fresh(n)}
 defer func(){if recover()!=nil{result=42}}()
 *p+=1
 return *p+*q
}
func main(){if run(0)==42&&run(1)==11&&run(0)==42{println("ok")}}`)
	checkReplacementLedger(t, dir, 8, []uint64{9, 9, 2, 9}, 2)
}
