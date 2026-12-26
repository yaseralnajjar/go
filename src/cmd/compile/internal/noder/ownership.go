// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"maps"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/compile/internal/types2"
	"cmd/internal/objabi"
)

// Inspect every declaration before dependency selection can omit a body.
// The assembler's symbol list and the actual objects are checked separately.
func (pw *pkgWriter) checkAssemblyDecls() {
	if !base.Flag.Std || base.Flag.Complete || base.Flag.SymABIs == "" || pw.curpkg.Name() == "main" {
		return
	}
	entries := make(map[string]bool)
	for fn, decl := range pw.funDecls {
		if decl.Body != nil {
			continue
		}
		sig := fn.Signature()
		_, linked := pw.linknames[fn]
		if !linked && decl.Pragma == nil && sig.Recv() == nil && sig.TypeParams().Len() == 0 && sig.Params().Len() == 0 && fn.Name() != "_" {
			if ownership.FrameIntrinsic(pw.curpkg.Path(), fn.Name()) && ir.IsIntrinsicSym(types.LocalPkg.Lookup(fn.Name())) &&
				sig.Results().Len() == 1 && sig.Results().At(0).Type() == types2.Typ[types2.Uintptr] {
				continue
			}
			if sig.Results().Len() == 0 && !ir.IsIntrinsicSym(types.LocalPkg.Lookup(fn.Name())) {
				entries[types.LocalPkg.Prefix+"."+fn.Name()] = true
				continue
			}
		}
		pw.errorf(decl, "ownership: unsupported assembly declaration %s", fn.Name())
	}
	base.Ctxt.OwnershipAssembly = entries
}

// The checked reflect declarations retain the upstream method sets
// and private field layouts. The unsafe.Pointer occurrences here are
// types only. No code, initialization or linkname can accompany them.
func reflectionDeclarations() bool {
	return base.Flag.Ownership && base.Flag.Std && base.Ctxt.Pkgpath == "reflect"
}

func (pw *pkgWriter) checkReflectionDecls(noders []*noder) {
	for _, p := range noders {
		for _, decl := range p.file.DeclList {
			switch d := decl.(type) {
			case *syntax.ImportDecl:
				switch ownershipImportPath(d) {
				case "unsafe", "iter", "internal/abi", "internal/runtime/maps":
					continue
				}
			case *syntax.ConstDecl, *syntax.TypeDecl:
				continue
			case *syntax.FuncDecl:
				if d.Pragma == nil && (d.Body == nil && d.Name.Value != "init" || pw.reflectionTypeFor(d)) {
					continue
				}
			}
			pw.errorf(decl, "ownership: static reflection requires declarations only")
		}
	}
	if len(pw.linknames) != 0 {
		base.Errorf("ownership: static reflection cannot use linkname")
	}
}

// Check imports and direct spawns before constant folding can erase a
// reference. The ownership pass checks the typed call later.
func (pw *pkgWriter) checkOwnershipSyntax(noders []*noder) {
	if reflectionDeclarations() {
		pw.checkReflectionDecls(noders)
		return
	}
	pw.bindOwnershipClock()
	allowed := make(map[*syntax.CallStmt]bool)
	addressed := false
	asserted := make(map[*syntax.Name]bool)
	launchers := pw.entryLaunchers(allowed)
	queries := make(map[*syntax.Name]bool)
	cpu := slices.ContainsFunc(pw.curpkg.Imports(), func(p *types2.Package) bool { return p.Path() == "internal/cpu" })
	for _, p := range noders {
		syntax.Inspect(p.file, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.CallExpr:
				if len(n.ArgList) == 0 {
					if idx, ok := syntax.Unparen(n.Fun).(*syntax.IndexExpr); ok {
						switch target := syntax.Unparen(idx.X).(type) {
						case *syntax.Name:
							queries[target] = true
						case *syntax.SelectorExpr:
							queries[target.Sel] = true
						}
					}
				}
			case *syntax.AssignStmt:
				if cpu {
					pw.checkCPUWrite(n.Lhs)
				}
			case *syntax.RangeClause:
				if cpu && n.Lhs != nil {
					pw.checkCPUWrite(n.Lhs)
				}
			case *syntax.Operation:
				if cpu && n.Op == syntax.And && n.Y == nil {
					pw.checkCPUWrite(n.X)
				}
			case *syntax.AssertExpr:
				// Only an assertion can refer to runtime.Error. The IR
				// checker must eliminate the assertion and its receiver.
				sel, ok := n.Type.(*syntax.SelectorExpr)
				if !ok || sel.Sel.Value != "Error" {
					break
				}
				if call, ok := syntax.Unparen(n.X).(*syntax.CallExpr); ok {
					name, _ := syntax.Unparen(call.Fun).(*syntax.Name)
					if name != nil && pw.info.Uses[name] == types2.Universe.Lookup("recover") {
						asserted[sel.Sel] = true
					}
				}
			case *syntax.Name:
				// Check the original source before folding constants or
				// dropping type references. The IR pass separately checks
				// every use of Goexit before eliminating the runtime import.
				obj := pw.info.Uses[n]
				if obj != nil && obj.Pkg() != nil {
					pw.checkDescriptorUse(n, obj, queries[n])
				}
				if obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "internal/cpu" {
					switch x := obj.(type) {
					case *types2.Func:
						pw.errorf(n, "ownership: CPU startup function %s is private to the runtime", x.Name())
					case *types2.Var:
						if !x.IsField() && !objabi.OwnershipCPURecord(x.Name()) && x.Name() != "CacheLineSize" {
							pw.errorf(n, "ownership: private CPU storage %s", x.Name())
						}
					}
				}
				if fn, ok := obj.(*types2.Func); ok && fn.Pkg() != nil && ownership.FrameIntrinsic(fn.Pkg().Path(), fn.Name()) {
					pw.errorf(n, "ownership: cannot expose runtime frame intrinsic %s", fn.Name())
				}
				if pw.curpkg.Path() == "main" {
					if obj != nil && obj.Exported() && obj.Pkg() != nil && obj.Pkg().Path() == "runtime" && obj != obj.Pkg().Scope().Lookup("Goexit") && !asserted[n] {
						pw.errorf(n, "ownership: runtime.%s is unsupported", obj.Name())
					}
				}
			case *syntax.ImportDecl:
				// A blank import can accompany unused linkname declarations.
				// It cannot supply an identifier, including to generic bodies.
				if path := ownershipImportPath(n); path == "unsafe" && (n.LocalPkgName == nil || n.LocalPkgName.Value != "_") {
					if pw.checkAddressUses(p.file) {
						addressed = true
					} else {
						pw.errorf(n, "ownership: import of %q is unsupported", path)
					}
				}
			case *syntax.FuncDecl:
				if n.Body != nil {
					main := pw.curpkg.Path() == "main"
					fn := pw.info.Defs[n.Name]
					entry := n.Recv == nil && main && (n.Name.Value == "main" || launchers[fn])
					dependency := !main && base.Flag.Cfg.OwnershipRoots != nil
					if !entry && (main || dependency && n.Recv != nil) && pw.workerParent(n) {
						pw.allowChildLaunches(n.Body, allowed)
					} else if dependency && fn != nil && fn.Exported() && len(n.TParamList) == 0 {
						// A selected dependency can supply a typed launch
						// body. A method must first bind to a private record.
						// Only the executable can verify the worker graph.
						for _, stmt := range n.Body.List {
							pw.allowEntryLaunch(stmt, allowed)
						}
					}
				}
			case *syntax.CallStmt:
				if n.Tok == syntax.Go && !allowed[n] {
					pw.errorf(n, "ownership: goroutines are unsupported outside direct worker spawns in main or a checked parent")
				}
			}
			return true
		})
	}
	if addressed && base.Errors() == 0 {
		// unsafe supplies no code or initialization. Keep its types in
		// export data. Every executable use still needs an IR proof.
		typecheck.Target.Imports = slices.DeleteFunc(typecheck.Target.Imports, func(p *types.Pkg) bool { return p.Path == "unsafe" })
	}
}

// Check writes and address taking before folding. Look through field
// selections, but stop at local copies of a feature. The IR audit
// independently checks imported templates and lowered assignments.
func (pw *pkgWriter) checkCPUWrite(lhs syntax.Expr) {
	for _, x := range syntax.UnpackListExpr(lhs) {
		for {
			sel, ok := syntax.Unparen(x).(*syntax.SelectorExpr)
			if !ok {
				break
			}
			if v, ok := pw.info.Uses[sel.Sel].(*types2.Var); ok && !v.IsField() {
				pw.rejectCPUWrite(sel.Sel, v)
				break
			}
			x = sel.X
		}
		if id, ok := syntax.Unparen(x).(*syntax.Name); ok {
			if v, ok := pw.info.Uses[id].(*types2.Var); ok {
				pw.rejectCPUWrite(id, v)
			}
		}
	}
}

func (pw *pkgWriter) rejectCPUWrite(id *syntax.Name, v *types2.Var) {
	if v.Pkg() != nil && v.Pkg().Path() == "internal/cpu" {
		pw.errorf(id, "ownership: CPU feature storage is read-only")
	}
}

// A runtime-provided clock has an existing definition at its public
// link name. Give the checked implementation a distinct private symbol
// before writing export data, so even an imported body cannot select
// the ordinary runtime definition. Accept only the original declaration.
func (pw *pkgWriter) bindOwnershipClock() {
	if !base.Flag.Std || pw.curpkg.Path() != objabi.OwnershipClockPackage {
		return
	}
	fn, ok := pw.curpkg.Scope().Lookup("monoTime").(*types2.Func)
	if !ok {
		return
	}
	link, ok := pw.linknames[fn]
	d := pw.funDecls[fn]
	if !ok || link.std || link.remote != pw.curpkg.Path()+".monoTime" || d == nil || d.Body != nil || len(d.TParamList) != 0 {
		base.Errorf("ownership: invalid monotonic clock declaration")
		return
	}
	link.remote = objabi.OwnershipClockSymbol
	pw.linknames[fn] = link
}

// Only descend through the structured statements in the launch plan.
// The IR pass verifies the trip counts, arguments, target and lifetime
// of the shared capture. A function literal has its own launch scope.
func (pw *pkgWriter) allowChildLaunches(stmt syntax.Stmt, allowed map[*syntax.CallStmt]bool) {
	switch n := stmt.(type) {
	case *syntax.CallStmt:
		if n.Tok == syntax.Go {
			allowed[n] = true
		}
	case *syntax.BlockStmt:
		for _, s := range n.List {
			pw.allowChildLaunches(s, allowed)
		}
	case *syntax.IfStmt:
		pw.allowChildLaunches(n.Then, allowed)
		pw.allowChildLaunches(n.Else, allowed)
	case *syntax.ForStmt:
		// Condition-only loops have no launch index. The typed pass
		// checks each iteration independently, including its backedges.
		if pw.launchLoop(n) || n.Init == nil && n.Post == nil && (n.Cond == nil || pw.info.Types[n.Cond].Value == nil) {
			pw.allowChildLaunches(n.Body, allowed)
		}
	case *syntax.SwitchStmt:
		if _, ok := n.Tag.(*syntax.TypeSwitchGuard); ok {
			return
		}
		for _, c := range n.Body {
			for _, s := range c.Body {
				pw.allowChildLaunches(s, allowed)
			}
		}
	}
}

func (pw *pkgWriter) workerParent(decl *syntax.FuncDecl) bool {
	fn, ok := pw.info.Defs[decl.Name].(*types2.Func)
	if !ok {
		return false
	}
	sig := fn.Signature()
	if sig.TypeParams().Len() != 0 || sig.Results().Len() != 0 {
		return false
	}
	// A fixed pointer receiver can become a plain worker after
	// binding. Only the typed pass can prove its storage identity.
	if sig.Recv() != nil {
		ptr, ok := types2.Unalias(sig.Recv().Type()).(*types2.Pointer)
		if !ok || sig.RecvTypeParams().Len() != 0 {
			return false
		}
		// A method can also receive its worker handles from fields
		// of the receiver. The IR pass verifies each forwarding edge.
		if rec, ok := ptr.Elem().Underlying().(*types2.Struct); ok {
			for i := range rec.NumFields() {
				if _, ok := rec.Field(i).Type().Underlying().(*types2.Chan); ok {
					return true
				}
			}
		}
	}
	for i := range sig.Params().Len() {
		if _, ok := sig.Params().At(i).Type().Underlying().(*types2.Chan); ok {
			return true
		}
	}
	return false
}

// Only let a three-clause launch reach the typed pass when its
// condition tests the loop variable. A constant false condition could
// otherwise erase the entire body before we check the launch.
func (pw *pkgWriter) launchLoop(loop *syntax.ForStmt) bool {
	if _, ok := loop.Init.(*syntax.RangeClause); ok {
		return true
	}
	init, ok := loop.Init.(*syntax.AssignStmt)
	if !ok || init.Op != syntax.Def || loop.Cond == nil || loop.Post == nil {
		return false
	}
	key, ok := init.Lhs.(*syntax.Name)
	if !ok || pw.info.Defs[key] == nil {
		return false
	}
	test, ok := syntax.Unparen(loop.Cond).(*syntax.Operation)
	if !ok || test.Op != syntax.Lss && test.Op != syntax.Gtr {
		return false
	}
	counter := test.X
	if test.Op == syntax.Gtr {
		counter = test.Y
	}
	x, ok := syntax.Unparen(counter).(*syntax.Name)
	return ok && pw.info.Uses[x] == pw.info.Defs[key]
}

// A direct spawn may lead a range with ordinary work following it.
// A repeated WaitGroup can instead have several launch sites
// before its Wait. Only the typed pass can verify the group identity,
// registration counts, deferred Done calls and complete drain.
func (pw *pkgWriter) allowEntryLaunch(stmt syntax.Stmt, allowed map[*syntax.CallStmt]bool) {
	loop, ok := stmt.(*syntax.ForStmt)
	if !ok {
		pw.allowRegistration(stmt, allowed)
		return
	}
	if !pw.launchLoop(loop) {
		return
	}
	body := loop.Body.List
	if len(body) == 0 {
		return
	}
	// Permit one direct launch. Input preparation can precede it
	// in a range. The typed pass checks the path and range key.
	if call, ok := body[0].(*syntax.CallStmt); ok && call.Tok == syntax.Go {
		allowed[call] = true
	} else if _, ok := loop.Init.(*syntax.RangeClause); ok && len(body) > 1 {
		if call, ok := body[len(body)-1].(*syntax.CallStmt); ok && call.Tok == syntax.Go {
			allowed[call] = true
		}
	}
	// The final Wait bounds all possible registration intervals. The
	// typed pass checks intervening parent work and each matching drain.
	for i := len(body) - 1; i > 0; i-- {
		if pw.groupCall(body[i], "Wait", 0) {
			for _, n := range body[:i] {
				pw.allowRegistration(n, allowed)
			}
			break
		}
	}
	pw.allowRegistration(stmt, allowed)
}

// Only a direct go statement or a single launch range can contain
// an explicit registration. Never descend through a branch or closure.
func (pw *pkgWriter) allowRegistration(stmt syntax.Stmt, allowed map[*syntax.CallStmt]bool) {
	if r, ok := stmt.(*syntax.ForStmt); ok {
		if !pw.launchLoop(r) {
			return
		}
		body := r.Body.List
		if len(body) == 2 && pw.groupCall(body[0], "Add", 1) {
			body = body[1:]
		}
		if len(body) != 1 {
			return
		}
		stmt = body[0]
	}
	if call, ok := stmt.(*syntax.CallStmt); ok && call.Tok == syntax.Go {
		allowed[call] = true
	}
}

func (pw *pkgWriter) groupCall(stmt syntax.Stmt, method string, arity int) bool {
	expr, ok := stmt.(*syntax.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expr.X.(*syntax.CallExpr)
	if !ok || len(call.ArgList) != arity {
		return false
	}
	sel, ok := call.Fun.(*syntax.SelectorExpr)
	if !ok || sel.Sel.Value != method {
		return false
	}
	fn, ok := pw.info.Uses[sel.Sel].(*types2.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "sync" || fn.Signature().Recv() == nil {
		return false
	}
	ptr, ok := fn.Signature().Recv().Type().(*types2.Pointer)
	if !ok {
		return false
	}
	named, ok := ptr.Elem().(*types2.Named)
	return ok && named.Obj() == fn.Pkg().Scope().Lookup("WaitGroup")
}

// A generic body may first be instantiated in a different package. Retain
// the local callees it references even when there is no local IR for the
// caller. Return its local variable references separately. An importer
// can select a callback just to register it, but a generic reference
// in its defining package may actually read it.
func (pw *pkgWriter) keepOwnershipHelpers(roots map[string]bool) map[string]bool {
	var globals map[string]bool
	for fn, decl := range pw.funDecls {
		sig := fn.Signature()
		if decl.Body == nil || sig.TypeParams().Len()+sig.RecvTypeParams().Len() == 0 {
			continue
		}
		syntax.Inspect(decl.Body, func(n syntax.Node) bool {
			if name, ok := n.(*syntax.Name); ok {
				switch obj := pw.info.Uses[name].(type) {
				case *types2.Func:
					if obj.Pkg() == pw.curpkg {
						key := obj.Name()
						if obj.Signature().Recv() != nil {
							key = "." + key
						}
						roots[key] = true
					}
				case *types2.Var:
					if obj.Parent() == pw.curpkg.Scope() {
						roots[obj.Name()] = true
						if globals == nil {
							globals = make(map[string]bool)
						}
						globals[obj.Name()] = true
					}
				}
			}
			return true
		})
	}
	return globals
}

// A final conditional in main can guard a suffix of the launch
// sequence. Do not cross a loop, closure, join point or a folded
// condition. The typed pass must still linearize every live site.
func (pw *pkgWriter) allowLaunchTail(body []syntax.Stmt, calls map[*syntax.CallStmt]bool) {
	if len(body) == 0 {
		return
	}
	branch, ok := body[len(body)-1].(*syntax.IfStmt)
	if !ok || branch.Cond.GetTypeInfo().Value != nil {
		return
	}
	for _, arm := range []syntax.Stmt{branch.Then, branch.Else} {
		var list []syntax.Stmt
		switch arm := arm.(type) {
		case *syntax.BlockStmt:
			list = arm.List
		case *syntax.IfStmt:
			list = []syntax.Stmt{arm}
		}
		for _, stmt := range list {
			pw.allowEntryLaunch(stmt, calls)
		}
		pw.allowLaunchTail(list, calls)
	}
}

// A launcher can be reached only through synchronous calls in the
// outer block of main or of another launcher. Count all source uses
// before folding, including aliases and references on dead edges.
// Visit a body only when every incoming reference has been accounted
// for. Neither an unreachable caller nor a cycle can unlock a body.
func (pw *pkgWriter) entryLaunchers(allowed map[*syntax.CallStmt]bool) map[types2.Object]bool {
	if pw.curpkg.Path() != "main" {
		return nil
	}
	main, _ := pw.curpkg.Scope().Lookup("main").(*types2.Func)
	if main == nil {
		return nil
	}
	remaining := make(map[*types2.Func]int)
	for _, obj := range pw.info.Uses {
		if fn, ok := obj.(*types2.Func); ok && pw.funDecls[fn] != nil {
			remaining[fn]++
		}
	}
	// Count ordinary calls and launches independently. A function
	// referenced in both roles cannot become a worker entry or
	// an ordinary launcher. The typed pass rechecks the final IR.
	launches := maps.Clone(remaining)
	sites := make(map[types2.Object]bool)
	work := []*types2.Func{main}
	for len(work) != 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		d := pw.funDecls[fn]
		if d == nil || d.Body == nil {
			continue
		}
		calls := make(map[*syntax.CallStmt]bool)
		if fn == main || sites[fn] {
			if fn == main {
				pw.allowLaunchTail(d.Body.List, calls)
			}
			for _, stmt := range d.Body.List {
				pw.allowEntryLaunch(stmt, calls)
				name := launchName(stmt)
				target, _ := pw.info.Uses[name].(*types2.Func)
				if target == nil || target == main || target.Exported() || pw.funDecls[target] == nil || target.Signature().TypeParams().Len() != 0 {
					continue
				}
				remaining[target]--
				if remaining[target] == 0 {
					sites[target] = true
					work = append(work, target)
				}
			}
		} else {
			// The only references to this function are direct go
			// statements in already admitted callers.
			pw.allowChildLaunches(d.Body, calls)
		}
		for stmt := range calls {
			allowed[stmt] = true
			call, ok := syntax.Unparen(stmt.Call).(*syntax.CallExpr)
			if !ok {
				continue
			}
			name, _ := syntax.Unparen(call.Fun).(*syntax.Name)
			target, _ := pw.info.Uses[name].(*types2.Func)
			if target == nil || target == main || pw.funDecls[target] == nil || target.Signature().TypeParams().Len() != 0 || target.Signature().Results().Len() != 0 {
				continue
			}
			launches[target]--
			if launches[target] == 0 {
				work = append(work, target)
			}
		}
	}
	return sites
}

func launchName(stmt syntax.Stmt) *syntax.Name {
	var x syntax.Expr
	switch s := stmt.(type) {
	case *syntax.ExprStmt:
		x = s.X
	case *syntax.AssignStmt:
		if s.Op != 0 && s.Op != syntax.Def {
			return nil
		}
		if _, ok := s.Lhs.(*syntax.Name); !ok {
			return nil
		}
		x = s.Rhs
	case *syntax.IfStmt:
		if s.Init != nil {
			return nil
		}
		x = launchOperand(s.Cond)
	case *syntax.ReturnStmt:
		x = s.Results
	default:
		return nil
	}
	if c, ok := syntax.Unparen(x).(*syntax.CallExpr); ok {
		name, _ := syntax.Unparen(c.Fun).(*syntax.Name)
		return name
	}
	return nil
}

// Match launcherCall in the ownership pass. Only the left operand
// necessarily executes, even in a nested short-circuit condition.
func launchOperand(x syntax.Expr) syntax.Expr {
	for {
		op, ok := syntax.Unparen(x).(*syntax.Operation)
		if !ok {
			return x
		}
		switch op.Op {
		case syntax.Not, syntax.AndAnd, syntax.OrOr,
			syntax.Eql, syntax.Neq, syntax.Lss, syntax.Leq, syntax.Gtr, syntax.Geq:
			x = op.X
		default:
			return x
		}
	}
}
