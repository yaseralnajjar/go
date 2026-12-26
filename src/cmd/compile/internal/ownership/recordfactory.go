// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A factory returning &T{F: make([]E, n, c)} can pass the only initialized
// field to its caller. The literal is reconstructed there and must satisfy
// the same restrictions on aliases and identity as a local record. All
// other fields have the zero value. The normal fixed slice audit verifies
// the actual allocation and every release.
func factoryField(fn *ir.Func, index uint64) *types.Field {
	if index == 0 || !fixedHeader(fn) {
		return nil
	}
	t := fn.Type().Result(0).Type
	if !t.IsPtr() || t.Sym() != nil || !t.Elem().IsStruct() || !recordType(t.Elem()) || index > uint64(t.Elem().NumFields()) {
		return nil
	}
	f := t.Elem().Field(int(index) - 1)
	if f.Sym == nil || f.Sym.IsBlank() || !fixedSlice(f.Type) {
		return nil
	}
	return f
}

// Read the original constructor without publishing a result summary.
// Channel layout planning runs before the signature is rewritten.
func recordLiteral(fn *ir.Func) *ir.CompLitExpr {
	if !fixedHeader(fn) || !concreteBody(fn) {
		return nil
	}
	return returnedLiteral(fn)
}

// The caller has checked the argument convention and result shape.
func returnedLiteral(fn *ir.Func) *ir.CompLitExpr {
	if fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	addr, ok := ret.Results[0].(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || len(addr.Init()) != 0 || !types.Identical(addr.Type(), fn.Type().Result(0).Type) {
		return nil
	}
	lit, ok := addr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 {
		return nil
	}
	return lit
}

func recordConstructor(fn *ir.Func) (uint64, *ir.MakeExpr) {
	lit := recordLiteral(fn)
	if lit == nil || len(lit.List) != 1 {
		return 0, nil
	}
	key, ok := lit.List[0].(*ir.StructKeyExpr)
	if !ok || len(key.Init()) != 0 || key.Value.Op() != ir.OMAKESLICE || len(key.Value.Init()) != 0 {
		return 0, nil
	}
	for i, f := range lit.Type().Fields() {
		index := uint64(i + 1)
		if f == key.Field && factoryField(fn, index) == f && types.Identical(f.Type, key.Value.Type()) {
			return index, key.Value.(*ir.MakeExpr)
		}
	}
	return 0, nil
}

// Keep the source type in unified IR. Reconstruct the checked signature
// after type checking, before processing either local or imported calls.
func lowerRecordFactories(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		if i, m := recordConstructor(fn); i != 0 {
			fn.Body[0].(*ir.ReturnStmt).Results[0] = m
			saveSummary(pkg, fn, ir.OwnershipSummary{SliceField: i})
		}
	}
	fields := make(map[*ir.Func]*types.Field)
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.SliceField != 0 {
			f := factoryField(fn, fact.SliceField)
			if f == nil {
				reject(fn, "invalid slice field in record factory")
				return
			}
			fields[fn] = f
			replaceResultTypes(fn, 1, f.Type)
		}
	}
	if len(fields) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		r := recordCalls{fields, make(map[*ir.CallExpr]bool)}
		ir.Visit(fn, func(n ir.Node) {
			statementLists(n, func(list *ir.Nodes) {
				for _, stmt := range *list {
					r.statement(fn, stmt)
				}
			})
			// Replace only reads. Rewriting a field in an address or
			// assignment target would manufacture an invalid place.
			switch n := n.(type) {
			case *ir.IfStmt, *ir.SwitchStmt, *ir.ForStmt:
				for _, v := range n.Init() {
					if as, ok := v.(*ir.AssignStmt); ok && as.Def && fields[directTarget(as.Y)] != nil {
						r.statement(fn, as)
					}
				}
			case *ir.UnaryExpr:
				if n.Op() == ir.OLEN || n.Op() == ir.OCAP {
					r.project(&n.X)
				}
			case *ir.IndexExpr:
				if n.Op() == ir.OINDEX {
					r.project(&n.X)
				}
			}
		})

		// A function value or an unhandled call would expose the
		// original calling convention without its drop obligation.
		var audit func(ir.Node, ir.Node) bool
		audit = func(n, parent ir.Node) bool {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && fields[x.Func] != nil {
				call, ok := parent.(*ir.CallExpr)
				if !ok || !r.lowered[call] || call.Fun != x {
					reject(n, "record factory requires a local declaration, direct field read or discard")
					return true
				}
			}
			return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return audit(child, n) })
		}
		for _, stmt := range fn.Body {
			if audit(stmt, nil) {
				return
			}
		}
	}
}

type recordCalls struct {
	fields  map[*ir.Func]*types.Field
	lowered map[*ir.CallExpr]bool
}

func (r recordCalls) lower(n ir.Node) (*ir.CallExpr, *types.Field) {
	f := r.fields[directTarget(n)]
	if f == nil {
		return nil, nil
	}
	call := n.(*ir.CallExpr)
	if call.GoDefer || len(call.Init()) != 0 || call.IsDDD || len(call.KeepAlive) != 0 || call.DeferAt != nil {
		return nil, nil
	}
	call.SetType(f.Type)
	r.lowered[call] = true
	return call, f
}

// A read of the only initialized field can use the slice directly.
func (r recordCalls) project(slot *ir.Node) {
	sel, ok := (*slot).(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOTPTR || len(sel.Init()) != 0 || sel.Prealloc != nil || sel.Selection == nil ||
		r.fields[directTarget(sel.X)] != sel.Selection || !types.Identical(sel.Type(), sel.Selection.Type) {
		return
	}
	if call, _ := r.lower(sel.X); call != nil {
		*slot = call
	}
}

// A discarded record owns exactly its initialized field. The temporary
// planner puts the call in a drop scope. For a complete record binding,
// rebuild the literal where the local record splitter can check it.
func (r recordCalls) statement(fn *ir.Func, stmt ir.Node) {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok {
		r.lower(stmt)
		return
	}
	if as.Y == nil {
		return
	}
	if !as.Def && ir.IsBlank(as.X) && len(as.Init()) == 0 {
		r.lower(as.Y)
		return
	}
	x := recordLocal(fn, as)
	if !as.Def || x == nil || x.Defn != as || !recordDecl(as, x) || !types.Identical(x.Type(), as.Y.Type()) {
		return
	}
	if as.Y.Op() == ir.ODOTPTR {
		r.project(&as.Y)
		return
	}
	call, f := r.lower(as.Y)
	if call == nil {
		return
	}
	pos := call.Pos()
	key := ir.NewStructKeyExpr(pos, f, call)
	lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, x.Type().Elem(), ir.Nodes{key})
	lit.SetTypecheck(1)
	as.Y = ir.NewAddrExpr(pos, lit)
}
