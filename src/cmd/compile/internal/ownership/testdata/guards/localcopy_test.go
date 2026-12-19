// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && amd64

package guards

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Each bit denotes a possible cell of x. The two indices vary
// independently. A simultaneous write is safe only if no choice of
// the indices can make the arguments refer to the same cell.
type cell struct {
	expr, index string
	mask        uint8
}

func TestCopiedCells(t *testing.T) {
	checkCells(t, "[2][2]int", []cell{
		{"[0][0]", "n&1", 0b0001},
		{"[0][1]", "n&1", 0b0010},
		{"[0][i]", "n&1", 0b0011},
		{"[1][0]", "n&1", 0b0100},
		{"[1][1]", "n&1", 0b1000},
		{"[1][i]", "n&1", 0b1100},
		{"[i][0]", "n&1", 0b0101},
		{"[i][1]", "n&1", 0b1010},
	})
}

func TestStackIndices(t *testing.T) {
	checkCells(t, "[4]int", []cell{
		{"[i]", "n&1", 0b0011},
		{"[i]", "1+(n&1)", 0b0110},
		{"[i]", "(n&1)+2", 0b1100},
		{"[i]", "n&3", 0b1111},
		{"[0]", "n&1", 0b0001},
		{"[3]", "n&1", 0b1000},
	})
}

func checkCells(t *testing.T, typ string, cells []cell) {
	t.Run("direct", func(t *testing.T) { checkCellCalls(t, typ, cells, "") })
	t.Run("through pointer", func(t *testing.T) { checkCellCalls(t, typ, cells, "row := &x") })
}

func checkCellCalls(t *testing.T, typ string, cells []cell, binding string) {
	root := "x"
	if binding != "" {
		root = "row"
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "cells.go")
	compiler := filepath.Join(testenv.GOROOT(t), "pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH, "compile")
	for _, debug := range []bool{false, true} {
		args := []string{"-complete", "-p", "cells", "-ownership", "-o", filepath.Join(dir, "cells.a")}
		if debug {
			args = append(args, "-N", "-l")
		}
		args = append(args, file)
		var accepted, rejected int
		for _, a := range cells {
			for _, b := range cells {
				for _, call := range []string{"read", "write"} {
					source := fmt.Sprintf(`package cells
func read(a, b *int) int { return *a + *b }
func write(a, b *int) int { *a += *b; return *a }
func use(n, m int) int {
	var x %s
	i, j := %s, %s
	_, _ = i, j
	%s
	p := &%s
	q := p
	r := q
	t := &%s
	u := t
	return %s(r, u)
}
`, typ, a.index, strings.ReplaceAll(b.index, "n", "m"),
						binding, root+a.expr, root+strings.ReplaceAll(b.expr, "i", "j"), call)
					if err := os.WriteFile(file, []byte(source), 0600); err != nil {
						t.Fatal(err)
					}
					out, err := testenv.Command(t, compiler, args...).CombinedOutput()
					if call == "read" || a.mask&b.mask == 0 {
						if err != nil {
							t.Fatalf("rejected disjoint or shared access: %v\n%s\n%s", err, source, out)
						}
						accepted++
					} else {
						if err == nil || strings.Count(string(out), "\n") != 1 || !strings.Contains(string(out), "overlapping exclusive borrows in call") {
							t.Fatalf("want overlap rejection: %v\n%s\n%s", err, source, out)
						}
						rejected++
					}
				}
			}
		}
		t.Logf("debug=%v: %d accepted, %d unsafe rejected", debug, accepted, rejected)
	}
}
