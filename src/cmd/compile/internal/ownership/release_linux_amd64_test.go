// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// Exercise source returns on either side of acquisition, both arms of an
// inner if, an assignment through the owner and the final void fallthrough.
// Each lifetime has a distinct label even if Linux reuses its address.
func TestReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

type page struct { value int; padding [2047]int }

//go:noinline
func acquire(n int) *page {
	p := new(page)
	p.value = n
	return p
}

//go:noinline
func choose(n int) int {
	if n == -1 { return 1 }
	p := acquire(n)
	if x := p.value; x < 0 {
		if n == -2 { return -x }
		return -x+1
	}
	p.value += 2
	if p.value > 3 && n > 1 { return p.value }
	return p.value+1
}

//go:noinline
func report(n int) {
	p := acquire(n)
	if p.value == 0 { return }
	if p.value != 1 { println("wrong") }
}

func main() {
	if choose(-1) == 1 && choose(-2) == 2 && choose(-3) == 4 && choose(0) == 3 && choose(2) == 4 {
		report(0)
		report(1)
		println("pass")
	}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 3 -3 4 -4 5 -5 6 -6 write")
		})
	}
}
