// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// A matched worker might not run again before main returns. Cancellation
// must drop its snapshots without entering either case or running a defer.
func TestSelectCancellation(t *testing.T) {
	for _, tc := range []struct{ name, match string }{
		{"waiting", ""},
		{"matched send", "<-a"},
		{"matched receive", "b<-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
const input="`+strings.Repeat("q", 8193)+`"
func w(a,b,start chan int){
    s:=input
    x:=s+s
    defer println("deferred")
    start<-1
    select{
        case a<-len(x):println(x)
        case <-b:println(x)
    }
}
func main(){
    a:=make(chan int)
    b:=make(chan int)
    start:=make(chan int)
    go w(a,b,start)
    <-start
    `+tc.match+`
    println("pass")
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				checkOwnershipMappingTrace(t, app, "A B 1 write -1 -B -A", 16386)
				checkWorkerPools(t, app, 0, 0)
			}
		})
	}
}
