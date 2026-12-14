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

func recordConstructor(fn *ir.Func) uint64 {
	if !concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || !fixedHeader(fn) || len(fn.Body) != 1 {
		return 0
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return 0
	}
	addr, ok := ret.Results[0].(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || len(addr.Init()) != 0 || !types.Identical(addr.Type(), fn.Type().Result(0).Type) {
		return 0
	}
	lit, ok := addr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || len(lit.List) != 1 {
		return 0
	}
	key, ok := lit.List[0].(*ir.StructKeyExpr)
	if !ok || len(key.Init()) != 0 || key.Value.Op() != ir.OMAKESLICE || len(key.Value.Init()) != 0 {
		return 0
	}
	for i, f := range lit.Type().Fields() {
		index := uint64(i + 1)
		if f == key.Field && factoryField(fn, index) == f && types.Identical(f.Type, key.Value.Type()) {
			ret.Results[0] = key.Value
			return index
		}
	}
	return 0
}

// Keep the source type in unified IR. Reconstruct the checked signature
// after type checking, before processing either local or imported calls.
func lowerRecordFactories(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		if i := recordConstructor(fn); i != 0 {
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
		calls := make(map[*ir.CallExpr]bool)
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || !as.Def || as.Y == nil {
				continue
			}
			f := fields[directTarget(as.Y)]
			if f == nil {
				continue
			}
			call := as.Y.(*ir.CallExpr)
			x := recordLocal(fn, as)
			if x == nil || x.Defn != as || !recordDecl(as, x) || !types.Identical(x.Type(), call.Type()) || len(call.Init()) != 0 || call.GoDefer {
				continue
			}
			pos := call.Pos()
			call.SetType(f.Type)
			calls[call] = true
			key := ir.NewStructKeyExpr(pos, f, call)
			lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, x.Type().Elem(), ir.Nodes{key})
			lit.SetTypecheck(1)
			as.Y = ir.NewAddrExpr(pos, lit)
		}

		// A call discarded as a statement would leak its allocation. A
		// function value would also expose the original calling convention.
		var audit func(ir.Node, ir.Node) bool
		audit = func(n, parent ir.Node) bool {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && fields[x.Func] != nil {
				call, ok := parent.(*ir.CallExpr)
				if !ok || !calls[call] || call.Fun != x {
					reject(n, "record factory requires a direct local declaration")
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
