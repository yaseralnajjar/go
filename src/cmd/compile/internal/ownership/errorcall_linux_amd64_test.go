// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// A skipped call cannot panic. A taken failure must unwind before the
// comparison, even with a live allocation and a handler in its caller.
func TestErrorCallLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Fail(b bool)error{if b{panic("failure")};return nil}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(skip,fail bool){
 defer func(){if recover()!=nil{if skip||!fail{println("unexpected panic")}}}()
 m:=make(map[int]int)
 m[0]=42
 if skip||leaf.Fail(fail)==nil{
  if m[0]!=42||(!skip&&fail){println("bad success")}
 }else{println("bad failure")}
}
func main(){
 for range 16{run(true,true);run(false,true);run(false,false)}
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired != 48 || stats.peakObjects != 1 {
			return fmt.Errorf("error test lifetimes %+v: %v", stats, err)
		}
		return nil
	})
}

func TestErrorCallIO(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var p [2]int
 if syscall.Pipe(p[:])!=nil||syscall.Close(p[0])!=nil{return}
 println(syscall.Close(p[1])==nil)
 println(nil!=syscall.Close(p[1]))
 println(syscall.Close(-1)==syscall.EBADF)
}`)
	checkProfiles(t, dir, "true\ntrue\ntrue\n")
}
