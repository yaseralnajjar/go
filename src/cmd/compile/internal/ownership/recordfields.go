// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A private record constructor may copy scalar parameters into fields
// alongside its backing array. Move just those copies to the declaration
// that receives the result. The existing fixed-slice checks still verify
// the allocation. Nothing new is required in the export format.
type recordFieldInit struct {
	field *types.Field
	param int
}

type recordFields struct {
	lit     *ir.CompLitExpr
	storage *ir.StructKeyExpr
	copies  []recordFieldInit
}

func recordInitializers(fn *ir.Func) *recordFields {
	lit := recordLiteral(fn)
	if lit == nil || len(lit.List) < 2 || types.IsExported(fn.Sym().Name) {
		return nil
	}
	plan := &recordFields{lit: lit}
	for _, v := range lit.List {
		key, ok := v.(*ir.StructKeyExpr)
		if !ok || len(key.Init()) != 0 || len(key.Value.Init()) != 0 || !types.Identical(key.Field.Type, key.Value.Type()) {
			return nil
		}
		if m, ok := key.Value.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE {
			if plan.storage != nil || !fixedSlice(m.Type()) {
				return nil
			}
			if _, _, ok := fixedDimensions(m); !ok {
				return nil
			}
			plan.storage = key
			continue
		}
		if !scalar(key.Field.Type) || key.Field.Embedded != 0 || key.Field.Sym.IsBlank() {
			return nil
		}
		param := -1
		for i, f := range fn.Type().Params() {
			if f.Nname == key.Value {
				param = i
				break
			}
		}
		if param < 0 {
			return nil
		}
		plan.copies = append(plan.copies, recordFieldInit{key.Field, param})
	}
	if plan.storage == nil {
		return nil
	}
	return plan
}

// A local name or a constant can be copied again after the allocation.
// A call, conversion with effects, or global read cannot. In particular
// the packet pass can omit these arguments when it embeds the array.
func recordArguments(fn *ir.Func, call *ir.CallExpr) bool {
	if call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args) != call.Fun.Type().NumParams() {
		return false
	}
	for _, v := range call.Args {
		if !scalar(v.Type()) || len(v.Init()) != 0 {
			return false
		}
		if v.Op() == ir.OLITERAL {
			continue
		}
		x, ok := v.(*ir.Name)
		if !ok || x.Curfn != fn || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.IsClosureVar() || x.Addrtaken() {
			return false
		}
	}
	return true
}

func lowerRecordFields(pkg *ir.Package) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	plans := make(map[*ir.Func]*recordFields)
	for _, fn := range pkg.Funcs {
		if plan := recordInitializers(fn); plan != nil {
			plans[fn] = plan
		}
	}
	if len(plans) == 0 {
		return
	}
	// Every reference must be a direct call initializing a new local.
	// A function value could otherwise observe a partially initialized record.
	uses := make(map[*ir.Func]int)
	sites := make(map[*ir.AssignStmt]*ir.Func)
	for _, fn := range pkg.Funcs {
		ir.Visit(fn, func(n ir.Node) {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && plans[x.Func] != nil {
				uses[x.Func]++
			}
			statementLists(n, func(body *ir.Nodes) {
				for _, stmt := range *body {
					as, ok := stmt.(*ir.AssignStmt)
					if !ok || !as.Def {
						continue
					}
					target := directTarget(as.Y)
					if plans[target] == nil {
						continue
					}
					x, ok := as.X.(*ir.Name)
					if !ok || x.Curfn != fn || x.Defn != as || x.Class != ir.PAUTO || x.Addrtaken() || !recordDecl(as, x) {
						continue
					}
					call := as.Y.(*ir.CallExpr)
					if len(call.Init()) != 0 || call.GoDefer || !recordArguments(fn, call) {
						continue
					}
					sites[as] = target
					uses[target]--
				}
			})
		})
	}
	for fn := range plans {
		if uses[fn] != 0 {
			delete(plans, fn)
		}
	}
	for _, plan := range plans {
		plan.lit.List = ir.Nodes{plan.storage}
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			rewriteStatements(fn, func(n ir.Node) ir.Nodes {
				as, _ := n.(*ir.AssignStmt)
				plan := plans[sites[as]]
				if plan == nil {
					return nil
				}
				args := as.Y.(*ir.CallExpr).Args
				out := ir.Nodes{as}
				for _, init := range plan.copies {
					dst := typecheck.Expr(ir.NewSelectorExpr(as.Pos(), ir.OXDOT, as.X, init.field.Sym))
					out = append(out, typecheck.Stmt(ir.NewAssignStmt(as.Pos(), dst, args[init.param])))
				}
				return out
			})
		})
	}
}
