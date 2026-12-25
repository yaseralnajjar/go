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

// Check every pair of sources against the concrete lengths of two
// buffers. Saving p[i:] before i or p changes must not prove a bound
// relative to the new value, even if the name of the window survives.
func TestCopyStepWindows(t *testing.T) {
	initReleaseTestTypes()
	for _, change := range []string{"none", "cursor", "header", "window", "count"} {
		for left := range 3 {
			for right := range 3 {
				bounded := copyStepBounded(change, left, right)
				if change == "none" && (left != 2 || right != 2) && !bounded {
					t.Errorf("lost bound for copy(%d, %d)", left, right)
				}
				if !bounded {
					continue
				}
				checkCopyStep(t, change, left, right)

			}
		}
	}
}

func copyStepBounded(change string, left, right int) bool {
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.copystep", "copystep")
	word := types.Types[types.TINT]
	buf := types.NewSlice(word)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
	local := func(s string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), typ)
		x.Curfn, x.Class = fn, ir.PAUTO
		fn.Dcl = append(fn.Dcl, x)
		return x
	}
	p, q := local("p", buf), local("q", buf)
	p.Class, q.Class = ir.PPARAM, ir.PPARAM
	i, n, saved := local("i", word), local("n", word), local("saved", buf)
	set := func(x, y ir.Node) { fn.Body.Append(ir.NewAssignStmt(pos, x, y)) }
	tail := func(x *ir.Name) *ir.SliceExpr {
		s := ir.NewSliceExpr(pos, ir.OSLICE, x, i, nil, nil)
		s.SetType(buf)
		return s
	}
	set(i, indexInt(0))
	set(saved, tail(p))
	switch change {
	case "cursor":
		set(i, indexInt(1))
	case "header":
		set(p, q)
	case "window":
		set(saved, q)
	}
	arg := func(which int) ir.Node {
		switch which {
		case 0:
			return saved
		case 1:
			return tail(p)
		default:
			return q
		}
	}
	cp := ir.NewBinaryExpr(pos, ir.OCOPY, arg(left), arg(right))
	cp.SetType(word)
	set(n, cp)
	if change == "count" {
		set(n, indexInt(4))
	}
	fn.Body.Append(ir.NewAssignOpStmt(pos, ir.OADD, i, n))
	use := tail(p)
	set(local("out", buf), use)
	countProofs{windows: make(lengthWindows)}.recordUses(fn, nil)
	return use.Bounded()
}

func checkCopyStep(t *testing.T, change string, left, right int) {
	t.Helper()
	for a := 1; a <= 3; a++ {
		for b := 1; b <= 3; b++ {
			p, saved, i := a, a, 0
			switch change {
			case "cursor":
				i = 1
			case "header":
				p = b
			case "window":
				saved = b
			}
			lengths := [...]int{saved, p - i, b}
			n := min(lengths[left], lengths[right])
			if change == "count" {
				n = 4
			}
			if i+n > p {
				t.Fatalf("%s, copy(%d, %d), lengths %d and %d: %d + %d exceeds %d", change, left, right, a, b, i, n, p)
			}
		}
	}
}
