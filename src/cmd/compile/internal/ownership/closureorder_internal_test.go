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

// Compare the expression walker with all read/write pairs in one group
// of equalities. Each operand reads a boolean directly, passes it as an
// argument, takes its address, or calls a closure. A short circuit starts a new group.
func FuzzCaptureOrder(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("capture.order", "order")
	boolean := types.Types[types.TBOOL]
	field := types.NewField(pos, nil, boolean)
	sig := types.NewSignature(nil, []*types.Field{field}, []*types.Field{field})
	values := []*ir.Name{ir.NewNameAt(pos, pkg.Lookup("x"), boolean), ir.NewNameAt(pos, pkg.Lookup("y"), boolean)}
	calls := []*ir.Name{ir.NewNameAt(pos, pkg.Lookup("f"), sig), ir.NewNameAt(pos, pkg.Lookup("g"), sig)}
	address := ir.NewNameAt(pos, pkg.Lookup("address"), types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, types.NewPtr(boolean))}, []*types.Field{field}))
	id := ir.NewNameAt(pos, pkg.Lookup("id"), sig)
	writers := map[*ir.Name]capturePlaces{
		calls[0]: {whole(values[0]): true},
		calls[1]: {whole(values[1]): true},
	}
	for _, seed := range [][]byte{{0, 4}, {4, 0}, {2, 4}, {4, 2}, {4, 16}, {5, 0}, {6, 2, 5}, {1, 7}, {0, 8, 4}, {4, 32}, {32, 4, 0}, {4, 32, 4}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(len(data), 32)]
		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), types.NewSignature(nil, nil, nil))
		var expr, group ir.Node
		merge := func() {
			if expr == nil {
				expr = group
			} else {
				expr = ir.NewLogicalExpr(pos, ir.OANDAND, expr, group)
				expr.SetType(boolean)
			}
			group = nil
		}
		type effect struct {
			group, read, write int
			argument           bool
		}
		var ops []effect
		block := 0
		for _, b := range data {
			if b&16 != 0 && group != nil {
				merge()
				block++
			}
			i := int(b & 1)
			op := effect{block, i, -1, b&6 != 0}
			var next ir.Node = values[i]
			if b&32 != 0 {
				addr := ir.NewAddrExpr(pos, values[i])
				addr.SetType(types.NewPtr(boolean))
				next = ir.NewCallExpr(pos, ir.OCALLFUNC, address, ir.Nodes{addr})
				next.SetType(boolean)
				op.read = -1
			} else if op.argument {
				callee := id
				if b&4 != 0 {
					op.write = int(b >> 3 & 1)
					callee = calls[op.write]
					if b&2 == 0 {
						next = ir.NewBool(pos, true)
						op.read = -1
					}
				}
				next = ir.NewCallExpr(pos, ir.OCALLFUNC, callee, ir.Nodes{next})
				next.SetType(boolean)
			}
			ops = append(ops, op)
			if group == nil {
				group = next
			} else {
				group = ir.NewBinaryExpr(pos, ir.OEQ, group, next)
				group.SetType(boolean)
			}
		}
		if group != nil {
			merge()
			fn.Body = ir.Nodes{ir.NewIfStmt(pos, expr, nil, nil)}
		}
		want := false
		for i, r := range ops {
			for j, w := range ops {
				if i != j && r.group == w.group && r.read >= 0 && r.read == w.write && (!r.argument || i > j) {
					want = true
				}
			}
		}
		if got := unorderedCapture(fn, writers) != nil; got != want {
			t.Fatalf("operands %x: conflict %t, want %t", data, got, want)
		}
	})
}
