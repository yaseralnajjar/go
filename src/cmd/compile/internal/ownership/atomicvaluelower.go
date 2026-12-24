// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Preserve expression evaluation order. A comma-ok assertion uses
// both fields of a single load, even with concurrent replacement.
func (p *valuePlan) rewrite(fn *ir.Func, stmt ir.Node) ir.Node {
	var visit func(ir.Node) ir.Node
	lower := func(call *ir.CallExpr) ir.Node {
		pos := call.Pos()
		a := p.calls[call]
		layout := a.cell.layout
		var args ir.Nodes
		for _, v := range a.args {
			if v == nil {
				args = append(args, typecheck.Expr(ir.NewZero(pos, layout)))
				continue
			}
			fields := ir.Nodes{
				ir.NewStructKeyExpr(pos, layout.Field(0), visit(v)),
				ir.NewStructKeyExpr(pos, layout.Field(1), ir.NewBool(pos, true)),
			}
			args = append(args, typecheck.Expr(ir.NewCompLitExpr(pos, ir.OCOMPLIT, layout, fields)))
		}
		return typecheck.Call(pos, a.cell.method(a.op).Nname, args, false)
	}
	snapshot := func(n ir.Node) (ir.Node, *valueCell) {
		if x, ok := n.(*ir.Name); ok && p.saved[x] != nil {
			return x, p.saved[x]
		}
		if call, c := p.read(n); c != nil {
			if c.payload == nil {
				return nil, c
			}
			return lower(call), c
		}
		return nil, nil
	}
	visit = func(n ir.Node) ir.Node {
		switch v := n.(type) {
		case *ir.Name:
			if p.saved[v] != nil {
				reject(v, "saved atomic.Value result requires a checked assertion or nil comparison")
			}
		case *ir.AssignStmt:
			if x, ok := v.X.(*ir.Name); ok && p.saved[x] != nil {
				call, c := p.read(v.Y)
				if c != p.saved[x] || !(len(v.Init()) == 0 || v.Def && recordDecl(v, x)) {
					reject(v, "saved atomic.Value result requires another snapshot of the same cell")
				} else {
					v.Y = lower(call)
				}
				return v
			}
			if x, ok := v.X.(*ir.Name); ok && p.cells[x] != nil && v.Y == nil && recordDecl(v, x) {
				return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
			}
		case *ir.AssignListStmt:
			if v.Op() == ir.OAS2 && len(v.Rhs) == 2 && freshBindings(fn, v) {
				if test := guardedAssertion(fn, v); test != nil {
					if source, c := snapshot(test.X); c != nil {
						if c.payload == nil {
							v.Rhs = ir.Nodes{typecheck.Expr(ir.NewZero(v.Pos(), test.Type())), typecheck.Expr(ir.NewBool(v.Pos(), false))}
							return v
						}
						if len(c.channels) != 0 || !types.IdenticalStrict(c.payload, test.Type()) {
							reject(test, "atomic.Value comma-ok assertion requires a matching value payload")
							return v
						}
						as := ir.NewAssignStmt(v.Pos(), nil, source)
						slot := bindOwnerSlot(fn, as, c.layout)
						v.Rhs = ir.Nodes{versionPart(slot, 0), versionPart(slot, 1)}
						return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), ir.Nodes{typecheck.Stmt(as), v}))
					}
				}
			}
		case *ir.BinaryExpr:
			if source, c := snapshot(nilOperand(v)); c != nil {
				if source == nil {
					return typecheck.Expr(ir.NewBool(v.Pos(), v.Op() == ir.OEQ))
				}
				present := versionPart(source, 1)
				if v.Op() == ir.OEQ {
					return typecheck.Expr(ir.NewUnaryExpr(v.Pos(), ir.ONOT, present))
				}
				return present
			}
		case *ir.TypeAssertExpr:
			if v.Op() == ir.ODOTTYPE && len(v.Init()) == 0 && v.ITab == nil && v.Descriptor == nil && !v.UseNilPanic {
				source, c := snapshot(v.X)
				if c == nil {
					break
				}
				if c.payload == nil || !types.IdenticalStrict(c.payload, v.Type()) || !(c.present[v] || c.present[v.X]) {
					reject(v, "atomic.Value assertion requires the stored type and a published value on every incoming path")
					return n
				}
				result := versionPart(source, 0)
				if len(c.channels) != 0 {
					p.handles[result] = c
				}
				return result
			}
		case *ir.CallExpr:
			if a, ok := p.calls[v]; ok {
				if a.cell.payload == nil && n == stmt {
					return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
				}
				if a.op == "Store" || a.op == "CompareAndSwap" || n == stmt {
					return lower(v)
				}
				reject(v, "atomic.Value result requires a concrete assertion or nil comparison")
				return n
			}
		}
		if atomicValueType(n.Type()) || n.Type() != nil && n.Type().IsPtr() && atomicValueType(n.Type().Elem()) {
			reject(n, "atomic.Value requires a direct method on a stable variable")
			return n
		}
		ir.EditChildrenWithHidden(n, visit)
		return n
	}
	return visit(stmt)
}
