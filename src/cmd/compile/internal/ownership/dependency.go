// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
)

// selectFunctions retains the transitive local references of every requested
// export and every implicit entry point. Only concrete declarations can
// be omitted. A selector with an unresolved receiver demands every
// callable method of that name. A qualified request names its receiver.
func selectFunctions(pkg *ir.Package, roots map[string]bool) bool {
	if roots == nil || types.LocalPkg.Name == "main" {
		return false
	}
	// The blank unsafe import required by a private linkname declaration
	// need not survive if every reference is in omitted code. An alias
	// with an initializer, a generic use or an externally visible name
	// remains subject to the normal rejection. Never emit a definition
	// of a discarded alias under its target symbol.
	var unused map[*ir.Name]bool
	for _, n := range pkg.Externs {
		if n.Class == ir.PEXTERN && n.Sym().Linkname != "" && n.Defn == nil && n.Embed == nil &&
			!n.Addrtaken() && !types.IsExported(n.Sym().Name) && !roots[n.Sym().Name] {
			if unused == nil {
				unused = make(map[*ir.Name]bool)
			}
			unused[n] = true
		}
	}
	pending := unusedInitializers(pkg, roots)
	self := make(selfMethods)
	methods := make(map[string][]*ir.Func)
	queried := make(map[*types.Field]bool)
	live := make(map[*ir.Func]bool)
	var work []*ir.Func
	add := func(fn *ir.Func) {
		if fn != nil && !live[fn] {
			live[fn] = true
			work = append(work, fn)
		}
	}
	for _, fn := range pkg.Inits {
		add(fn)
	}
	// A selected variable may be the only reference to a private
	// function. Its callers need the body or the ordinary call proof.
	static := make(map[*ir.Func]bool)
	for x, target := range pkg.OwnershipStaticFuncs {
		if x.Sym().Pkg == types.LocalPkg && roots[x.Sym().Name] {
			static[target.Func] = true
		}
	}
	// A direct call to an imported generic creates a local copy of
	// the shape body and may also create a wrapper. These definitions
	// have no local source-level entry point. Follow their references
	// just like local functions, including nested dictionary operands.
	instances := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if fn.ClosureParent != nil {
			continue // follow the literal from its enclosing body
		}
		if importedInstance(fn) {
			instances[fn] = true
			continue
		}
		key := fn.Sym().Name
		if fn.Type().Recv() != nil {
			_, key = types.SplitMethSuffix(key)
			methods[key] = append(methods[key], fn)
		}
		requested := roots[key]
		if recv := fn.Type().Recv(); recv != nil && !requested && !fn.Type().HasShape() {
			if t := types.ReceiverBaseType(recv.Type); t != nil && t.Sym() != nil {
				requested = roots[t.Sym().Name+key]
			}
		}
		if requested && fn.Type().Recv() != nil && !fn.Type().HasShape() {
			// An unqualified selector can request
			// unrelated methods, such as every Error in a package.
			// Keep all possible contracts, including error signatures
			// whose representation is inferred later. Local references
			// still retain the exact target below. An importer cannot
			// call a signature without a checked method entry.
			requested = errorCallSignature(fn.Type()) || methodContract(fn)
		}
		// The unified writer retains signatures used by type checking.
		// A later live reference must still have an implementation.
		// Keep timer intrinsics even without a method contract. Their
		// declarations must be checked before importers can lower them.
		omitted := (fn.Type().Recv() != nil || base.Flag.Cfg.OwnershipSignatures[key]) && fn.Body == nil && !fn.Dupok() && !fn.Wrapper() && fn.Sym().Pkg == types.LocalPkg
		if !omitted && !concreteDeclaration(fn) || fn.IsPackageInit() || fn.Sym().Linkname != "" ||
			fn.Pragma&^ir.Noinline != 0 || key == "" || requested || static[fn] || timerMethod(fn) {
			add(fn)
		}
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.CallExpr:
			// Optional interface calls still name the original selector.
			// The receiver proof below needs the candidate's checked body.
			if instance := pkg.OwnershipMethodCalls[n]; instance != nil {
				add(instance)
				if method := pkg.OwnershipMethodOrigins[instance]; method != nil && method.Sym().Pkg == types.LocalPkg {
					add(method)
				}
			}
		case *ir.Name:
			delete(unused, n)
			if def, ok := pending[n]; ok {
				delete(pending, n)
				if def != nil {
					visit(def.Y)
				}
			}
			if n.Class == ir.PFUNC && (n.Sym().Pkg == types.LocalPkg || instances[n.Func]) {
				add(n.Func)
			}
		case *ir.SelectorExpr:
			switch n.Op() {
			case ir.OMETHEXPR, ir.ODOTMETH, ir.OMETHVALUE:
				if name := ir.MethodExprName(n); name != nil && name.Sym().Pkg == types.LocalPkg {
					add(name.Func)
				}
			case ir.ODOTINTER:
				// Match the unified writer's signature check. Method
				// identity ignores the receiver, so an embedded method
				// is eligible even if its declaring type alone does not
				// implement the entire interface.
				sel := n.Selection
				if sel != nil {
					if queried[sel] {
						break
					}
					queried[sel] = true
				}
				key := "." + n.Sel.Name
				methods[key] = slices.DeleteFunc(methods[key], func(fn *ir.Func) bool {
					if sel != nil && !sel.Type.HasShape() && !fn.Type().HasShape() &&
						!types.Identical(fn.Type(), sel.Type) {
						return false
					}
					add(fn)
					return true
				})
			}
		case *ir.ClosureExpr:
			add(n.Func)
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for len(work) != 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		if fn.Type().Recv() == nil && fn.Body == nil && base.Flag.Cfg.OwnershipSignatures[fn.Sym().Name] {
			reject(fn, "selected function has no implementation")
			continue
		}
		if fn.Type().Recv() != nil && fn.Body == nil && syncOperation(fn) == "" && mapMethod(fn) == "" && poolMethod(fn) == "" && !timerMethod(fn) {
			reject(fn, "selected method has no implementation")
			continue
		}
		self.fold(fn)
		for _, stmt := range fn.Body {
			// Follow the RHS only if a retained reference makes the
			// variable live. Never remove a user-written init statement.
			if fn.IsPackageInit() && pending.contains(stmt) {
				continue
			}
			visit(stmt)
		}
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if live[fn] {
			return false
		}
		// Preserve type information but emit neither code nor a summary.
		// Importers must have a proof even for a direct scalar call.
		// Discard the instance with its body. Later template checks
		// use this index to find methods that still need lowering.
		delete(pkg.OwnershipMethodOrigins, fn)
		delete(pkg.OwnershipInstances, fn)
		fn.Body = nil
		return true
	})
	if len(pending) != 0 {
		for x, def := range pending {
			if def == nil && x.Type().Kind() == types.TFUNC && types.IsExported(x.Sym().Name) {
				pkg.OwnershipUnusedFuncs.Add(x)
			}
		}
		for _, fn := range pkg.Inits {
			if fn.IsPackageInit() {
				fn.Body = slices.DeleteFunc(fn.Body, pending.contains)
			}
		}
	}
	if len(unused)+len(pending) != 0 {
		pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool {
			_, unreferenced := pending[x]
			return unused[x] || unreferenced
		})
	}
	return len(unused) != 0
}

func importedInstance(fn *ir.Func) bool {
	t := fn.Type()
	if fn.Sym().Pkg == types.LocalPkg || fn.Sym().Linkname != "" || !fn.Dupok() || fn.OClosure != nil ||
		fn.Nname.Addrtaken() || t.Recv() != nil || len(fn.Body) == 0 {
		return false
	}
	if fn.Wrapper() {
		// Preserve unrelated compiler-generated wrappers.
		return ir.Any(fn, func(n ir.Node) bool {
			target := directTarget(n)
			return target != nil && target.Sym().Pkg == fn.Sym().Pkg && target.Dupok() && shapeFunction(target.Type())
		})
	}
	return shapeFunction(t)
}

// Each package emitting a generic body checks the body it received.
// A dictionary or function signature alone never establishes its effects.
func shapeBody(fn *ir.Func) bool {
	return fn.Dupok() && instantiatedBody(fn)
}

func instantiatedBody(fn *ir.Func) bool {
	return shapeFunction(fn.Type()) && !fn.Wrapper() && fn.OClosure == nil &&
		fn.Sym().Linkname == "" && len(fn.Body) != 0
}

func shapeFunction(t *types.Type) bool {
	return t.Recv() == nil && t.HasShape() && t.NumParams() > 0 && t.Param(0).Sym != nil &&
		t.Param(0).Sym.Name == typecheck.LocalDictName && t.Param(0).Type.IsPtr()
}

// A private table is initialized with constants and can only be read.
// Never admit it to place, even through an element or field. Doing so
// would permit writes through aliases in worker code.
func privateTable(n *ir.Name) bool {
	return n.Class == ir.PEXTERN && n.Sym().Pkg == types.LocalPkg && !types.IsExported(n.Sym().Name) &&
		n.Type().IsArray() && !sharedStorage(n) && !n.Type().HasPointers() && (!n.Addrtaken() || borrowedTable(n))
}

func constantTable(lit ir.Node) bool {
	return lit != nil && lit.Op() == ir.OARRAYLIT && constantElements(lit)
}

func constantElements(lit ir.Node) bool { return staticElements(lit, false) }

func staticElements(lit ir.Node, functions bool) bool {
	return !ir.Any(lit, func(n ir.Node) bool {
		if n == lit {
			return len(n.Init()) != 0
		}
		switch n.Op() {
		case ir.OCLOSURE, ir.ONAME:
			return !functions || !staticFunction(n)
		case ir.OARRAYLIT, ir.OSTRUCTLIT, ir.OKEY, ir.OSTRUCTKEY, ir.OLITERAL:
			return len(n.Init()) != 0
		}
		return true
	})
}

// readTable checks a path of value projections. On failure it leaves
// checking the entire expression to the usual addressable-place rules.
func (c *checker) readTable(v ir.Node) bool {
	if len(v.Init()) != 0 {
		return false
	}
	switch n := v.(type) {
	case *ir.Name:
		return privateTable(n) || n.Class == ir.PEXTERN && n.Type().IsStruct() && len(c.tables[n]) == 1
	case *ir.SelectorExpr:
		return n.Op() == ir.ODOT && c.readTable(n.X)
	case *ir.IndexExpr:
		if n.Op() == ir.OINDEX && (c.tables.global(n.X) || sharedScalarSlice(n.X) || n.X.Type().IsArray() && c.readTable(n.X)) {
			c.value(n.Index)
			c.proveIndex(n)
			return true
		}
	}
	return false
}

// An imported zero-valued callback with no storage can have no readers
// anywhere in the checked program. Remove only direct stores in init
// whose sole evaluation forms a static function value. Keep every
// other statement, in particular calls that construct a callback.
func omitRegistrations(pkg *ir.Package) {
	if len(pkg.OwnershipUnusedFuncs) == 0 {
		return
	}
	for _, fn := range pkg.Inits {
		if fn.IsPackageInit() {
			continue
		}
		fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok || as.Def || as.Y == nil || len(as.Init()) != 0 {
				return false
			}
			x, _ := as.X.(*ir.Name)
			return pkg.OwnershipUnusedFuncs.Has(x) && x.Sym().Pkg != types.LocalPkg &&
				types.Identical(x.Type(), as.Y.Type()) && staticFunction(as.Y)
		})
	}
}

// A registration proof is a restriction on all importers. Check live
// references after selection and template expansion, including hidden
// operands. A read in a sibling package must fail even if that package
// never writes the variable itself.
func checkRegistrations(pkg *ir.Package) {
	if len(pkg.OwnershipUnusedFuncs) == 0 {
		return
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && pkg.OwnershipUnusedFuncs.Has(x) {
			reject(x, "cannot use omitted package variable "+x.Sym().Name+" of type "+x.Type().String()+" outside a static initializer registration")
			return true
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			if check(stmt) {
				return
			}
		}
	}
}

// A shape instantiated here still names the dependencies of its declaring
// package. Require the exact non-generic declaration and the original
// checked summary copied by the export linker. Function values, dictionary
// dispatch and wrappers cannot acquire this authority.
func importedShapeCall(caller, callee *ir.Func) bool {
	if callee == nil || callee.Sym().Pkg == types.LocalPkg || callee.Sym().Linkname != "" ||
		callee.Nname != callee.Sym().Def || callee.Wrapper() || callee.ABIWrapper() ||
		callee.Type().Recv() != nil || callee.Type().HasShape() || caller.Sym().Pkg == types.LocalPkg ||
		caller.Nname.Addrtaken() || !shapeBody(caller) {
		return false
	}
	_, ok := typecheck.Target.OwnershipSummaries[callee]
	return ok
}

// Specialized templates and poll replays also carry declaration origins.
func transitiveTemplateTarget(caller, callee *ir.Func) bool {
	if importedShapeCall(caller, callee) {
		return true
	}
	pkg := typecheck.Target
	replayed := types.LocalPkg.Name == "main" && slices.Contains(pkg.OwnershipPollCalls[caller], callee)
	if pkg.OwnershipCallbackOrigins[caller] == nil && !replayed {
		original := pkg.OwnershipMethodOrigins[caller]
		if original == nil || original.Sym().Pkg == types.LocalPkg || !scalarStringMethod(original) {
			return false
		}
	}
	_, ok := typecheck.Target.OwnershipSummaries[callee]
	return ok
}

// A checked template can name a helper that its caller does not
// directly import. Bind just the copied call to its original target.
func recordTemplateCall(pkg *ir.Package, call *ir.CallExpr) {
	target := directTarget(call)
	if target == nil || target.Sym().Pkg == types.LocalPkg || pkg.OwnershipTemplates[target] {
		return
	}
	if pkg.OwnershipTemplateCalls == nil {
		pkg.OwnershipTemplateCalls = make(map[*ir.CallExpr]*ir.Func)
	}
	pkg.OwnershipTemplateCalls[call] = target
}

func replayedTemplateCall(pkg *ir.Package, call *ir.CallExpr, target *ir.Func) bool {
	if target == nil || pkg.OwnershipTemplateCalls[call] != target {
		return false
	}
	_, checked := pkg.OwnershipSummaries[target]
	return checked
}

// RecordTemplateCalls records only the edges copied from an imported body. Its helpers
// can be transitive imports of the caller.
func RecordTemplateCalls(pkg *ir.Package, fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok {
			recordTemplateCall(pkg, call)
		}
	})
}
