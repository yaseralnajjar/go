// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A nonescaping struct whose identity is never observed needs no separate
// storage. Materialize its observed fields as independent locals. Each
// child allocation has a distinct entry even for recursive source types.
// The regular move, borrow and cleanup passes check the resulting locals.
type localRecord struct {
	birth    *ir.BlockStmt
	fields   map[*types.Field]*ir.Name
	children map[*types.Field]*localRecord
}

func newRecord(n ir.Node) *localRecord {
	return &localRecord{
		birth:    ir.NewBlockStmt(n.Pos(), nil),
		fields:   make(map[*types.Field]*ir.Name),
		children: make(map[*types.Field]*localRecord),
	}
}

func recordAllocation(x ir.Node) bool {
	if x == nil || x.Op() != ir.ONEW || len(x.Init()) != 0 || x.(*ir.UnaryExpr).X.Op() != ir.OTYPE {
		return false
	}
	t := x.Type().Elem()
	return t.IsStruct() && t.HasPointers() && !t.HasShape() && validOwnedBytes(t.Size())
}

type localRecords map[*ir.Name]*localRecord

func (records localRecords) receiver(x ir.Node) *localRecord {
	switch n := x.(type) {
	case *ir.Name:
		return records[n]
	case *ir.SelectorExpr:
		if p := records.parent(n); p != nil {
			return p.children[n.Selection]
		}
	}
	return nil
}

func (records localRecords) parent(n *ir.SelectorExpr) *localRecord {
	if n.Op() != ir.ODOTPTR || n.Selection == nil || len(n.Init()) != 0 {
		return nil
	}
	return records.receiver(n.X)
}

func lowerLocalRecords(fn *ir.Func) {
	if fn.IsClosure() || fn.Dupok() || fn.Type().HasShape() {
		return
	}
	var roots localRecords
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || !recordAllocation(as.Y) {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Curfn != fn || x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() {
			continue
		}
		if roots == nil {
			roots = make(localRecords)
		}
		roots[x] = newRecord(as)
	}
	if len(roots) == 0 {
		return
	}
	// A pointer receiver needs one addressable record across calls.
	// Keep those roots intact and let the scalar-field checker verify
	// their initializers and method bodies instead of splitting fields.
	ir.VisitList(fn.Body, func(n ir.Node) {
		call, ok := n.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC || call.Fun.Op() != ir.OMETHEXPR || len(call.Args) == 0 {
			return
		}
		if x, ok := call.Args[0].(*ir.Name); ok {
			delete(roots, x)
		}
	})
	if len(roots) == 0 {
		return
	}
	var edit func(ir.Node) ir.Node
	edit = func(node ir.Node) ir.Node {
		switch n := node.(type) {
		case *ir.Decl:
			if roots[n.X] != nil && len(n.Init()) == 0 {
				return ir.NewBlockStmt(n.Pos(), nil)
			}
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				if roots[v.Canonical()] != nil {
					reject(n, "a local record cannot be captured")
				}
			}
		case *ir.Name:
			if roots[n] != nil {
				reject(n, "a local record requires direct field access")
			}
			return n
		case *ir.SelectorExpr:
			if p := roots.parent(n); p != nil {
				f := n.Selection
				if p.fields[f] == nil && scalar(n.Type()) {
					slot := typecheck.TempAt(n.Pos(), fn, n.Type())
					p.birth.List.Append(typecheck.Stmt(ir.NewAssignStmt(n.Pos(), slot, nil)))
					p.fields[f] = slot
				}
				if slot := p.fields[f]; slot != nil {
					return slot
				}
				reject(n, "record field requires a dominating owner initialization")
				return n
			}
		}
		ir.EditChildrenWithHidden(node, edit)
		// A selector underneath & may now be a local variable. Reapply
		// the address-taken rule from ir.NewAddrExpr to the new slot.
		if addr, ok := node.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR {
			if x, ok := ir.OuterValue(addr.X).(*ir.Name); ok && x.Curfn == fn && x.Class == ir.PAUTO {
				x.SetAddrtaken(true)
			}
		}
		return node
	}
	// Only a top-level definition can establish a child. It dominates
	// every later use because checked bodies have no jumps to labels.
	for i, stmt := range fn.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			switch x := as.X.(type) {
			case *ir.Name:
				if p := roots[x]; p != nil && x.Defn == as {
					for _, init := range as.Init() {
						if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
							reject(init, "unsupported record initializer")
						}
					}
					fn.Body[i] = p.birth
					continue
				}
			case *ir.SelectorExpr:
				p := roots.parent(x)
				if p == nil || len(as.Init()) != 0 || as.Def {
					break
				}
				f := x.Selection
				if recordAllocation(as.Y) && p.children[f] == nil {
					child := newRecord(as)
					p.children[f] = child
					fn.Body[i] = child.birth
					continue
				}
				if pointer(x.Type()) && p.fields[f] == nil {
					p.fields[f] = bindOwnerSlot(fn, as, x.Type())
				}
			}
		}
		fn.Body[i] = edit(stmt)
	}
}

// A pointer-free composite literal has no independent drop obligation.
// Check its value expressions in source order, including keyed and nested
// fields. Array keys are compile-time indices, never runtime expressions.
func (c *checker) plainLiteral(n ir.Node) bool {
	lit, ok := n.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || !plain(lit.Type()) {
		return false
	}
	for _, v := range lit.List {
		switch kv := v.(type) {
		case *ir.KeyExpr:
			if len(kv.Init()) != 0 || kv.Key.Op() != ir.OLITERAL || len(kv.Key.Init()) != 0 {
				reject(kv, "expected a constant array index")
				continue
			}
			v = kv.Value
		case *ir.StructKeyExpr:
			if len(kv.Init()) != 0 {
				reject(kv, "unsupported field initializer")
				continue
			}
			v = kv.Value
		}
		if !c.plainLiteral(v) {
			c.value(v)
		}
	}
	return true
}
