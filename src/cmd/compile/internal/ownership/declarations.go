// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// assignmentName identifies a binding in this function, excluding
// references to enclosing frames and compiler scratch temporaries.
func assignmentName(fn *ir.Func, x *ir.Name) bool {
	return x.Curfn == fn && !x.IsClosureVar() && !x.AutoTemp() && !ir.IsBlank(x)
}

// A staged receive or call already owns its result. Its compiler-generated
// slot looks like an ordinary local but does not carry the AutoTemp flag.
// Keep the whole assignment on the transfer path if any binding is synthetic.
func sourceName(fn *ir.Func, x *ir.Name) bool {
	return assignmentName(fn, x) && !ir.IsSynthetic(x)
}

// A short declaration can also replace existing variables. Check the
// entire initializer list before moving any declaration to its store.
// No other initializer may be reordered or discarded.
func assignmentDecls(fn *ir.Func, n *ir.AssignListStmt) (map[*ir.Name]*ir.Decl, bool) {
	if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
		return nil, false
	}
	init := n.Init()
	if !n.Def {
		return nil, len(init) == 0
	}
	decls := make(map[*ir.Name]*ir.Decl, len(init))
	for _, lhs := range n.Lhs {
		x, ok := lhs.(*ir.Name)
		if !ok {
			return nil, false
		}
		if x.Defn != n {
			continue
		}
		if len(init) == 0 || x.Class != ir.PAUTO || !sourceName(fn, x) {
			return nil, false
		}
		d, ok := init[0].(*ir.Decl)
		if !ok || d.Op() != ir.ODCL || d.X != x || len(d.Init()) != 0 || decls[x] != nil {
			return nil, false
		}
		decls[x] = d
		init = init[1:]
	}
	return decls, len(init) == 0 && len(decls) != 0
}

// A short declaration can also assign to existing names. Only split
// declarations where every destination is new and each initializer
// is just the corresponding declaration, in source order.
func freshDecls(fn *ir.Func, as *ir.AssignListStmt) bool {
	return len(as.Init()) == len(as.Lhs) && freshBindings(fn, as)
}

// Blanks consume results but introduce no declarations. Callers that
// retain every right-hand side can still split the non-blank names.
func freshBindings(fn *ir.Func, as *ir.AssignListStmt) bool {
	return declaredBindings(fn, as, sourceName)
}

// An expanded call uses private result slots. Its verifier checks the
// tuple as one operation and may rebind these slots during composition.
func declaredBindings(fn *ir.Func, as *ir.AssignListStmt, valid func(*ir.Func, *ir.Name) bool) bool {
	if as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) || len(as.Init()) == 0 {
		return false
	}
	init := as.Init()
	for _, lhs := range as.Lhs {
		if ir.IsBlank(lhs) {
			continue
		}
		x, ok := lhs.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Defn != as || x.Addrtaken() || !valid(fn, x) || len(init) == 0 {
			return false
		}
		d, ok := init[0].(*ir.Decl)
		if !ok || d.Op() != ir.ODCL || d.X != x || len(d.Init()) != 0 {
			return false
		}
		init = init[1:]
	}
	return len(init) == 0
}

// New names are out of scope on the right. Keep evaluation in source
// order and expose the bindings one at a time only if no operand can
// observe a store, invoke user code or trap. The ordinary analysis still
// checks each allocation, move, loan and lifetime.
func independentDecls(fn *ir.Func, as *ir.AssignListStmt, tables frozenTables) bool {
	if !freshDecls(fn, as) {
		return false
	}
	split := false
	for i, v := range as.Rhs {
		if len(v.Init()) != 0 || !types.Identical(v.Type(), as.Lhs[i].Type()) {
			return false
		}
		switch v := v.(type) {
		case *ir.Name:
			if tables.global(v) {
				split = true
				continue
			}
			if v.Class != ir.PAUTO && v.Class != ir.PPARAM || v.Defn == as || !sourceName(fn, v) {
				return false
			}
			if pointer(v.Type()) || view(v.Type()) {
				split = true
			} else if !scalar(v.Type()) {
				return false
			}
		case *ir.ConvExpr:
			if v.Op() != ir.OCONV && v.Op() != ir.OCONVNOP || !scalar(v.Type()) || !scalar(v.X.Type()) || !(initializerScope{fn: fn, decl: as}).value(v.X) {
				return false
			}
		case *ir.AddrExpr:
			if !pointer(v.Type()) {
				return false
			}
			if arrayBorrowDecl(fn, as, v) {
				split = true
				continue
			}
			slot := joinedSlot(v)
			if slot.Root == nil || !sourceName(fn, slot.Root) || slot.Root.Defn == as {
				return false
			}
			// A dynamic subscript must have a bounds proof before
			// moving it past any of the new bindings.
			if slot.Site != nil && (!slot.Site.Bounded() || ir.Any(slot.Index, func(n ir.Node) bool {
				x, ok := n.(*ir.Name)
				return ok && (x.Defn == as || !sourceName(fn, x))
			})) {
				return false
			}
			split = true
		case *ir.MakeExpr:
			switch v.Op() {
			case ir.OMAKESLICE:
				if _, ok := constantMake(v); !ok && sizedSource(v) == nil {
					return false
				}
			case ir.OMAKECHAN, ir.OMAKEMAP:
				if v.Cap != nil || v.Len == nil || len(v.Len.Init()) != 0 || bound(v.Len, -1) < 0 {
					return false
				}
			default:
				return false
			}
			split = true
		default:
			scope := initializerScope{fn: fn, decl: as}
			if !scope.value(v) {
				return false
			}
			switch v.Op() {
			case ir.ONEW, ir.OSLICELIT, ir.OMAPLIT:
				split = true
			case ir.OLITERAL, ir.OARRAYLIT, ir.OSTRUCTLIT:
			default:
				if !scalar(v.Type()) {
					return false
				}
			}
		}
	}
	return split
}

// An address through an array pointer can move past earlier bindings
// only if the subscript cannot fail or observe a new name. Require a
// live source in the ordinary borrow check after the split.
func arrayBorrowDecl(fn *ir.Func, as *ir.AssignListStmt, v *ir.AddrExpr) bool {
	base, idx := scalarArrayAccess(v.X)
	if idx == nil || v.Op() != ir.OADDR || v.Prealloc != nil {
		return false
	}
	p := base.root
	if !sourceName(fn, p) || p.Defn == as || !stableOffset(idx.Index) {
		return false
	}
	if !idx.Bounded() && !indexFits(idx.Index, idx.X.Type().NumElem()) {
		return false
	}
	return !ir.Any(idx.Index, func(n ir.Node) bool {
		x, ok := n.(*ir.Name)
		return ok && (!sourceName(fn, x) || x.Defn == as || !x.Type().IsInteger())
	})
}

// Validate the entire declaration before changing any name's Defn.
// Give each declaration its own init slice so later passes can append
// work without overwriting another binding's declaration.
func splitDecls(as *ir.AssignListStmt) ir.Nodes {
	out := make(ir.Nodes, len(as.Lhs))
	decls := as.Init()
	for i, lhs := range as.Lhs {
		x := lhs.(*ir.Name)
		init := ir.NewAssignStmt(x.Pos(), x, as.Rhs[i])
		if !ir.IsBlank(x) {
			init.Def, x.Defn = true, init
			init.SetInit(decls[:1:1])
			decls = decls[1:]
		}
		init.SetTypecheck(1)
		out[i] = init
	}
	return out
}
