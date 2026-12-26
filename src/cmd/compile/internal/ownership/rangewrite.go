// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
)

// Two passes over the same immutable elements can share a bound even
// when the output width depends on the value, not just on the length.
// A pass contributes len(src) or zero initially, then reserves additional
// slots per element. The writer starts at zero and may use fewer slots.
func (windows lengthWindows) rangeWrites(fn *ir.Func) {
	for i := 2; i+2 < len(fn.Body); i++ {
		as, ok := fn.Body[i].(*ir.AssignStmt)
		if !ok || !as.Def || !declarationsOnly(as.Init()) {
			continue
		}
		m, ok := as.Y.(*ir.MakeExpr)
		if !ok || m.Cap != nil {
			continue
		}
		dst, ok := as.X.(*ir.Name)
		if !ok || dst.Class != ir.PAUTO || dst.Addrtaken() || dst.IsClosureVar() {
			continue
		}
		count, ok := fn.Body[i-1].(*ir.RangeStmt)
		if !ok || !valuePass(count) {
			continue
		}
		write, ok := fn.Body[i+2].(*ir.RangeStmt)
		if !ok || !valuePass(write) || write.X != count.X {
			continue
		}
		cursor, ok := m.Len.(*ir.Name)
		if !ok {
			continue
		}
		init, ok := fn.Body[i-2].(*ir.AssignStmt)
		if !ok || init.X != cursor || !declarationsOnly(init.Init()) {
			continue
		}
		var base int64
		if v, ok := init.Y.(*ir.UnaryExpr); ok && v.Op() == ir.OLEN && v.X == count.X && len(v.Init()) == 0 {
			base = 1
		} else if init.Y != nil && !integerLiteral(init.Y, 0) {
			continue
		}
		reset, ok := fn.Body[i+1].(*ir.AssignStmt)
		if !ok || reset.X != cursor || reset.Y == nil || !integerLiteral(reset.Y, 0) || len(reset.Init()) != 0 {
			continue
		}
		if !rangeCountSize(fn, as, m) || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
			continue
		}

		stores := make(map[*ir.IndexExpr]bool)
		if !allPartitions(func(p *intPartition) bool {
			extra := p.width(count, cursor, nil, nil)
			used := p.width(write, cursor, dst, stores)
			return extra >= 0 && used >= 0 && used <= base+extra
		}) {
			continue
		}
		for store := range stores {
			store.SetBounded(true)
		}
		if i+3 < len(fn.Body) {
			windows.rangePrefix(fn.Body[i+3], dst, cursor)
		}
	}
}

// The final cursor bounds the visible prefix. Only use it before
// another expression can modify the count or the destination header.
func (windows lengthWindows) rangePrefix(stmt ir.Node, dst, cursor *ir.Name) {
	value := singleReturn(stmt)
	if as, ok := stmt.(*ir.AssignStmt); ok && declarationsOnly(as.Init()) {
		if _, ok := as.X.(*ir.Name); ok {
			value = as.Y
		}
	}
	s, ok := value.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE || len(s.Init()) != 0 || s.X != dst || s.Low != nil || s.High != cursor || s.Max != nil {
		return
	}
	s.SetBounded(true)
	windows[s] = dst
}

func valuePass(loop *ir.RangeStmt) bool {
	src, ok := loop.X.(*ir.Name)
	if !ok || src.Class != ir.PAUTO && src.Class != ir.PPARAM || src.Addrtaken() || src.IsClosureVar() || !view(src.Type()) {
		return false
	}
	v, ok := loop.Value.(*ir.Name)
	if !ok || !loop.Def || !ir.IsBlank(loop.Key) || !declarationsOnly(loop.Init()) || v.Addrtaken() || v.IsClosureVar() {
		return false
	}
	t := v.Type()
	return t == src.Type().Elem() && t.IsInteger() && (!t.IsUnsigned() || t.Size() < 8)
}

// Every store must fit inside the space consumed by this iteration,
// including on the final element. No cursor or element changes are
// permitted except for the terminal constant increment.
func (p *intPartition) width(loop *ir.RangeStmt, cursor, dst *ir.Name, stores map[*ir.IndexExpr]bool) int64 {
	x := loop.Value.(*ir.Name)
	body := loop.Body
	last := int64(-1)
	for len(body) > 0 {
		stmt := body[0]
		body = body[1:]
		switch s := stmt.(type) {
		case *ir.IfStmt, *ir.SwitchStmt:
			if len(body) != 0 {
				return -1
			}
			arm, ok := p.branch(s, x, true)
			if !ok {
				return -1
			}
			body = arm
		case *ir.AssignOpStmt:
			if len(body) != 0 || s.X != cursor || s.AsOp != ir.OADD || len(s.Init()) != 0 || len(s.Y.Init()) != 0 {
				return -1
			}
			n := bound(s.Y, -1)
			if n <= last || n > maxOwnedBytes {
				return -1
			}
			return n
		case *ir.AssignStmt:
			index, ok := s.X.(*ir.IndexExpr)
			if !ok || dst == nil || index.X != dst || len(index.Init()) != 0 || len(s.Init()) != 0 || !scanArithmetic(s.Y, cursor, x) {
				return -1
			}
			offset := scanOffset(index.Index, cursor)
			if offset < 0 {
				return -1
			}
			last = max(last, offset)
			stores[index] = true
		case *ir.AssignListStmt:
			if !scanArithmetic(s, cursor, x) {
				return -1
			}
		default:
			return -1
		}
	}
	if last >= 0 {
		return -1
	}
	return 0
}

// Permit scalar temporaries (including tuple results) without allowing
// any alias through which either pass could change the source array.
// Leaf arithmetic calls cannot observe or modify caller storage.
func scanArithmetic(n ir.Node, cursor, x *ir.Name) bool {
	return !ir.Any(n, func(v ir.Node) bool {
		if writesIndex(v, cursor, x) {
			return true
		}
		switch v.Op() {
		case ir.ONAME:
			a := v.(*ir.Name)
			switch a.Class {
			case ir.PFUNC:
				return false
			case ir.PAUTO, ir.PPARAM, ir.PPARAMOUT:
				return a.Type() == nil || !a.Type().IsInteger() || a.IsClosureVar() || a.Addrtaken()
			}
			return true
		case ir.OCALLFUNC:
			fn := directTarget(v)
			return cursor == nil || !scanLeaf(fn) || !scanArithmetic(fn, nil, nil)
		case ir.ODCLFUNC, ir.OIF, ir.ORETURN, ir.OASOP:
			return cursor != nil
		case ir.ODCL, ir.OAS2, ir.OAS2FUNC, ir.OLITERAL, ir.OCONV, ir.OCONVNOP,
			ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OANDNOT, ir.OOR, ir.OXOR, ir.ONEG, ir.OBITNOT,
			ir.OLSH, ir.ORSH, ir.OANDAND, ir.OOROR:
			return false
		}
		return !v.Op().IsCmp()
	})
}
