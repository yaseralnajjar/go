// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/token"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Membership means the declaration has no known users yet. A nil
// assignment denotes a variable with only its implicit zero value.
type pendingInitializers map[*ir.Name]*ir.AssignStmt

func (pending pendingInitializers) contains(n ir.Node) bool {
	def, ok := n.(*ir.AssignStmt)
	if !ok {
		return false
	}
	x, _ := def.X.(*ir.Name)
	return pending[x] == def
}

// A closed build need not construct an unused package value if its
// initializer can neither execute user code with effects nor panic.
// Check the typed expression before omitting any function bodies.
func unusedInitializers(pkg *ir.Package, roots map[string]bool) pendingInitializers {
	var pending pendingInitializers
	constructors := initializerScope{proof: make(initializerProof)}
	for _, x := range pkg.Externs {
		if x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Sym().Linkname != "" ||
			x.Embed != nil || x.Addrtaken() || ir.IsBlank(x) || scalar(x.Type()) || privateTable(x) {
			continue
		}
		// A selected callback declaration may only be a registration
		// target. If no retained local code uses it, the export carries
		// a no-storage obligation checked independently by each importer.
		name := x.Sym().Name
		if pkg.OwnershipGenericGlobals[name] || roots[name] && (x.Defn != nil || x.Type().Kind() != types.TFUNC || !types.IsExported(name)) {
			continue
		}
		var def *ir.AssignStmt
		if x.Defn == nil {
			// Only source variables are candidates. Keep immutable tables:
			// the linker can populate their headers at process entry.
			if x.AutoTemp() || x.Readonly() || !token.IsIdentifier(x.Sym().Name) || staticTable(x) {
				continue
			}
		} else {
			as, ok := x.Defn.(*ir.AssignStmt)
			if !ok || as.X != x || as.Y == nil || len(as.Init()) != 0 || !constructors.value(as.Y) {
				continue
			}
			def = as
		}
		if pending == nil {
			pending = make(pendingInitializers)
		}
		pending[x] = def
	}
	return pending
}

// An omitted global may depend on a tree of direct constructors.
// Cache only the proof of the function body. A call still evaluates
// all its arguments, even if the constructor ignores a parameter or
// another call to the same function already passed the check.
type initializerProof map[*ir.Func]bool

// Each call starts a fresh scope. Only completed definitions in this
// invocation can supply a local operand, even when two constructors
// share the same proof cache.
type initializerScope struct {
	proof  initializerProof
	fn     *ir.Func
	locals map[*ir.Name]bool
	decl   *ir.AssignListStmt // local parallel declaration, before any store
}

func (s initializerScope) call(call *ir.CallExpr) bool {
	fn := directTarget(call)
	if fn == nil || len(call.Fun.Init()) != 0 || call.GoDefer || call.IsDDD || call.Reshape ||
		len(call.KeepAlive) != 0 || call.RType != nil || call.DeferAt != nil ||
		!concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 ||
		fn.Type().IsVariadic() || fn.Type().NumResults() != 1 ||
		len(call.Args) != fn.Type().NumParams() {
		return false
	}
	for _, a := range call.Args {
		if !s.value(a) {
			return false
		}
	}
	if safe, seen := s.proof[fn]; seen {
		return safe
	}
	// Mark the function before visiting any definition. A recursive
	// cycle cannot establish its own termination.
	s.proof[fn] = false
	body := initializerScope{proof: s.proof, fn: fn}
	if len(fn.Body) > 1 {
		body.locals = make(map[*ir.Name]bool, len(fn.Body)-1)
	}
	for _, stmt := range fn.Body[:len(fn.Body)-1] {
		x, v := shortDefinition(fn, stmt)
		if x == nil || body.locals[x] || !body.value(v) {
			return false
		}
		body.locals[x] = true
	}
	v := singleReturn(fn.Body[len(fn.Body)-1])
	s.proof[fn] = v != nil && body.value(v)
	return s.proof[fn]
}

// Message lowering also requires an inert expression, but must not
// remove a call whose result is used. Keep that check call-free.
func inertValue(v ir.Node, fn *ir.Func) bool {
	return initializerScope{fn: fn}.value(v)
}

func (s initializerScope) value(v ir.Node) bool {
	if len(v.Init()) != 0 {
		return false
	}
	switch v.Op() {
	case ir.OCALLFUNC:
		return s.proof != nil && s.call(v.(*ir.CallExpr))
	case ir.OCLOSURE:
		// Forming a function value with no environment is as inert
		// as naming a function. Its body runs only on invocation.
		// Keep the proof local to omitted package initializers.
		return s.proof != nil && staticFunction(v)
	case ir.ONAME:
		x := v.(*ir.Name)
		if s.decl != nil {
			return (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && x.Defn != s.decl && sourceName(s.fn, x) && plain(x.Type())
		}
		// A read of another package variable has no effects. Its own
		// initializer is checked separately, even if this read is dropped.
		return x.Class == ir.PFUNC || s.locals[x] || s.fn != nil && x.Class == ir.PPARAM && x.Curfn == s.fn ||
			s.fn == nil && x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && x.Sym().Linkname == ""
	case ir.OADDR:
		// Interface conversions carry static type and itab addresses.
		x := v.(*ir.AddrExpr).X
		return x.Op() == ir.OLINKSYMOFFSET && len(x.Init()) == 0
	case ir.ONEW:
		return validOwnedBytes(v.Type().Elem().Size()) && plain(v.Type().Elem())
	case ir.OLITERAL, ir.ONIL:
		return true
	case ir.OADD, ir.OSUB, ir.OMUL, ir.OOR, ir.OAND, ir.OXOR, ir.OANDNOT,
		ir.OPLUS, ir.ONEG, ir.OBITNOT, ir.ONOT, ir.OANDAND, ir.OOROR:
		// Integer overflow is defined. Leave division, shifts,
		// indexing and all operations that can trap to the checker.
		if s.proof == nil && s.decl == nil || !scalar(v.Type()) {
			return false
		}
	case ir.OSTR2BYTES:
		return s.proof != nil && staticBytes(v)
	case ir.OMAPLIT:
		// Restrict keys to types whose hash and equality cannot panic.
		if key := v.Type().Key(); !mapKey(key) {
			return false
		}
	case ir.OSLICELIT, ir.OCONVIFACE, ir.OCONVNOP, ir.OSTRUCTLIT, ir.OPTRLIT, ir.OSTRUCTKEY, ir.OARRAYLIT, ir.OKEY:
	default:
		return false
	}
	return !ir.DoChildrenWithHidden(v, func(child ir.Node) bool { return !s.value(child) })
}

// A package function or a noncapturing function literal has a
// static function value. Exclude bound methods, wrappers, closures
// with environments and references to code outside this package.
func staticFunction(n ir.Node) bool {
	if len(n.Init()) != 0 {
		return false
	}
	var fn *ir.Func
	switch v := n.(type) {
	case *ir.Name:
		if v.Class != ir.PFUNC {
			return false
		}
		fn = v.Func
	case *ir.ClosureExpr:
		if v.Prealloc != nil || v.IsGoWrap || v.Func == nil || v.Func.OClosure != v {
			return false
		}
		fn = v.Func
	default:
		return false
	}
	return fn != nil && fn.Sym().Pkg == types.LocalPkg && fn.Sym().Linkname == "" &&
		!fn.IsClosure() && !fn.Wrapper() && !fn.Dupok() && fn.Type().Recv() == nil && !fn.Type().HasShape()
}
