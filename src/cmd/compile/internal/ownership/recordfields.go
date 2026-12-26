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

// Export the original typed body, never the partly initialized
// record. Calls in the defining package and intermediate libraries
// use a private copy, just like calls in the final executable.
func expandRecordInitializers(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	if types.LocalPkg.Name == "main" {
		return
	}
	for _, fn := range pkg.Funcs {
		if types.IsExported(fn.Sym().Name) && initializedRecordSignature(fn) && recordTemplate(fn) {
			markTemplate(pkg, fn)
		}
	}
	if len(pkg.OwnershipTemplates) == 0 {
		return
	}
	copies := make(map[*ir.Func]*ir.Func)
	for _, fn := range pkg.Funcs {
		ir.VisitList(fn.Body, func(n ir.Node) {
			call, ok := n.(*ir.CallExpr)
			if !ok {
				return
			}
			target := directTarget(call)
			if !pkg.OwnershipTemplates[target] || !initializedRecordSignature(target) {
				return
			}
			dst := copies[target]
			if dst == nil {
				dst = read(pkg, target)
				if dst == nil || !recordTemplate(dst) {
					reject(call, "missing record initializer template")
					return
				}
				copies[target] = dst
			}
			call.Fun = dst.Nname
		})
	}
}

func recordTemplate(fn *ir.Func) bool {
	return recordInitializers(fn) != nil || treeConstructor(fn) != nil || chainConstructor(fn) != nil
}

// An exported forwarding constructor can reference a private constructor
// in its original typed body. Validate both signatures on import.
func initializedRecordSignature(fn *ir.Func) bool {
	if fn.Type().HasShape() || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) ||
		fn.Pragma&^ir.Noinline != 0 {
		return false
	}
	_, ok := constructorParams(fn)
	return ok
}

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
	if lit == nil || len(lit.List) < 2 {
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

// A tree can combine fresh storage with caller-supplied references.
// Keep the referent type explicit. A bare pointer shape could stand for
// unrelated pointer types with different ownership obligations.
func referenceInput(t *types.Type) bool {
	return !t.IsShape() && (pointer(t) || view(t) || t.IsString() || interfaceParameterType(t))
}

func interfaceInputs(sig *types.Type) bool {
	return slices.ContainsFunc(sig.Params(), func(f *types.Field) bool { return f.Type.IsInterface() })
}

// A constructor can instead move the old head into the sole recursive
// field. A chain must own every link, with no other reference inputs.
// The typed body is rechecked independently in every consumer.
func constructorParams(fn *ir.Func) (link int, ok bool) {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.NumResults() != 1 || sig.Result(0).Sym != nil ||
		fn.Wrapper() || fn.OClosure != nil || fn.Inl != nil {
		return -1, false
	}
	// Generic bodies can have multiple producers, but the literal is
	// checked and reconstructed separately in each one.
	if sig.HasShape() {
		if !fn.Dupok() || !shapeFunction(sig) {
			return -1, false
		}
	} else if fn.Dupok() {
		return -1, false
	}
	t := sig.Result(0).Type
	if !t.IsPtr() || t.Sym() != nil || !t.Elem().IsStruct() || !recordType(t.Elem()) {
		return -1, false
	}
	link = -1
	hasRefs := false
	for i, p := range sig.Params() {
		if i == 0 && sig.HasShape() || scalar(p.Type) {
			continue
		}
		if referenceInput(p.Type) && link < 0 {
			hasRefs = true
			continue
		}
		if hasRefs || link >= 0 || !types.IdenticalStrict(p.Type, t) {
			return -1, false
		}
		link = i
	}
	return link, true
}

// A constructor initializes a fresh local. Only a chain push may
// replace an existing head, whose identity is checked below.
func constructorCall(fn *ir.Func, as *ir.AssignStmt, target *ir.Func, link int) *ir.CallExpr {
	if link < 0 && !as.Def {
		return nil
	}
	x := recordLocal(fn, as)
	if x == nil || !types.Identical(x.Type(), target.Type().Result(0).Type) {
		return nil
	}
	if as.Def {
		if x.Defn != as || !recordDecl(as, x) {
			return nil
		}
	} else if len(as.Init()) != 0 {
		return nil
	}
	call := directRecordCall(as.Y, target)
	if call == nil {
		return nil
	}
	if target.Type().HasShape() {
		c := checker{fn: fn}
		if !c.dictionaryArg(call, target, call.Args[0]) || !types.IdenticalStrict(call.Type(), x.Type()) {
			return nil
		}
		for i, v := range call.Args[1:] {
			if !types.Identical(v.Type(), target.Type().Param(i+1).Type) {
				return nil
			}
		}
	}
	if interfaceInputs(target.Type()) {
		// An interface operand may itself invoke a constructor. Save
		// every operand in order, before evaluating any initializer.
		if !canSnapshotInputs(target.Type().Params(), call.Args, false) {
			return nil
		}
		return call
	}
	// bindFactory evaluates the scalar arguments together before
	// binding references. Only stable names and literals can commute
	// with those evaluations. The resulting declarations still have
	// to pass the ordinary borrow, transfer and cleanup checks.
	for i, arg := range call.Args {
		if i == link || i == 0 && target.Type().HasShape() || !referenceInput(target.Type().Param(i).Type) {
			continue
		}
		if len(arg.Init()) != 0 || arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL || !stableInput(arg) {
			return nil
		}
	}
	if link < 0 {
		return call
	}
	arg := call.Args[link]
	if len(arg.Init()) != 0 || !types.IdenticalStrict(arg.Type(), x.Type()) || !ir.IsNil(arg) && (as.Def || arg != x) {
		return nil
	}
	return call
}

func directRecordCall(n ir.Node, target *ir.Func) *ir.CallExpr {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil ||
		len(call.KeepAlive) != 0 || call.Fun != target.Nname || len(call.Args) != target.Type().NumParams() {
		return nil
	}
	return call
}

func lowerRecordFields(pkg *ir.Package) {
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
					if plans[target] == nil || constructorCall(fn, as, target, -1) == nil {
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
				call := as.Y.(*ir.CallExpr)
				var out ir.Nodes
				// The allocation may disappear into an inline channel
				// payload. Evaluate every operand first, even an unused
				// argument or one copied to more than one field.
				if !recordArguments(fn, call) {
					call.Args, out = bindFactoryArguments(fn, call)
				}
				out.Append(as)
				for _, init := range plan.copies {
					dst := typecheck.Expr(ir.NewSelectorExpr(as.Pos(), ir.OXDOT, as.X, init.field.Sym))
					out = append(out, typecheck.Stmt(ir.NewAssignStmt(as.Pos(), dst, call.Args[init.param])))
				}
				return out
			})
		})
	}
}
