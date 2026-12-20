// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// The earlier allocation is live on both exits. The new one becomes
// live only on the success edge, including on reentry after a failure.
func TestSliceSizeGuardRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func run(n int){
 a:=make([]byte,131073)
 a[0]=1
 defer func(){if recover()!=nil{println("pass")}}()
 b:=make([]byte,n)
 if len(b)==131075&&a[0]==1{println("pass")}
}
func main(){run(-1);run(131075);run(1<<48+1)}`)
	checkProfiles(t, dir, "pass\npass\npass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 write -1 2 3 write -3 -2 4 write -4", 131073, 131073, 131075, 131073)
	}
}
