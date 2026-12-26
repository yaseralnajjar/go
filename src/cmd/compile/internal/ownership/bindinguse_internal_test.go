// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Model the uses by bit sets, independently of the IR traversal.
// Each declaration may have a value alone or a value and a status.
// Reads, writes, shadowed names and hidden operands can all occur
// between a declaration and a later candidate guard.
func FuzzFirstBindingTest(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{1, 0, 4, 0, 2, 1, 6, 2})
	f.Add([]byte{0, 0, 1, 0, 5, 2, 2, 1, 2, 4})
	f.Add([]byte{1, 0, 3, 1, 2, 3})
	pos := src.NoXPos
	pkg := types.NewPkg("test.binding", "binding")
	var names [8]*ir.Name
	for i := range names {
		// Distinct declarations of the same spelling are not aliases.
		names[i] = ir.NewNameAt(pos, pkg.Lookup("x"), types.Types[types.TBOOL])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64 {
			return
		}
		var body ir.Nodes
		var uses []byte
		var guards []bool
		var decl [4]ir.Node
		var at [4]int
		var mask [4]byte
		count := 0
		for i := 0; i+1 < len(data); i += 2 {
			op, bits := data[i]%7, data[i+1]
			var stmt ir.Node
			guard := false
			if op < 2 && count < len(decl) {
				stmt = ir.NewBlockStmt(pos, nil)
				decl[count] = stmt
				at[count] = len(body)
				mask[count] = (1 + 2*op) << (2 * count)
				count++
				bits = 0
			} else {
				var refs ir.Nodes
				for j, x := range names {
					if bits>>j&1 != 0 {
						var ref ir.Node = x
						if op == 4 || op == 6 {
							idx := ir.NewIndexExpr(pos, ir.NewInt(pos, 1), ir.NewInt(pos, 0))
							idx.RType = x
							ref = idx
						}
						if op == 3 {
							refs = append(refs, ir.NewAssignStmt(pos, x, ir.NewBool(pos, true)))
						} else {
							refs = append(refs, ir.NewAssignStmt(pos, ir.BlankNode, ref))
						}
					}
				}
				guard = op == 2 || op == 6
				if guard {
					stmt = ir.NewIfStmt(pos, ir.NewBool(pos, true), refs, nil)
				} else {
					stmt = ir.NewBlockStmt(pos, refs)
				}
			}
			body = append(body, stmt)
			uses = append(uses, bits)
			guards = append(guards, guard)
		}
		want := make(map[int]int)
		for i := range count {
			for j := at[i] + 1; j < len(body); j++ {
				if mask[i]&uses[j] == 0 {
					continue
				}
				if guards[j] {
					want[at[i]] = j
				}
				break
			}
		}
		got := firstBindingTests(body, func(n ir.Node) (*ir.Name, *ir.Name) {
			for i := range count {
				if decl[i] == n {
					if mask[i]>>(2*i) == 1 {
						return names[2*i], nil
					}
					return names[2*i], names[2*i+1]
				}
			}
			return nil, nil
		})
		if !maps.Equal(got, want) {
			t.Fatalf("tests = %v, want %v", got, want)
		}
	})
}
