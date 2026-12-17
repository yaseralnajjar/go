// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A scalar write through the root conflicts exactly when some alias
// bound before the write is read after it. Check this directly by
// numbering the writes and recording each alias's original generation.
func FuzzSharedCopies(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.sharedcopies", "sharedcopies")
	word := types.Types[types.TINT]
	f.Add([]byte{0, 0, 1, 2})
	f.Add([]byte{0, 1, 255, 0, 2})
	f.Add([]byte{0, 0, 2, 255, 1})
	f.Add([]byte{0, 0, 0, 3, 2, 1, 255})
	f.Fuzz(func(t *testing.T, data []byte) {
		const limit = 12
		// Keep the original owner live through a chain of up to three
		// copies. Every sibling must still resolve to that same owner.
		depth := len(data) % 4
		fn := pointerChain(pkg, depth+limit)
		decls := fn.Body[depth:]
		fn.Body = fn.Body[:depth:depth]
		root := fn.Dcl[depth]
		read := func(x *ir.Name) {
			load := ir.NewStarExpr(pos, x)
			load.SetType(word)
			fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, load))
		}
		var saved [limit + 1]int
		var used [limit + 1]bool
		n, version := 0, 0
		valid := true
		for _, b := range data[:min(len(data), 64)] {
			switch {
			case b == 255:
				place := ir.NewStarExpr(pos, root)
				place.SetType(word)
				fn.Body.Append(ir.NewAssignStmt(pos, place, ir.NewInt(pos, 1)))
				version++
			case (b == 0 || n == 0) && n < limit:
				as := decls[n].(*ir.AssignStmt)
				as.Y = root
				fn.Body.Append(as)
				n++
				saved[n] = version
			default:
				i := 1 + (int(b)+n-1)%n
				read(fn.Dcl[depth+i])
				used[i] = true
				valid = valid && saved[i] == version
			}
		}
		for i := 1; i <= n; i++ {
			if !used[i] {
				read(fn.Dcl[depth+i])
				valid = valid && saved[i] == version
			}
		}
		read(root)
		if depth != 0 {
			read(fn.Dcl[0])
		}
		fn.Dcl = fn.Dcl[:depth+n+1]
		ck := checker{fn: fn}
		loans := ck.inferReborrows()
		all := true
		for _, x := range fn.Dcl[1:] {
			all = all && loans[x] == whole(fn.Dcl[0])
		}
		if all != valid {
			t.Fatalf("schedule %x: inferred all loans %t, want %t", data, all, valid)
		}
	})
}
