// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Recover a stable alias when an asserted input is already the result.
// Every omitted argument must be free of effects. Keep the entire call
// on the rejection path when the branch could allocate a new wrapper.
func (p *construction) reuse(fn *ir.Func, as *ir.AssignStmt, call *ir.CallExpr) *ir.Name {
	index := p.inputs[p.guard].slot
	conv, ok := call.Args[index].(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || !types.IdenticalStrict(conv.X.Type(), call.Type()) ||
		conv.ElemRType != nil || conv.ElemElemRType != nil || !types.Identical(conv.Type(), p.guard.Type()) {
		return nil
	}
	x, ok := checkedInterfaceOperand(conv, conv.X.Type(), conv.Type()).(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
		return nil
	}
	for i, arg := range call.Args {
		if i != index && (!scalar(arg.Type()) || arg.Op() != ir.OLITERAL && (arg.Op() != ir.ONAME || !stableInput(arg))) {
			return nil
		}
	}
	dst := as.X.(*ir.Name)
	def, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != x || !recordAllocation(fn, def.Y) || ir.Reassigned(x) || ir.Reassigned(dst) || x.DictIndex != dst.DictIndex {
		return nil
	}
	if anyWithHidden(fn, func(n ir.Node) bool {
		if n.Op() == ir.OGOTO {
			return true
		}
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				if v.Canonical() == x || v.Canonical() == dst {
					return true
				}
			}
		}
		return false
	}) {
		return nil
	}
	if p.condition == nil {
		return x
	}
	cmp, ok := p.condition.(*ir.BinaryExpr)
	if !ok || len(cmp.Init()) != 0 || cmp.RType != nil || !unobservedRecord(fn, def, as, x) {
		return nil
	}
	// A length or capacity belongs to this allocation only until the
	// first use of its record. No intervening alias can change a header.
	value := func(n ir.Node) ir.Node {
		if len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
			return nil
		}
		if param, ok := n.(*ir.Name); ok {
			input, ok := p.inputs[param]
			if !ok {
				return nil
			}
			n = input.literal
			if n == nil {
				n = ir.StaticValue(call.Args[input.slot])
			}
		}
		if n.Op() == ir.OLITERAL {
			return n
		}
		u, ok := n.(*ir.UnaryExpr)
		if !ok || u.Op() != ir.OLEN && u.Op() != ir.OCAP {
			return nil
		}
		v := recordVerifier{fn: p.origin}
		v.roots.Add(p.asserted)
		if !v.boundField(u.X) || !view(u.X.Type()) {
			return nil
		}
		field := u.X.(*ir.SelectorExpr).Selection
		if def.Y.Op() == ir.OPTRLIT {
			for _, elt := range def.Y.(*ir.AddrExpr).X.(*ir.CompLitExpr).List {
				key, ok := elt.(*ir.StructKeyExpr)
				if !ok {
					return nil
				}
				if key.Field.Sym != field.Sym {
					continue
				}
				m, ok := key.Value.(*ir.MakeExpr)
				if !ok {
					return nil
				}
				length, capacity, ok := fixedDimensions(m)
				if !ok {
					return nil
				}
				if u.Op() == ir.OCAP {
					return ir.NewInt(call.Pos(), capacity)
				}
				return ir.NewInt(call.Pos(), length)
			}
		}
		return ir.NewInt(call.Pos(), 0)
	}
	a, b := value(cmp.X), value(cmp.Y)
	if a == nil || b == nil {
		return nil
	}
	if take, ok := compareConstants(cmp.Op(), a, b); !ok || !take {
		return nil
	}
	return x
}

// Require both statements in one list, so a loop cannot carry a write
// from an earlier iteration past the definition used for this test.
func unobservedRecord(fn *ir.Func, def, use *ir.AssignStmt, x *ir.Name) bool {
	fresh := false
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			seen := false
			for _, s := range *list {
				if s == use {
					fresh = seen
					return
				}
				if s == def {
					seen = true
					continue
				}
				if seen && anyWithHidden(s, func(v ir.Node) bool { return v == x }) {
					return
				}
			}
		})
	})
	return fresh
}
