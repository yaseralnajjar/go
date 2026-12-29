// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

// Inspect the linked budgets. Merely comparing answers cannot tell
// whether a deep call still needs a recursive stack on either path.
func TestTailStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Fold[T ~byte](p []T, n uint, a, b int) int {
	if n>0 { return a+Fold(p,n-1,b,a) }
	if len(p)==0 { return a-b }
	return Fold(p[1:],uint(p[0]&3),b,a)
}
func Bytes(p []byte) int { return Fold(p,3,11,7) }
// Two edges and a scalar leaf put the check after the first if.
func Product(n uint, a int8) int8 {
	if n==0 {return a}
	if n>=2 {return a*Product(n-2,a+1)}
	return Product(n-1,a+1)
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main() {
	c:=make(chan int)
	go func() {
		var x [4096]byte
		x[0]=3
		x[4095]=1
		c<-leaf.Fold(x[:],0,11,7)
	}()
	var y [4]byte
	y[1]=2
	y[2]=1
	println(leaf.Bytes(y[:]),<-c,leaf.Product(7,3))
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		path := filepath.Join(dir, "app")
		budgets, _ := readStackBudgets(t, path)
		for i, b := range budgets {
			if b[1] != 0 {
				t.Fatalf("%v: stack %d still has a recursive step of %d", flags, i, b[1])
			}
		}
		if out, err := testenv.Command(t, path).CombinedOutput(); err != nil || string(out) != "62 36 -92\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}
