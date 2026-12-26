// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// inlineChainValues replaces private *T payloads with T when every node
// initializes its payload with new(value) and the only observation is a
// scalar read. In particular, detaching a head, testing the payload for
// nil or retaining any alias requires the ordinary pointer representation.
// Check all uses before changing the storage type of any chain.
func inlineChainValues(fn *ir.Func, roots map[*ir.Name]*chain) {
	candidates := false
	for _, c := range roots {
		if c.data != nil && pointer(c.data.Type) && wordScalar(c.data.Type.Elem()) && !c.data.Type.HasShape() && appendElement(c.data.Type.Elem()) {
			candidates = true
			c.inline = make(map[*ir.StructKeyExpr]ir.Node)
		}
	}
	if !candidates {
		return
	}

	var visit func(ir.Node, ir.Node)
	visit = func(node, parent ir.Node) {
		switch n := node.(type) {
		case *ir.Decl:
			if len(n.Init()) == 0 {
				return
			}
		case *ir.AssignStmt:
			x, _ := n.X.(*ir.Name)
			if c := roots[x]; c != nil && c.inline != nil && c.valueAssignment(n) {
				return
			}
		case *ir.BinaryExpr:
			if (n.Op() == ir.OEQ || n.Op() == ir.ONE) && len(n.Init()) == 0 {
				x, y := n.X, n.Y
				if ir.IsNil(x) {
					x, y = y, x
				}
				if name, ok := x.(*ir.Name); ok && roots[name] != nil && ir.IsNil(y) && len(y.Init()) == 0 {
					return
				}
			}
		case *ir.StarExpr:
			// A scalar operand cannot be the target of an assignment or an
			// address expression. Leave addressable contexts to the owner path.
			_, operand := parent.(*ir.BinaryExpr)
			sel, ok := n.X.(*ir.SelectorExpr)
			if operand && ok && n.Op() == ir.ODEREF && sel.Op() == ir.ODOTPTR && len(n.Init()) == 0 && len(sel.Init()) == 0 {
				x, _ := sel.X.(*ir.Name)
				if c := roots[x]; c != nil && sel.Selection == c.data {
					return
				}
			}
		case *ir.Name:
			if c := roots[n]; c != nil {
				c.inline = nil
			}
			return
		}
		ir.DoChildrenWithHidden(node, func(child ir.Node) bool { visit(child, node); return false })
	}
	for _, stmt := range fn.Body {
		visit(stmt, nil)
	}
	for _, c := range roots {
		if len(c.inline) == 0 {
			c.inline = nil
			continue
		}
		c.values.SetType(types.NewSlice(c.data.Type.Elem()))
	}
}

func (c *chain) valueAssignment(as *ir.AssignStmt) bool {
	for _, n := range as.Init() {
		if d, ok := n.(*ir.Decl); !ok || d.X != c.head || len(d.Init()) != 0 {
			return false
		}
	}
	v := as.Y
	if v == nil {
		return true
	}
	if sel, ok := v.(*ir.SelectorExpr); ok {
		return sel.Op() == ir.ODOTPTR && sel.X == c.head && sel.Selection == c.link && len(sel.Init()) == 0
	}
	for v != nil && v != c.head {
		if ir.IsNil(v) {
			return len(v.Init()) == 0
		}
		lit := c.literal(v)
		if lit == nil {
			return false
		}
		v = nil
		initialized := false
		for _, elem := range lit.List {
			kv, ok := elem.(*ir.StructKeyExpr)
			if !ok || len(kv.Init()) != 0 {
				return false
			}
			switch kv.Field {
			case c.link:
				v = kv.Value
			case c.data:
				init := newInitializer(c.head.Curfn, kv.Value)
				if init == nil || init.Y.Type() != c.data.Type.Elem() || !localWord(init.Y) {
					return false
				}
				c.inline[kv] = init.Y
				initialized = true
			default:
				return false
			}
		}
		if !initialized {
			return false
		}
	}
	return true
}
