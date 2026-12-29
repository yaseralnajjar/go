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

// Compare a proof against both possible incoming headers. A guard can
// establish the original minimum, but a replacement on either path must
// be checked independently. Include offsets on the other header.
func FuzzEndWindows(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.endwindow", "endwindow")
	word := types.Types[types.TINT]
	slice := types.NewSlice(word)
	for _, mode := range []byte{0, 1, 2, 3, 4, 5, 6, 7} {
		f.Add(byte(3), byte(2), byte(1), byte(0), mode)
		f.Add(byte(1), byte(0), byte(1), byte(1), mode)
	}
	f.Fuzz(func(t *testing.T, minimum, low, high, replacement, mode byte) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			return x
		}
		a, b := local("a", slice), local("b", slice)
		length := func(x *ir.Name) ir.Node {
			n := ir.NewUnaryExpr(pos, ir.OLEN, x)
			n.SetType(word)
			return n
		}
		offset := func(x *ir.Name, k byte) ir.Node {
			n := ir.NewBinaryExpr(pos, ir.OSUB, length(x), indexInt(int64(k)))
			n.SetType(word)
			return n
		}
		guard := ir.NewBinaryExpr(pos, ir.OGE, length(a), indexInt(int64(minimum)))
		guard.SetType(types.Types[types.TBOOL])
		var body ir.Nodes
		if mode&1 != 0 {
			lit := ir.NewCompLitExpr(pos, ir.OSLICELIT, slice, nil)
			lit.Len = int64(replacement)
			body = append(body, ir.NewIfStmt(pos, local("choose", guard.Type()), ir.Nodes{ir.NewAssignStmt(pos, a, lit)}, nil))
		}
		base := a
		if mode&2 != 0 {
			base = b
		}
		var start ir.Node
		if mode&4 != 0 {
			start = offset(a, low)
		}
		cut := ir.NewSliceExpr(pos, ir.OSLICE, a, start, offset(base, high), nil)
		cut.SetType(slice)
		at := ir.NewIndexExpr(pos, a, offset(base, high))
		at.SetType(word)
		body = append(body, ir.NewAssignStmt(pos, local("out", slice), cut), ir.NewAssignStmt(pos, local("v", word), at))
		fn.Body = ir.Nodes{ir.NewIfStmt(pos, guard, body, nil)}
		c := countProofs{windows: make(lengthWindows)}
		c.recordUses(fn, nil)
		for _, size := range []int{int(minimum), int(minimum) + 1, int(replacement)} {
			if size < int(minimum) && mode&1 == 0 {
				continue
			}
			for _, other := range []int{0, 1, 256, 512} {
				n := size
				if base != a {
					n = other
				}
				left, right := 0, n-int(high)
				if start != nil {
					left = size - int(low)
				}
				if cut.Bounded() && (left < 0 || left > right || right > size) {
					t.Fatalf("proved [%d:%d] with length %d", left, right, size)
				}
				if at.Bounded() && (right < 0 || right >= size) {
					t.Fatalf("proved index %d with length %d", right, size)
				}
			}
		}
	})
}
