// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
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

func stackBudgetError(role string) string {
	return fmt.Sprintf("exceeds the %d-byte %s stack", ownershipabi.MaxStackSize, role)
}

func TestOwnedMainStackDepth(t *testing.T) {
	dir := setup(t)
	// Measure the toolchain's frame overhead, including the trampoline,
	// the accessors and their return addresses.
	const size = ownershipabi.MaxStackSize
	write(t, dir, "main.go", ownedStackFixture(1, size))
	out, err := build(t, dir, "-ownership")
	_, message, _ := strings.Cut(out, "ownership: ")
	var height int
	if n, _ := fmt.Sscanf(message, "%d-byte call chain", &height); err == nil || n != 1 || height <= size || height >= 2*size {
		t.Fatalf("cannot measure frame overhead: %v\n%s", err, out)
	}
	exact := size - (height - size)
	for _, tc := range []struct{ frames, width int }{{1, 256}, {4, 256}, {24, 256}, {1, 15000}, {80, 256}, {1, 32768}, {2, 64000}, {3, 512 << 10}, {1, exact}} {
		write(t, dir, "main.go", ownedStackFixture(tc.frames, tc.width))
		compareOutputs(t, dir, "pass\n")
	}
	for _, tc := range []struct{ frames, width int }{{8, size / 8}, {1, exact + 8}, {2, size}} {
		write(t, dir, "main.go", ownedStackFixture(tc.frames, tc.width))
		out, err := build(t, dir, "-ownership")
		if err == nil || !strings.Contains(out, stackBudgetError("main")) || !strings.Contains(out, "calls main.f0") {
			t.Fatalf("%d frames of %d bytes: %v\n%s", tc.frames, tc.width, err, out)
		}
		if tc.width == exact+8 && !strings.Contains(out, "8 bytes over limit") {
			t.Fatalf("expected an excess of one AMD64 return address:\n%s", out)
		}
	}
}

func TestOwnedMainStackSharedCallees(t *testing.T) {
	dir := setup(t)
	src := ownedStackFixture(5, ownershipabi.MaxStackSize/4)
	for i := 1; i < 5; i++ {
		call := fmt.Sprintf("f%d(i+1)", i)
		src = strings.Replace(src, call, call+"+"+call, 1)
	}
	write(t, dir, "main.go", src)
	out, err := build(t, dir, "-ownership")
	if err == nil || strings.Count(out, "calls main.f4<") != 1 || strings.Count(out, "bytes over limit") != 1 {
		t.Fatalf("expected one over-budget chain through the shared callees: %v\n%s", err, out)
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

func TestOwnedMainStackMutualRecursion(t *testing.T) {
	dir := setup(t)
	const program = `package main
func even(n int)bool{if n==0{return true};return odd(n-1)}
func odd(n int)bool{if n==0{return false};return even(n-1)}
func main(){if even(6){println("pass")}}`
	write(t, dir, "main.go", program)
	checkProfiles(t, dir, "pass\n")
	write(t, dir, "main.go", strings.Replace(program, "even(6)", "even(-6)", 1))
	out, err := build(t, dir, "-ownership")
	if err == nil || !strings.Contains(out, "calls main.even") || !strings.Contains(out, "calls main.odd") || !strings.Contains(out, "infinite cycle") {
		t.Fatalf("expected the mutually recursive call chain: %v\n%s", err, out)
	}
}
