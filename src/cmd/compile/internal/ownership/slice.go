// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"go/constant"
)

// Only slices with a self-append need a record. Discover them before
// visiting declarations so every control-flow exit sees the same cleanup.
func growingSlices(fn *ir.Func) map[*ir.Name]*ir.Name {
	var result map[*ir.Name]*ir.Name
	ir.VisitList(fn.Body, func(node ir.Node) {
		as, ok := node.(*ir.AssignStmt)
		if !ok {
			return
		}
		p, ok := as.X.(*ir.Name)
		call, appendCall := as.Y.(*ir.CallExpr)
		if ok && p.Class == ir.PAUTO && !p.IsClosureVar() && p.Curfn == fn && appendCall &&
			call.Op() == ir.OAPPEND && len(call.Args) > 0 && call.Args[0] == p {
			if result == nil {
				result = make(map[*ir.Name]*ir.Name)
			}
			result[p] = nil
		}
	})
	return result
}

func (c *checker) sliceAssign(n *ir.AssignStmt, allowOwner bool) ir.Node {
	p, ok := n.X.(*ir.Name)
	if !allowOwner || !ok || p.Class != ir.PAUTO || p.IsClosureVar() || p.Curfn != c.fn {
		reject(n, "slice assignment requires a local owner")
		return n
	}
	if source, ok := c.reborrows[p]; ok && p.Defn == n {
		l := source
		e := c.extents[l.root]
		if call, ok := n.Y.(*ir.CallExpr); ok && viewSource(call) == l.root {
			c.checkedCall(call, false)
			fn := directTarget(call)
			bounds := typecheck.Target.OwnershipSummaries[fn].View
			pkg := typecheck.Target
			if pkg.OwnershipViews == nil {
				pkg.OwnershipViews = make(map[*ir.CallExpr]ir.OwnershipViewCall)
			}
			pkg.OwnershipViews[call] = ir.OwnershipViewCall{
				Caller: c.fn, Callee: fn, Def: n, Source: l.root, Destination: p, Bounds: bounds,
			}
			l, e = projectView(l, e, bounds)
		} else {
			l = c.borrow(n.Y)
			if slice, ok := n.Y.(*ir.SliceExpr); ok {
				e = c.viewExtent(slice)
			}
		}
		if l.root != source.root || c.live[l.root] == 0 {
			reject(n, "slice view requires a live backing owner")
			return n
		}
		// Keep the capacity interval, not just the length. Calls through
		// this view must conflict with overlapping calls through its root.
		c.setExtent(p, e)
		c.reborrows[p] = l
		c.borrowRoots[p] = l.root
		c.bindings = append(c.bindings, p)
		return n
	}
	// A prefix keeps both the allocation base and the original capacity.
	// Do not change the drop record, even when the new length is zero.
	if v, ok := n.Y.(*ir.SliceExpr); ok && v.X == p && v.Op() == ir.OSLICE && v.Max == nil &&
		len(v.Init()) == 0 && (v.Low == nil || len(v.Low.Init()) == 0 && ir.IsZero(v.Low)) &&
		v.High != nil && len(v.High.Init()) == 0 && c.live[p] > 0 && c.frame[p] == nil && c.borrowRoots[p] == nil {
		e := c.extents[p]
		hi := bound(v.High, -1)
		if hi >= 0 && hi <= e.length || fromEnd(v.High, p, e.length) {
			v.SetBounded(true)
			// Nested statements can be skipped. Never publish a stronger
			// length bound to a sibling or to a later iteration.
			e.length = 0
			if c.depth == 1 && hi > 0 {
				e.length = hi
			}
			c.setExtent(p, e)
			return n
		}
		reject(n, "slice truncation requires a proven prefix of the current length")
		return n
	}
	if call, ok := n.Y.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC {
		c.adoptFixed(n, p, call, allowOwner)
		return n
	}
	if call, ok := n.Y.(*ir.CallExpr); ok && call.Op() == ir.OAPPEND {
		record := c.growing[p]
		if record == nil || c.live[p] <= 0 || call.Args[0] != p || call.IsDDD ||
			!scalar(p.Type().Elem()) || len(call.Init()) != 0 {
			reject(n, "append requires a local owner and individual scalar elements")
			return n
		}
		if c.pinned[p] {
			reject(n, "cannot grow a slice borrowed by defer")
			return n
		}
		for _, loop := range c.loops {
			if loop.rangeRoot == p {
				reject(n, "cannot grow a slice borrowed by range")
				return n
			}
		}
		for _, arg := range call.Args[1:] {
			c.value(arg)
		}
		if typecheck.Target.OwnershipAppends == nil {
			typecheck.Target.OwnershipAppends = make(map[*ir.CallExpr]*ir.Name)
		}
		c.extend(p, len(call.Args)-1)
		typecheck.Target.OwnershipAppends[call] = record
		return n
	}
	// var s []T has an implicit zero assignment with no RHS.
	fresh := n.Y == nil && p.Defn == nil
	if n.Y != nil && p.Defn == n && len(n.Y.Init()) == 0 {
		m, ok := n.Y.(*ir.MakeExpr)
		fresh = ir.IsNil(n.Y) || ok && m.Op() == ir.OMAKESLICE && ir.IsConst(m.Len, constant.Int) &&
			(m.Cap == nil || ir.IsConst(m.Cap, constant.Int))
	}
	if !fresh || c.live[p] != 0 {
		reject(n, "local slice requires a fresh constant-size make or nil declaration")
		return n
	}
	c.declare(p)
	if m, ok := n.Y.(*ir.MakeExpr); ok {
		length := bound(m.Len, 0)
		c.setExtent(p, extent{length, bound(m.Cap, length)})
	}
	if _, grows := c.growing[p]; !grows {
		return n
	}

	pos := n.Pos()
	record := c.sliceRecord(p)
	c.heap = append(c.heap, p)
	if c.frame != nil {
		// Keep the zeroing attached to the declaration on every loop entry.
		n.SetInit(append(n.Init(), typecheck.Stmt(ir.NewAssignStmt(pos, record, nil))))
		return n
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{n, ir.NewAssignStmt(pos, record, nil)}))
}

// Layout shared with runtime.ownershipSliceStorage. A nil base means
// that the compiler supplied the initial backing array, if any.
func (c *checker) sliceRecord(p *ir.Name) *ir.Name {
	pos := p.Pos()
	t := types.NewStruct([]*types.Field{
		types.NewField(pos, typecheck.Lookup(".base"), types.NewPtr(types.Types[types.TUINT8])),
		types.NewField(pos, typecheck.Lookup(".bytes"), types.Types[types.TUINTPTR]),
	})
	record := typecheck.TempAt(pos, c.fn, t)
	record.SetAddrtaken(true)
	record.SetNonMergeable(true)
	c.growing[p] = record
	return record
}

// Seed the same record used by subsequent growth with the full allocation
// obtained from the factory. The slice length may be zero.
func adoptStorage(p, record *ir.Name, bytes int64) ir.Node {
	pos := p.Pos()
	base := typecheck.DotField(pos, record, 0)
	size := typecheck.DotField(pos, record, 1)
	addr := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OSPTR, p))
	return typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{base, size},
		ir.Nodes{typecheck.ConvNop(addr, base.Type()), ir.NewUintptr(pos, bytes)}))
}

func dropSlice(pos src.XPos, record *ir.Name) ir.Node {
	base := typecheck.DotField(pos, record, 0)
	size := typecheck.DotField(pos, record, 1)
	live := ir.NewBinaryExpr(pos, ir.ONE, base, ir.NewNilExpr(pos, base.Type()))
	free := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFree", base.Type().Elem()), []ir.Node{base, size}, false)
	return typecheck.Stmt(ir.NewIfStmt(pos, live, ir.Nodes{free}, nil))
}
