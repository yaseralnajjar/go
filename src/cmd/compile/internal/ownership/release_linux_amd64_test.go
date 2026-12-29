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

func pair(n int) (int, bool) { return n + 1, n == 3 }
func consume(n int) int {
	p := acquire(n)
	v, ok := pair(p.value)
	if ok { return v }
	return 0
}

func consumeIf(n int) int {
	p := acquire(n)
	if v, ok := pair(p.value); ok { return v }
	return 0
}

func read(p *page) int { return p.value }
func readInt(p *int) int { return *p }
func borrow(n int) int { p := acquire(n); return read(p) }
func projection(n int) int { p := acquire(n); return readInt(&p.value) }
func move(n int) int { p := acquire(n); q := p; return q.value }
func scoped(n int) int { if p := acquire(n); n < 0 { return p.value }; return n }

func main() {
	if choose(-1) == 1 && choose(-2) == 2 && choose(-3) == 4 && choose(0) == 3 && choose(2) == 4 {
		report(0)
		report(1)
		if consume(3) == 4 && consume(0) == 0 && consumeIf(3) == 4 && consumeIf(0) == 0 {
			println("pass")
		}
	}
}`)
	for _, flags := range [][]string{{"-ownership", "-gcflags=example.org/check=-m=2"}, {"-ownership", "-gcflags=all=-N -l", "-gcflags=example.org/check=-N -l -m=2"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			out, err := build(t, dir, flags...)
			if err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			const verified = "ownership: verified release of "
			if strings.Count(out, verified) != 4 || !strings.Contains(out, verified+"p in choose on 4 exits") ||
				!strings.Contains(out, verified+"p in report on 2 exits") || !strings.Contains(out, verified+"p in consume on 2 exits") ||
				!strings.Contains(out, verified+"p in consumeIf on 2 exits") {
				t.Fatalf("unexpected release verification coverage:\n%s", out)
			}
			checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 3 -3 4 -4 5 -5 6 -6 7 -7 8 -8 9 -9 10 -10 write")
		})
	}
}
