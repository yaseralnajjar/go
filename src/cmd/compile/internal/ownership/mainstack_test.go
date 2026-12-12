// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// Each array remains live across its child call. The separate accessors
// keep SSA from replacing the caller's array with a scalar.
func ownedStackFixture(frames, width int) string {
	var src strings.Builder
	fmt.Fprintf(&src, "package main\nfunc set(p *[%d]byte, i int){p[i&7]=byte(i)}\n", width)
	fmt.Fprintf(&src, "func get(p *[%d]byte, i int)int{return int(p[i&7])}\n", width)
	for i := range frames {
		child := "0"
		if i+1 != frames {
			child = fmt.Sprintf("f%d(i+1)", i+1)
		}
		fmt.Fprintf(&src, "func f%d(i int)int{var a [%d]byte;set(&a,i);v:=%s;return v+get(&a,i)}\n", i, width, child)
	}
	fmt.Fprintf(&src, "func main(){if f0(1)==%d{println(\"pass\")}}", frames*(frames+1)/2)
	return src.String()
}

func TestOwnedMainStackDepth(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ frames, width int }{{1, 256}, {4, 256}, {24, 256}, {1, 15000}, {1, 16304}} {
		write(t, dir, "main.go", ownedStackFixture(tc.frames, tc.width))
		compareOutputs(t, dir, "pass\n")
	}
	for _, tc := range []struct{ frames, width int }{{80, 256}, {1, 16312}, {1, 32768}} {
		write(t, dir, "main.go", ownedStackFixture(tc.frames, tc.width))
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "exceeds the 16384-byte main stack") {
			t.Fatalf("%d frames of %d bytes: %v\n%s", tc.frames, tc.width, err, out)
		}
	}
}

// The returned heap owner survives the allocating frame on the main stack.
// The deferred scalar update must execute before the caller reads the owner.
func TestOwnedMainStackDeferredOwner(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func use(a *[2048]byte, v byte){a[2047]=v}
func mark(p *[8192]byte,v byte){p[8191]=v}
func allocate(v byte)*[8192]byte {
	var a [2048]byte
	use(&a,v)
	p:=new([8192]byte)
	defer mark(p,a[2047])
	return p
}
func main(){
	sum:=0
	for i:=range 256{
		p:=allocate(byte(i))
		sum+=int(p[8191])
	}
	if sum==32640{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}
