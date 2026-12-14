// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
	"slices"
)

// With constant keys and unconditional membership changes, each entry
// of a private map can be represented by an ordinary owner slot. Unlike
// a copy to a temporary, insertion must always transfer ownership.
type ownerMapPlan struct {
	entries map[*ir.Name]bool
	drops   map[*ir.AssignStmt]*ir.Name
}

type ownerMap struct {
	slots map[string]*ir.Name
	order []string
}

func ownerKey(x ir.Node) (string, bool) {
	if len(x.Init()) != 0 || !ir.IsConst(x, constant.Int) && !ir.IsConst(x, constant.Bool) && !ir.IsConst(x, constant.String) {
		return "", false
	}
	return x.Val().ExactString(), true
}

func bindOwnerSlot(fn *ir.Func, as *ir.AssignStmt, t *types.Type) *ir.Name {
	slot := fn.NewLocal(as.Pos(), typecheck.LookupNum(".ownershipSlot", len(fn.Dcl)), t)
	slot.Defn = as
	as.X, as.Def = slot, true
	as.PtrInit().Append(ir.NewDecl(as.Pos(), ir.ODCL, slot))
	return slot
}

func (plan *ownerMapPlan) remove(body *ir.Nodes, m *ownerMap, k string, at ir.Node) {
	slot := m.slots[k]
	if slot == nil {
		return
	}
	delete(m.slots, k)
	// Keep the invalidation visible to ordinary liveness analysis.
	// Only this exact synthetic statement is a release instruction.
	as := ir.NewAssignStmt(at.Pos(), slot, ir.NewNilExpr(at.Pos(), slot.Type()))
	plan.drops[as] = slot
	body.Append(typecheck.Stmt(as))
}

func (c *checker) dropMapEntry(as *ir.AssignStmt, p *ir.Name) ir.Node {
	if c.depth != 1 || as.X != p || c.frame != nil || c.live[p] != 1 {
		reject(as, "map deletion requires an owned entry in the function body")
		return as
	}
	_, i, ok := c.move(as, p)
	if !ok {
		return as
	}
	if i < 0 {
		return ir.NewBlockStmt(as.Pos(), nil)
	}
	c.heap = slices.Delete(c.heap, i, i+1)
	return freePointer(as.Pos(), p)
}

func lowerOwnerMaps(fn *ir.Func) *ownerMapPlan {
	if fn.Dupok() || fn.IsClosure() || fn.Type().HasShape() {
		return nil
	}
	var maps map[*ir.Name]*ownerMap
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def {
			continue
		}
		m, ok := as.X.(*ir.Name)
		if !ok || m.Class != ir.PAUTO || m.Defn != as || m.Curfn != fn || m.Addrtaken() || m.AutoTemp() {
			continue
		}
		t := m.Type()
		if !t.IsMap() || !mapKey(t.Key()) || !pointer(t.Elem()) {
			continue
		}
		mk, ok := as.Y.(*ir.MakeExpr)
		if !ok || mk.Op() != ir.OMAKEMAP || len(mk.Init()) != 0 || mk.Len == nil || len(mk.Len.Init()) != 0 || !ir.IsZero(mk.Len) {
			continue
		}
		if maps == nil {
			maps = make(map[*ir.Name]*ownerMap)
		}
		maps[m] = &ownerMap{slots: make(map[string]*ir.Name)}
	}
	// Dynamic keys, guarded lookups and iteration need a real index.
	// Never distribute one map between static slots and dynamic storage.
	if len(maps) != 0 {
		ir.VisitList(fn.Body, func(n ir.Node) {
			var base, key ir.Node
			switch x := n.(type) {
			case *ir.RangeStmt:
				if m, ok := x.X.(*ir.Name); ok {
					delete(maps, m)
				}
				return
			case *ir.IfStmt:
				if l := entryRead(x); l != nil {
					if m, ok := l.index.X.(*ir.Name); ok {
						delete(maps, m)
					}
				}
				return
			case *ir.IndexExpr:
				if x.Op() != ir.OINDEXMAP {
					return
				}
				base, key = x.X, x.Index
			case *ir.CallExpr:
				if x.Op() != ir.ODELETE {
					return
				}
				base, key = x.Args[0], x.Args[1]
			default:
				return
			}
			if m, ok := base.(*ir.Name); ok && maps[m] != nil {
				if _, constant := ownerKey(key); !constant {
					delete(maps, m)
				}
			}
		})
	}
	if len(maps) == 0 {
		return nil
	}
	plan := &ownerMapPlan{entries: make(map[*ir.Name]bool), drops: make(map[*ir.AssignStmt]*ir.Name)}
	lookup := func(x ir.Node) *ownerMap { p, _ := x.(*ir.Name); return maps[p] }
	var edit func(ir.Node, ir.Node) ir.Node
	edit = func(n, parent ir.Node) ir.Node {
		switch x := n.(type) {
		case *ir.Name:
			if maps[x] != nil {
				reject(x, "owned map requires a direct constant-key operation")
			}
			return n
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if maps[v.Canonical()] != nil {
					reject(x, "owned map cannot be captured")
				}
			}
		case *ir.Decl:
			if maps[x.X] != nil && len(x.Init()) == 0 {
				return ir.NewBlockStmt(n.Pos(), nil)
			}
		case *ir.UnaryExpr:
			if m := lookup(x.X); m != nil && x.Op() == ir.OLEN && len(x.Init()) == 0 {
				return ir.NewBasicLit(x.Pos(), x.Type(), constant.MakeInt64(int64(len(m.slots))))
			}
		case *ir.IndexExpr:
			m := lookup(x.X)
			if m == nil || x.Op() != ir.OINDEXMAP {
				break
			}
			k, ok := ownerKey(x.Index)
			if !ok || x.Assigned || len(x.Init()) != 0 || m.slots[k] == nil {
				reject(x, "owned map access requires an initialized constant key")
				return n
			}
			// A lookup can borrow the pointee. It cannot consume the
			// entry while the key remains present.
			switch op := parent.(type) {
			case *ir.StarExpr:
				if op.X == x {
					return m.slots[k]
				}
			case *ir.SelectorExpr:
				if op.X == x && op.Op() == ir.ODOTPTR {
					return m.slots[k]
				}
			case *ir.CallExpr:
				if op.Op() == ir.OCALLFUNC && (op.Type() == nil || copyValue(op.Type())) {
					return m.slots[k]
				}
			}
			reject(x, "map entry requires a direct borrow")
			return n
		}
		ir.EditChildrenWithHidden(n, func(child ir.Node) ir.Node { return edit(child, n) })
		return n
	}
	var body ir.Nodes
	for _, stmt := range fn.Body {
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			if x, ok := n.X.(*ir.Name); ok && maps[x] != nil && x.Defn == n {
				for _, init := range n.Init() {
					if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
						reject(init, "unsupported owned map initializer")
					}
				}
				continue
			}
			idx, ok := n.X.(*ir.IndexExpr)
			if !ok || idx.Op() != ir.OINDEXMAP || len(n.Init()) != 0 || len(idx.Init()) != 0 {
				break
			}
			m := lookup(idx.X)
			k, ok := ownerKey(idx.Index)
			if m == nil || !ok {
				break
			}
			// The right side observes the old value and cardinality.
			n.Y = edit(n.Y, n)
			if slot := m.slots[k]; slot != nil {
				n.X = slot
			} else {
				slot := bindOwnerSlot(fn, n, idx.Type())
				m.slots[k] = slot
				m.order = append(m.order, k)
				plan.entries[slot] = true
			}
			body.Append(n)
			continue
		case *ir.CallExpr:
			if n.Op() == ir.ODELETE && len(n.Init()) == 0 {
				m := lookup(n.Args[0])
				if k, ok := ownerKey(n.Args[1]); m != nil && ok {
					plan.remove(&body, m, k, n)
					continue
				}
			}
		case *ir.UnaryExpr:
			if m := lookup(n.X); m != nil && n.Op() == ir.OCLEAR && len(n.Init()) == 0 {
				// Consume the insertion log backwards. Deleted keys and
				// older incarnations of reinserted keys are absent by
				// the time remove reaches them.
				for _, k := range slices.Backward(m.order) {
					plan.remove(&body, m, k, n)
				}
				m.order = nil
				continue
			}
		}
		body.Append(edit(stmt, nil))
	}
	fn.Body = body
	return plan
}
