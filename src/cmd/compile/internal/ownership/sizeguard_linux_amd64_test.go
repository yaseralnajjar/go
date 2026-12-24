// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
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

// The callee must release its first allocation before reporting an
// invalid capacity. On success both allocations precede the return.
func TestImportedSizeFaultRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Read(i int)int{
	a:=make([]byte,131073)
	a[0]=1
	if i>=0&&i<=2{
		k:=131075-i
		b:=make([]byte,131074,k)
		return len(b)+int(a[0])
	}
	return 0
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int){
	defer func(){if recover()!=nil{println("pass")}}()
	if leaf.Read(i)==131075{println("pass")}
}
func main(){run(2);run(0);run(2)}`)
	compareOutputs(t, dir, "pass\npass\npass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 write 2 3 -3 -2 write 4 -4 write", 131073, 131073, 131075, 131073)
	}
}

// A computed capacity can fail after evaluating an operand. The old
// allocation remains owned until the replacement succeeds or unwinds.
func TestSliceSizeReplacementLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(n int) (length int){
 defer func(){if recover()!=nil{length=-1}}()
 b:=make([]byte,131073)
 b[0]=9
 b=make([]byte,n-1,n+1)
 return len(b)
}
func main(){for range 32{if run(-1)!=-1 || run(131075)!=131074{return}};println("done")}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err == nil && (stats.acquired != 96 || stats.peakObjects != 2) {
			return fmt.Errorf("unexpected replacement lifetimes: %+v", stats)
		}
		t.Logf("replacement: %+v", stats)
		return err
	})
}
