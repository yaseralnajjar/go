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

// Model one iteration forward, tracking only paths that have not yet
// shortened the slice. Each byte selects two independent branch arms.
// The compiler instead traces backwards from a synthetic backedge.
func FuzzWorkerTruncation(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("drain.test", "drain")
	f.Add(false, []byte{1, 9})
	f.Add(true, []byte{2})
	f.Add(false, []byte{1, 2})
	f.Add(false, []byte{4, 3})
	f.Fuzz(func(t *testing.T, post bool, branches []byte) {
		if len(branches) > 12 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("pop"), types.NewSignature(nil, nil, nil))
		x := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(types.Types[types.TINT]))
		x.Curfn, x.Class = fn, ir.PAUTO
		length := func() ir.Node { return ir.NewUnaryExpr(pos, ir.OLEN, x) }
		guard := ir.NewBinaryExpr(pos, ir.ONE, length(), ir.NewInt(pos, 0))
		loop := ir.NewForStmt(pos, nil, guard, nil, nil, false)
		cut := func() ir.Node {
			high := ir.NewBinaryExpr(pos, ir.OSUB, length(), ir.NewInt(pos, 1))
			v := ir.NewSliceExpr(pos, ir.OSLICE, x, nil, high, nil)
			v.SetBounded(true)
			return ir.NewAssignStmt(pos, x, v)
		}
		if post {
			loop.Post = cut()
		}
		valid, write, open := true, post, true
		arm := func(k byte) (ir.Nodes, bool) {
			switch k & 7 {
			case 0:
				return nil, true
			case 1:
				write = true
				return ir.Nodes{cut()}, false
			case 2:
				if open && !post {
					valid = false
				}
				return ir.Nodes{ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}, false
			case 3:
				return ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, false
			case 4:
				write = true
				return ir.Nodes{cut(), ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}, false
			case 5:
				valid = false
				return ir.Nodes{ir.NewAssignStmt(pos, x, x)}, false
			case 6:
				valid = false
				return ir.Nodes{ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x}, ir.Nodes{x})}, false
			default:
				valid = false
				v := cut().(*ir.AssignStmt)
				v.Y.(*ir.SliceExpr).SetBounded(false)
				return ir.Nodes{v}, false
			}
		}
		for _, b := range branches {
			left, l := arm(b)
			right, r := arm(b >> 3)
			loop.Body.Append(ir.NewIfStmt(pos, ir.NewBool(pos, true), left, right))
			open = open && (l || r)
		}
		want := valid && write && (post || !open)
		if boundedTruncation(fn, loop) != want {
			t.Fatalf("post %v, branches %v: want %v", post, branches, want)
		}
	})
}

// Model availability of a positive width forward. A guard must follow
// the last write on both arms of each branch before the common cut.
// The bounds proof is independent and can admit zero.
func FuzzSuffixProgress(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("suffix.test", "suffix")
	f.Add(false, []byte{9})
	f.Add(true, []byte{9, 2})
	f.Add(true, []byte{18, 17})
	f.Add(true, []byte{255, 67}) // Both arms break before a write to n.
	f.Fuzz(func(t *testing.T, post bool, branches []byte) {
		if len(branches) > 12 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("scan"), types.NewSignature(nil, nil, nil))
		param := func(name string, typ *types.Type) *ir.Name {
			v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			v.Curfn, v.Class = fn, ir.PPARAM
			return v
		}
		s := param("s", types.Types[types.TSTRING])
		n := param("n", types.Types[types.TINT])
		cond := ir.NewBinaryExpr(pos, ir.OGT, ir.NewUnaryExpr(pos, ir.OLEN, s), ir.NewInt(pos, 0))
		loop := ir.NewForStmt(pos, nil, cond, nil, nil, false)
		positive, reachable := false, true
		arm := func(k byte) (ir.Nodes, bool) {
			stop := ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}
			switch k & 7 {
			case 0:
				return nil, positive
			case 1:
				test := ir.NewBinaryExpr(pos, ir.OLE, n, ir.NewInt(pos, 0))
				return ir.Nodes{ir.NewIfStmt(pos, test, stop, nil)}, true
			case 2:
				test := ir.NewBinaryExpr(pos, ir.OLE, ir.NewInt(pos, 1), n)
				return ir.Nodes{ir.NewIfStmt(pos, test, nil, stop)}, true
			case 3:
				return ir.Nodes{ir.NewAssignOpStmt(pos, ir.OSUB, n, ir.NewInt(pos, 1))}, false
			case 4:
				return ir.Nodes{ir.NewAssignStmt(pos, n, ir.NewInt(pos, 0))}, false
			case 5:
				return ir.Nodes{ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{n}, ir.Nodes{ir.NewInt(pos, 0)})}, false
			case 6:
				test := ir.NewBinaryExpr(pos, ir.OLT, n, ir.NewInt(pos, 0))
				return ir.Nodes{ir.NewIfStmt(pos, test, stop, nil)}, positive
			default:
				return stop, true
			}
		}
		for _, b := range branches {
			left, l := arm(b)
			right, r := arm(b >> 3)
			loop.Body.Append(ir.NewIfStmt(pos, ir.NewBool(pos, true), left, right))
			// Case 7 breaks unconditionally. If both arms leave the
			// loop, later writes cannot reach the common cut.
			if b&7 == 7 && (b>>3)&7 == 7 {
				reachable = false
			}
			positive = l && r
		}
		suffix := ir.NewSliceExpr(pos, ir.OSLICESTR, s, n, nil, nil)
		suffix.SetBounded(true)
		cut := ir.NewAssignStmt(pos, s, suffix)
		if post {
			loop.Post = cut
		} else {
			loop.Body.Append(cut)
		}
		if got, want := boundedTruncation(fn, loop), !reachable || positive; got != want {
			t.Fatalf("post %v branches %v: progress = %t, want %t", post, branches, got, want)
		}
	})
}

// Model a sequence of cuts with a possible continue after each one.
// Every jump back to the header must have passed a positive cut. The
// bounded variable n may be zero, even when the string is nonempty.
func FuzzMixedCuts(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("mixed.test", "mixed")
	f.Add([]byte{0, 1})
	f.Add([]byte{1, 0})
	f.Add([]byte{4, 1})
	f.Add([]byte{0, 3, 4})
	f.Fuzz(func(t *testing.T, cuts []byte) {
		if len(cuts) == 0 || len(cuts) > 16 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("consume"), types.NewSignature(nil, nil, nil))
		s := ir.NewNameAt(pos, pkg.Lookup("s"), types.Types[types.TSTRING])
		n := ir.NewNameAt(pos, pkg.Lookup("n"), types.Types[types.TINT])
		s.Curfn, s.Class = fn, ir.PPARAM
		n.Curfn, n.Class = fn, ir.PPARAM
		cond := ir.NewBinaryExpr(pos, ir.OGT, ir.NewUnaryExpr(pos, ir.OLEN, s), ir.NewInt(pos, 0))
		loop := ir.NewForStmt(pos, nil, cond, nil, nil, false)
		progress, valid := false, true
		for _, code := range cuts {
			var low ir.Node = n
			if code&1 != 0 {
				low = ir.NewInt(pos, 1)
			}
			v := ir.NewSliceExpr(pos, ir.OSLICESTR, s, low, nil, nil)
			v.SetBounded(true)
			var step ir.Node = ir.NewAssignStmt(pos, s, v)
			if code&2 != 0 {
				step = ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{step}, nil)
			} else if code&1 != 0 {
				progress = true
			}
			loop.Body.Append(step)
			if code&4 != 0 {
				branch := ir.NewBranchStmt(pos, ir.OCONTINUE, nil)
				loop.Body.Append(ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{branch}, nil))
				valid = valid && progress
			}
		}
		if got, want := boundedTruncation(fn, loop), valid && progress; got != want {
			t.Fatalf("cuts %v: got %v, want %v", cuts, got, want)
		}
	})
}
