// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func (p *valuePlan) lower(call *ir.CallExpr, visit func(ir.Node) ir.Node) ir.Node {
	pos := call.Pos()
	a := p.calls[call]
	layout := a.cell.layout
	if layout.IsPtr() {
		// Preserve the operation as a single node until version analysis.
		// Its arguments now carry their concrete types, just as in a
		// direct atomic.Pointer call.
		for i, arg := range a.args {
			if arg == nil {
				reject(call, "atomic.Value pointer comparison requires a published snapshot")
				return call
			}
			call.Args[i+1] = visit(arg)
		}
		if a.op == "Load" || a.op == "Swap" {
			call.SetType(layout)
		}
		p.pointers[call] = layout
		return call
	}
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

func (p *valuePlan) snapshot(n ir.Node, visit func(ir.Node) ir.Node) (ir.Node, *valueCell) {
	if x, ok := n.(*ir.Name); ok && p.saved[x] != nil {
		return x, p.saved[x]
	}
	if call, c := p.read(n); c != nil {
		if c.payload == nil {
			return nil, c
		}
		return p.lower(call, visit), c
	}
	return nil, nil
}

// Read an encoded record or error only through a projection of the
// asserted type. A saved projection always refers to its original load.
func (p *valuePlan) projection(n ir.Node, visit func(ir.Node) ir.Node) (ir.Node, *valueCell) {
	if x, ok := n.(*ir.Name); ok {
		if s := p.projections[x]; s.cell != nil {
			return s.slot, s.cell
		}
		return nil, nil
	}
	test, ok := n.(*ir.TypeAssertExpr)
	if !ok || !snapshotAssertion(test) {
		return nil, nil
	}
	_, c := p.read(test.X)
	if x, ok := test.X.(*ir.Name); ok {
		c = p.saved[x]
	}
	if c == nil || c.text == nil || !(c.present[test] || c.present[test.X]) {
		return nil, nil
	}
	if c.factory != nil {
		if test.Type() != types.ErrorType {
			return nil, nil
		}
	} else if !test.Type().IsStruct() || !types.IdenticalStrict(c.payload, test.Type()) {
		return nil, nil
	}
	source, _ := p.snapshot(test.X, visit)
	return versionPart(source, 0), c
}

// Preserve expression evaluation order. A comma-ok assertion uses
// both fields of a single load, even with concurrent replacement.
func (p *valuePlan) rewrite(fn *ir.Func, stmt ir.Node) ir.Node {
	var visit func(ir.Node) ir.Node
	visit = func(n ir.Node) ir.Node {
		if len(p.projections) != 0 {
			storageTargets(n, func(dst ir.Node) {
				if x, ok := ir.OuterValue(dst).(*ir.Name); ok && p.projections[x].cell != nil {
					reject(dst, "atomic.Value projection must remain immutable")
				}
			})
		}
		switch v := n.(type) {
		case *ir.Name:
			if p.saved[v] != nil {
				reject(v, "saved atomic.Value result requires a checked assertion or nil comparison")
			}
		case *ir.SelectorExpr:
			if v.Op() == ir.ODOT && len(v.Init()) == 0 && v.Prealloc == nil {
				if src, c := p.projection(v.X, visit); c != nil && c.factory == nil {
					i := slices.Index(v.X.Type().Fields(), v.Selection)
					if i < 0 {
						reject(v, "atomic.Value requires a declared snapshot field")
						return n
					}
					return c.text.decode(versionPart(src, i), v.Type())
				}
			}
		case *ir.AssignStmt:
			if x := recordLocal(fn, v); x != nil && v.Def && recordDecl(v, x) && x.Defn == v {
				if src, c := p.projection(v.Y, visit); c != nil {
					if ir.Reassigned(x) {
						reject(x, "atomic.Value projection must remain immutable")
						return n
					}
					as := ir.NewAssignStmt(v.Pos(), nil, src)
					slot := bindOwnerSlot(fn, as, c.text.layout)
					p.projections[x] = snapshotProjection{slot, c}
					return typecheck.Stmt(as)
				}
			}
			if x, ok := v.X.(*ir.Name); ok && p.saved[x] != nil {
				call, c := p.read(v.Y)
				if c != p.saved[x] || !(len(v.Init()) == 0 || v.Def && recordDecl(v, x)) {
					reject(v, "saved atomic.Value result requires another snapshot of the same cell")
				} else {
					v.Y = p.lower(call, visit)
				}
				return v
			}
			if x, ok := v.X.(*ir.Name); ok && p.cells[x] != nil && v.Y == nil && recordDecl(v, x) {
				return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
			}
		case *ir.AssignListStmt:
			if v.Op() == ir.OAS2 && len(v.Rhs) == 2 && freshBindings(fn, v) {
				if test := guardedAssertion(fn, v); test != nil {
					if source, c := p.snapshot(test.X, visit); c != nil {
						if c.payload == nil {
							v.Rhs = ir.Nodes{typecheck.Expr(ir.NewZero(v.Pos(), test.Type())), typecheck.Expr(ir.NewBool(v.Pos(), false))}
							return v
						}
						if c.factory != nil || c.text != nil && c.payload.IsStruct() || c.layout.IsPtr() || len(c.channels) != 0 || !types.IdenticalStrict(c.payload, test.Type()) {
							reject(test, "atomic.Value comma-ok assertion requires a matching value payload")
							return v
						}
						as := ir.NewAssignStmt(v.Pos(), nil, source)
						slot := bindOwnerSlot(fn, as, c.layout)
						value := versionPart(slot, 0)
						if c.text != nil {
							value = c.text.decode(value, c.payload)
						}
						v.Rhs = ir.Nodes{value, versionPart(slot, 1)}
						return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), ir.Nodes{typecheck.Stmt(as), v}))
					}
				}
			}
		case *ir.BinaryExpr:
			if source, c := p.snapshot(nilOperand(v), visit); c != nil {
				if source == nil {
					return typecheck.Expr(ir.NewBool(v.Pos(), v.Op() == ir.OEQ))
				}
				if c.layout.IsPtr() {
					reject(v, "atomic.Value pointer result requires a concrete assertion")
					return n
				}
				present := versionPart(source, 1)
				if v.Op() == ir.OEQ {
					return typecheck.Expr(ir.NewUnaryExpr(v.Pos(), ir.ONOT, present))
				}
				return present
			}
		case *ir.TypeAssertExpr:
			if snapshotAssertion(v) {
				source, c := p.snapshot(v.X, visit)
				if c == nil {
					break
				}
				if c.payload == nil || c.factory != nil || !types.IdenticalStrict(c.payload, v.Type()) || !(c.present[v] || c.present[v.X]) {
					reject(v, "atomic.Value assertion requires the stored type and a published value on every incoming path")
					return n
				}
				if c.layout.IsPtr() {
					return source
				}
				result := versionPart(source, 0)
				if c.text != nil {
					if !c.payload.IsString() {
						reject(n, "atomic.Value text record requires a field or a local snapshot")
						return n
					}
					return c.text.decode(result, c.payload)
				}
				if len(c.channels) != 0 {
					p.handles[result] = c.channels
				}
				return result
			}
		case *ir.CallExpr:
			if v.Op() == ir.OCALLINTER && !v.GoDefer && len(v.KeepAlive) == 0 && len(v.Args) == 0 {
				if sel, ok := v.Fun.(*ir.SelectorExpr); ok && sel.Sel.Name == "Error" && sel.X.Type() == types.ErrorType && len(sel.Init()) == 0 {
					if src, c := p.projection(immediateReceiver(v, sel.X), visit); c != nil && c.factory != nil {
						return c.text.decode(src, types.Types[types.TSTRING])
					}
				}
			}
			if a, ok := p.calls[v]; ok {
				if a.cell.payload == nil && n == stmt {
					return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
				}
				if a.op == "Store" || a.op == "CompareAndSwap" || n == stmt {
					return p.lower(v, visit)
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
