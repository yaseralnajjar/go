// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"slices"
	"testing"
)

func TestCloneRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Input()[]byte{return make([]byte,65536)}
func Duplicate(s []byte)[]byte{return append([]byte{},s...)}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
func check()bool{
	x:=leaf.Input()
	if len(x)!=65536{return false}
	x[65535]=7
	a:=slices.Clone(x)
	b:=leaf.Duplicate(a)
	clear(x)
	clear(a)
	if b[65535]!=7{return false}
	for i:=range 2{
		c:=slices.Clone(b)
		if i==0{continue}
		return c[65535]==7
	}
	return false
}
func main(){if check(){println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 -1 -2 4 -4 5 -5 -3 write", 65536, 65536, 65536, 65536, 65536)
	}
}

// Use an odd capacity so a release rounded to a size class cannot pass
// for a release of the original capacity. The caller drops its result
// after the two loop iterations have each retired their local buffers.
func TestSizedSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func input()[]byte{return make([]byte,32771)}
func test()bool{
	s:=input()
	if len(s)!=32771{return false}
	s[32770]=11
	for i:=range 2 {
		a:=make([]byte,len(s))
		b:=make([]byte,0,len(s))
		if i==0{continue}
		b=append(b,s...)
		copy(a,b)
		return cap(a)==32771&&cap(b)==32771&&a[32770]==11
	}
	return false
}
func main(){if test(){println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		// Both loop temporaries now use pool spans. Only the fixed
		// input needs a private mapping.
		checkSliceReleases(t, dir, flags, []generation{{3, 32771}, {2, 32771}, {5, 32771}, {4, 32771}, {1, 32771}})
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 write", 32771)
	}
}

// The 65536-byte size class ends with one spare byte. A returned
// clone carries only its capacity, so its caller must own 65535 bytes.
func TestAggregateCloneRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Row [3]byte
func Input()[]Row{return make([]Row,21844)}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
func test()bool{
	a:=leaf.Input()
	if len(a)!=21844{return false}
	a[21843][2]=42
	b:=make([]leaf.Row,len(a))
	copy(b,a)
	c:=slices.Clone(b)
	clear(a)
	clear(b)
	return len(c)==21844&&cap(c)==21845&&c[21843][2]==42
}
func main(){if test(){println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		// The middle allocation uses a span. The clone retains its
		// rounded element capacity in a separate private mapping.
		checkSliceReleases(t, dir, flags, []generation{{1, 65532}, {2, 65532}, {3, 65535}})
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -1 -2 write", 65532, 65535)
	}
}

// A mapping trace alone cannot observe individual releases inside the
// page pool. Check the release order and exact sizes of both kinds of
// storage, then restore the uninstrumented executable for syscall tracing.
func checkSliceReleases(t *testing.T, dir string, flags []string, want []generation) {
	t.Helper()
	if out, err := build(t, dir, append(flags, ledgerOverlay(t))...); err != nil {
		t.Fatalf("instrumented build %v: %v %s", flags, err, out)
	}
	out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	var got []generation
	stats, err := readLedger(bytes.NewReader(out), "pass\n", func(g generation, _ uint64) { got = append(got, g) })
	if err != nil || stats.resizes != 0 || !slices.Equal(got, want) {
		t.Fatalf("releases %v, want %v, stats %+v: %v", got, want, stats, err)
	}
	if out, err := build(t, dir, flags...); err != nil {
		t.Fatalf("build %v: %v %s", flags, err, out)
	}
}
