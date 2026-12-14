// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"slices"
)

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
	for _, x := range pkg.Externs {
		if x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Sym().Linkname != "" ||
			x.Embed != nil || x.Addrtaken() || ir.IsBlank(x) || roots[x.Sym().Name] || scalar(x.Type()) || privateTable(x) {
			continue
		}
		def, ok := x.Defn.(*ir.AssignStmt)
		if !ok || def.X != x || def.Y == nil || len(def.Init()) != 0 || !inertInitializer(def.Y) {
			continue
		}
		if pending == nil {
			pending = make(pendingInitializers)
		}
		pending[x] = def
	}
	return pending
}

// A direct constructor must consist solely of a return of a literal,
// possibly built from its parameters. Do not follow nested calls or
// consider arbitrary functions pure merely because their result is unused.
func inertInitializer(v ir.Node) bool {
	call, ok := v.(*ir.CallExpr)
	if !ok {
		return inertValue(v, nil)
	}
	target, ok := call.Fun.(*ir.Name)
	if call.Op() != ir.OCALLFUNC || !ok || target.Class != ir.PFUNC || target.Func == nil || len(target.Init()) != 0 ||
		call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.KeepAlive) != 0 || call.RType != nil || call.DeferAt != nil {
		return false
	}
	fn := target.Func
	if !concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || fn.Type().IsVariadic() ||
		len(fn.Body) != 1 || len(call.Args) != fn.Type().NumParams() {
		return false
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || !inertValue(ret.Results[0], fn) {
		return false
	}
	return !slices.ContainsFunc(call.Args, func(a ir.Node) bool { return !inertValue(a, nil) })
}

func inertValue(v ir.Node, fn *ir.Func) bool {
	if len(v.Init()) != 0 {
		return false
	}
	switch v.Op() {
	case ir.ONAME:
		x := v.(*ir.Name)
		// A read of another package variable has no effects. Its own
		// initializer is checked separately, even if this read is dropped.
		return x.Class == ir.PFUNC || fn != nil && x.Class == ir.PPARAM && x.Curfn == fn ||
			fn == nil && x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && x.Sym().Linkname == ""
	case ir.OADDR:
		// Interface conversions carry static type and itab addresses.
		x := v.(*ir.AddrExpr).X
		return x.Op() == ir.OLINKSYMOFFSET && len(x.Init()) == 0
	case ir.ONEW:
		return validOwnedBytes(v.Type().Elem().Size()) && plain(v.Type().Elem())
	case ir.OLITERAL, ir.ONIL:
		return true
	case ir.OMAPLIT:
		// Restrict keys to types whose hash and equality cannot panic.
		if key := v.Type().Key(); !key.IsString() && !scalar(key) {
			return false
		}
		fallthrough
	case ir.OSLICELIT, ir.OCONVIFACE, ir.OCONVNOP, ir.OSTRUCTLIT, ir.OPTRLIT, ir.OSTRUCTKEY, ir.OARRAYLIT, ir.OKEY:
		return !ir.DoChildrenWithHidden(v, func(child ir.Node) bool { return !inertValue(child, fn) })
	}
	return false
}
