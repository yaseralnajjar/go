// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Each direct field and constant array index has its own move path.
// A nil field denotes an array element. No table is sized by the source
// array length: only projections that occur in the IR need storage.
type recordKey struct {
	field *types.Field
	index int64
}

// A nonescaping record whose identity is never observed can be split
// into locals. A child record has its own field table even for recursive
// source types. The regular move, borrow and cleanup passes check leaves.
type localRecord struct {
	birth    *ir.BlockStmt
	fields   map[recordKey]*ir.Name
	children map[recordKey]*localRecord
}

func newRecord(birth *ir.BlockStmt) *localRecord {
	return &localRecord{birth: birth, fields: make(map[recordKey]*ir.Name), children: make(map[recordKey]*localRecord)}
}

func recordType(t *types.Type) bool {
	if t == nil || !(t.IsStruct() || t.IsArray()) || !t.HasPointers() || t.HasShape() || !validOwnedBytes(t.Size()) {
		return false
	}
	// Leave arrays of other reference types to their own checkers.
	for t.IsArray() {
		t = t.Elem()
	}
	return t.IsStruct() || t.IsPtr()
}

func recordAllocation(x ir.Node) bool {
	if x == nil || len(x.Init()) != 0 || x.Type() == nil || !x.Type().IsPtr() || !recordType(x.Type().Elem()) {
		return false
	}
	switch x.Op() {
	case ir.ONEW:
		return x.(*ir.UnaryExpr).X.Op() == ir.OTYPE
	case ir.OPTRLIT:
		_, ok := x.(*ir.AddrExpr).X.(*ir.CompLitExpr)
		return ok
	}
	return false
}

type localRecords map[*ir.Name]*localRecord

func (records localRecords) receiver(x ir.Node) *localRecord {
	if len(x.Init()) != 0 {
		return nil
	}
	if star, ok := x.(*ir.StarExpr); ok && star.Op() == ir.ODEREF {
		x = star.X
		if len(x.Init()) != 0 {
			return nil
		}
	}
	if n, ok := x.(*ir.Name); ok {
		return records[n]
	}
	if p, key := records.parent(x); p != nil {
		// An inline aggregate is born with its parent. A pointer
		// edge instead requires an explicit, dominating allocation.
		if p.children[key] == nil && recordType(x.Type()) {
			p.children[key] = newRecord(p.birth)
		}
		return p.children[key]
	}
	return nil
}

func (records localRecords) parent(x ir.Node) (*localRecord, recordKey) {
	if len(x.Init()) == 0 {
		switch n := x.(type) {
		case *ir.SelectorExpr:
			if (n.Op() == ir.ODOT || n.Op() == ir.ODOTPTR) && n.Selection != nil && n.Prealloc == nil {
				return records.receiver(n.X), recordKey{field: n.Selection}
			}
		case *ir.IndexExpr:
			if n.Op() == ir.OINDEX && n.X.Type().IsArray() && n.RType == nil && n.Index.Op() == ir.OLITERAL && len(n.Index.Init()) == 0 {
				if i := bound(n.Index, -1); i >= 0 && i < n.X.Type().NumElem() {
					return records.receiver(n.X), recordKey{index: i}
				}
			}
		}
	}
	return nil, recordKey{}
}

func recordDefinition(fn *ir.Func, as *ir.AssignStmt) *ir.Name {
	x, ok := as.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
		return nil
	}
	if as.Def && x.Defn == as && recordAllocation(as.Y) {
		return x
	}
	if !recordType(x.Type()) || len(as.Init()) != 1 {
		return nil
	}
	d, ok := as.Init()[0].(*ir.Decl)
	if !ok || d.X != x || len(d.Init()) != 0 {
		return nil
	}
	if as.Y == nil || as.Def && x.Defn == as && (as.Y.Op() == ir.OSTRUCTLIT || as.Y.Op() == ir.OARRAYLIT) {
		return x
	}
	return nil
}

func lowerLocalRecords(fn *ir.Func) {
	if fn.IsClosure() || fn.Dupok() || fn.Type().HasShape() {
		return
	}
	var roots localRecords
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		if x := recordDefinition(fn, as); x != nil {
			if roots == nil {
				roots = make(localRecords)
			}
			roots[x] = newRecord(ir.NewBlockStmt(as.Pos(), nil))
		}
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
	// A conditional or simultaneous first store needs a slot outside
	// both arms. Its zero value is a drop flag, never a readable owner.
	reserve := func(x ir.Node) {
		if x.Type() == nil || !pointer(x.Type()) {
			return
		}
		p, key := roots.parent(x)
		if p == nil || p.fields[key] != nil {
			return
		}
		zero := ir.NewAssignStmt(p.birth.Pos(), nil, nil)
		p.fields[key] = bindOwnerSlot(fn, zero, x.Type())
		p.birth.List.Append(typecheck.Stmt(zero))
	}
	var edit func(ir.Node) ir.Node
	edit = func(node ir.Node) ir.Node {
		switch n := node.(type) {
		case *ir.AssignStmt:
			if !n.Def && len(n.Init()) == 0 {
				reserve(n.X)
			}
		case *ir.AssignListStmt:
			if !n.Def && len(n.Init()) == 0 && pointerAssignment(n) {
				for _, x := range n.Lhs {
					reserve(x)
				}
			}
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
		case *ir.SelectorExpr, *ir.IndexExpr:
			if p, f := roots.parent(n); p != nil {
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
	// Keep literal elements in the surrounding block, in source order.
	// A failure in a later expression must release precisely the owners
	// already acquired by earlier elements.
	births := make(map[*ir.BlockStmt]bool)
	var body ir.Nodes
	for _, stmt := range fn.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x := recordDefinition(fn, as); roots[x] != nil {
				for _, init := range as.Init() {
					if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
						reject(init, "unsupported record initializer")
					}
				}
				p := roots[x]
				births[p.birth] = true
				body.Append(p.birth)
				p.initialize(fn, as.Y, &body, edit)
				continue
			}
			if p, key := roots.parent(as.X); p != nil && len(as.Init()) == 0 && !as.Def {
				if recordAllocation(as.Y) && p.children[key] == nil {
					child := newRecord(ir.NewBlockStmt(as.Pos(), nil))
					p.children[key] = child
					births[child.birth] = true
					body.Append(child.birth)
					child.initialize(fn, as.Y, &body, edit)
					continue
				}
				if pointer(as.X.Type()) && p.fields[key] == nil {
					p.fields[key] = bindOwnerSlot(fn, as, as.X.Type())
				}
			}
		}
		body.Append(edit(stmt))
	}
	// Declarations created on demand have the lifetime of the record.
	// Only flatten our own birth blocks, never a source lexical scope.
	fn.Body = nil
	for _, stmt := range body {
		if b, ok := stmt.(*ir.BlockStmt); ok && births[b] {
			fn.Body.Append(b.List...)
		} else {
			fn.Body.Append(stmt)
		}
	}
}

func (p *localRecord) initialize(fn *ir.Func, v ir.Node, body *ir.Nodes, edit func(ir.Node) ir.Node) {
	if v == nil || v.Op() == ir.ONEW {
		return
	}
	if v.Op() == ir.OPTRLIT {
		v = v.(*ir.AddrExpr).X
	}
	lit, ok := v.(*ir.CompLitExpr)
	if !ok || len(lit.Init()) != 0 || lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT {
		reject(v, "unsupported record literal")
		return
	}
	var next int64
	for _, elt := range lit.List {
		if len(elt.Init()) != 0 {
			reject(elt, "unsupported record element initializer")
			return
		}
		var key recordKey
		if lit.Op() == ir.OSTRUCTLIT {
			f, ok := elt.(*ir.StructKeyExpr)
			if !ok {
				reject(elt, "expected a field initializer")
				return
			}
			key.field, elt = f.Field, f.Value
		} else {
			if pair, ok := elt.(*ir.KeyExpr); ok {
				if pair.Key.Op() != ir.OLITERAL || len(pair.Key.Init()) != 0 {
					reject(pair, "expected constant array index")
					return
				}
				next, elt = bound(pair.Key, -1), pair.Value
			}
			if next < 0 || next >= lit.Type().NumElem() {
				reject(elt, "array element outside its bounds")
				return
			}
			key.index = next
			next++
		}
		if elt.Type() == nil || len(elt.Init()) != 0 {
			reject(elt, "unsupported record element")
			return
		}
		switch {
		case recordType(elt.Type()) || recordAllocation(elt):
			child := newRecord(p.birth)
			p.children[key] = child
			child.initialize(fn, elt, body, edit)
		case pointer(elt.Type()), scalar(elt.Type()):
			as := ir.NewAssignStmt(elt.Pos(), nil, elt)
			if pointer(elt.Type()) {
				p.fields[key] = bindOwnerSlot(fn, as, elt.Type())
			} else {
				as.X = typecheck.TempAt(elt.Pos(), fn, elt.Type())
				p.fields[key] = as.X.(*ir.Name)
			}
			body.Append(edit(typecheck.Stmt(as)))
		default:
			reject(elt, "unsupported record element")
		}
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
