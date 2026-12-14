// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// The last element of the large allocation must remain addressable.
// A partial make still owns every byte up to capacity on every exit.
func TestLargeSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(s string, fail bool)int{
    b:=make([]byte,65537)
    copy(b,s)
    if b[65536]!=0{return 0}
    q:=make([]uint16,2,65543)
    q[1]=uint16(b[1])
    if fail{panic("stop")}
    if len(q)!=2||cap(q)!=65543{return 0}
    return int(q[1])
}
func run(){
    defer func(){if recover()!=nil{println("pass")}}()
    if work("ab",false)==98{work("cd",true)}
}
func main(){run()}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 -4 -3 write", 65537, 131086, 65537, 131086)
	}
}
