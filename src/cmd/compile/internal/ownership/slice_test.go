// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Compare every capacity transition against ordinary Go, from the compiler's
// small stack buffer through size classes and multi-page mappings.
func TestOwnedAppend(t *testing.T) {
	dir := setup(t)
	for _, elem := range []string{"byte", "int16", "uint32", "uintptr", "bool"} {
		t.Run(elem, func(t *testing.T) {
			value, check := "element(i)", "v != element(i)"
			if elem == "bool" {
				value, check = "i%2 == 0", "v != (i%2 == 0)"
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
type element %s
func bits(n int) {
	for i := uint(0); i < 16; i++ {
		if n & (1 << i) == 0 { print("0") } else { print("1") }
	}
	println("")
}
func main() {
	var s []element
	if s != nil { println("bad"); return }
	empty := make([]element, 0)
	if empty == nil { println("bad"); return }
	for i := 0; i < 12000; i++ {
		old := cap(s)
		s = append(s, %s)
		if cap(s) != old { bits(cap(s)) }
	}
	for i, v := range s { if %s { println("bad"); return } }
	println("ok")
}`, elem, value, check))
			var want string
			for _, args := range [][]string{nil, {"-ownership"}} {
				if out, err := build(t, dir, args...); err != nil {
					t.Fatalf("build %v: %v\n%s", args, err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if err != nil || !strings.HasSuffix(string(out), "ok\n") || strings.Count(string(out), "\n") < 5 {
					t.Fatalf("run %v: %v\n%s", args, err, out)
				}
				if args == nil {
					want = string(out)
				} else if string(out) != want {
					t.Fatalf("ordinary:\n%sownership:\n%s", want, out)
				}
			}
		})
	}
}

func TestOwnedAppendOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func change(s []int) int { if len(s) > 0 { s[0] = 7 }; return 3 }
func check(v []int) { if len(v) == 3 && v[0] == 7 && v[2] == 3 { println("ok") } }
func main() {
	s := make([]int, 1, 1)
	s[0] = 5
	s = append(s, s[0], change(s))
	defer check(s)
	if len(s) == 3 && s[1] == 7 { println("after") } else { println("before") }
}`)
	// The order pass evaluates the function call before loading s[0].
	compareOutputs(t, dir, "after\nok\n")
}

func TestOwnedAppendRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, code, want string }{
		{"range", "var s []int; for range s { s=append(s,1) }", "borrowed by range"},
		{"subrange", "var s []int; for range s[:] { for range 2 { s=append(s,1) } }", "borrowed by range"},
		{"defer", "var s []int; defer read(s); s=append(s,1)", "borrowed by defer"},
		{"defer_element", "s:=make([]int,1); if len(s)>0 { defer use(&s[0]) }; s=append(s,1)", "borrowed by defer"},
		{"capture", "var s []int; func(){ s=append(s,1) }()", "local owner"},
		{"borrow", "func(s []int){ s=append(s,1) }(make([]int,0))", "ownership:"},
		{"spread", "var s []int; s=append(s,s...)", "individual scalar"},
		{"alias", "var s []int; t:=s; s=append(s,1); read(t)", "fresh"},
		{"reset", "var s []int; s=append(s,1); s=nil", "fresh"},
		{"reslice", "var s []int; s=append(s,1); s=s[:0]", "fresh"},
		{"other", "var a,b []int; b=append(a,1); read(b)", "local owner"},
		{"aggregate", "var s [][2]int; var a [2]int; s=append(s,a)", "individual scalar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nfunc read([]int){}\nfunc use(*int){}\nfunc main(){"+tc.code+"}")
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestOwnedAppendCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(n int) int {
	total := 0
	for i := range 8 {
		s := make([]int, 0, 3)
		for j := range n { s = append(s, j) }
		// Integer range holds a count and permits growth of s.
		for range len(s) { s = append(s, 0); break }
		for _, x := range s { total += x }
		if i == 0 { continue }
		if i == 1 && n%2 == 0 { break }
		if i == 2 { return total }
	}
	return total
}
func main() {
	sum := 0
	for i := range 1024 { sum += run(2048+i%2) }
	if sum == 512*(2*2048*2047/2 + 3*2049*2048/2) { println("ok") }
}`)
	compareOutputs(t, dir, "ok\n")
	// Each exit path would leak more than 32 MiB across the run if
	// replaced and final mappings were left for process exit.
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("limited execution: %v %q", err, out)
	}
}
