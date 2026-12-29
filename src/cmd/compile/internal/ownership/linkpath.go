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

// A projection returns an existing link, possibly through other links.
// The referent has no fixed offset from the argument. Keep the typed
// path until the caller can resolve the actual objects and their loans.
// A private builder owns its backing store. Its view operation has
// a distinct lifetime contract and must keep its own method summary.
// This signature only requests a body. It never certifies a borrow.
func linkSignature(fn *ir.Func) bool {
	t := fn.Type()
	return !t.HasShape() && linkTypes(t, t.RecvParams())
}

// Keep the dictionary out of the data path. Check only the signature
// here so diagnostics can still identify a projection after its
// template body has been removed.
func linkShape(t *types.Type) bool {
	return shapeFunction(t) && linkTypes(t, t.Params()[1:])
}

func linkTypes(t *types.Type, args []*types.Field) bool {
	// Every record must supply at least one result. Dropping even
	// an unused argument could erase a fault or an ownership check.
	if t.IsVariadic() || len(args) == 0 || len(args) > t.NumResults() {
		return false
	}
	for _, arg := range args {
		p := arg.Type
		if !p.IsPtr() || builderType(p.Elem()) || !(p.Elem().IsStruct() || t.HasShape() && recordType(p.Elem())) {
			return false
		}
	}
	for _, r := range t.Results() {
		if !linkResult(r.Type) {
			return false
		}
	}
	return true
}

func linkResult(t *types.Type) bool { return t.IsPtr() || view(t) }

// Each result keeps its own origin. The index includes any explicit
// receiver or dictionary in the call's argument list.
type linkProjection struct {
	param int
	path  []recordKey
}

type linkPaths map[*ir.Func][]linkProjection

func linkCandidate(fn *ir.Func) bool {
	if len(fn.Body) == 0 || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	sig := fn.Type()
	if !(shapeBody(fn) && linkShape(sig) || concreteDeclaration(fn) && linkSignature(fn)) {
		return false
	}
	for _, arg := range sig.RecvParams()[firstDataParam(fn):] {
		x, ok := arg.Nname.(*ir.Name)
		if !ok || x.Curfn != fn || x.Class != ir.PPARAM || x.IsClosureVar() || x.Addrtaken() || !recordType(arg.Type.Elem()) {
			return false
		}
	}
	return true
}

// Trace each result back to the parameter it borrows. Only simple
// declarations may precede the return. Account for all of them, even
// if two results traverse the same local or arrive in reverse order.
func (paths linkPaths) resolve(fn *ir.Func, budget *int) []linkProjection {
	last := len(fn.Body) - 1
	ret, ok := fn.Body[last].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != fn.Type().NumResults() {
		return nil
	}
	values := ret.Results
	if call := linkTupleCall(fn, values); call != nil {
		values = paths.project(fn, call, values, budget)
		if values == nil {
			return nil
		}
	}
	var defs map[*ir.Name]ir.Node
	if last != 0 {
		defs = make(map[*ir.Name]ir.Node, last)
		for _, stmt := range fn.Body[:last] {
			x, v := shortDefinition(fn, stmt)
			if x == nil || !linkResult(x.Type()) || !types.IdenticalStrict(x.Type(), v.Type()) {
				return nil
			}
			defs[x] = v
		}
	}
	params := fn.Type().RecvParams()
	first := firstDataParam(fn)
	origins := make(map[*ir.Name]int, len(params)-first)
	for i, p := range params[first:] {
		origins[p.Nname.(*ir.Name)] = i + first
	}
	var used ir.NameSet
	results := make([]linkProjection, len(values))
	for i, n := range values {
		if !types.IdenticalStrict(n.Type(), fn.Type().Result(i).Type) {
			return nil
		}
		var path []recordKey
		for {
			if len(n.Init()) != 0 {
				return nil
			}
			if x, ok := n.(*ir.Name); ok {
				used.Add(x)
				if v := defs[x]; v != nil {
					*budget--
					if *budget < 0 {
						reject(x, "record projection graph exceeds the checked expansion budget")
						return nil
					}
					n = v
					continue
				}
				index, ok := origins[x]
				if !ok || len(path) == 0 {
					return nil
				}
				slices.Reverse(path)
				results[i] = linkProjection{index, path}
				break
			}
			if call, ok := n.(*ir.CallExpr); ok {
				v := paths.project(fn, call, ir.Nodes{call}, budget)
				if v == nil {
					return nil
				}
				n = v[0]
				continue
			}
			base, key := recordStep(n)
			if base == nil || !recordOperand(base.Type()) {
				return nil
			}
			path = append(path, key)
			n = base
		}
	}
	if len(used) != len(defs)+len(origins) {
		return nil
	}
	return results
}

// Verify the whole call before exposing any result. Several paths can
// use the same argument only when reading it again is unobservable.
func (paths linkPaths) project(fn *ir.Func, call *ir.CallExpr, values ir.Nodes, budget *int) ir.Nodes {
	target := staticTarget(call)
	links := paths[target]
	if len(links) == 0 || len(links) != len(values) || call.GoDefer || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 ||
		call.IsDDD || len(call.Init()) != 0 || len(call.Fun.Init()) != 0 {
		return nil
	}
	sig := target.Type()
	params := sig.RecvParams()
	if len(call.Args) != len(params) || firstDataParam(target) != 0 && !(&checker{fn: fn}).dictionaryArg(call, target, call.Args[0]) {
		return nil
	}
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok {
		if sig.Recv() == nil || sel.Selection == nil || sel.Selection.Nname != target.Nname ||
			!types.IdenticalStrict(sel.X.Type(), sig.Recv().Type) {
			return nil
		}
	} else if call.Fun != target.Nname {
		return nil
	}
	out := make(ir.Nodes, len(links))
	for i, link := range links {
		arg := call.Args[link.param]
		if len(links) > 1 && (arg.Op() != ir.ONAME || len(arg.Init()) != 0) {
			return nil
		}
		if budget != nil {
			*budget -= len(link.path)
			if *budget < 0 {
				reject(call, "record projection graph exceeds the checked expansion budget")
				return nil
			}
		}
		x := link.project(call, params[link.param].Type, arg)
		if x == nil || !types.IdenticalStrict(x.Type(), values[i].Type()) {
			return nil
		}
		out[i] = x
	}
	return out
}

// Rebuild each step using the caller's fields. A generic shape can
// have different field objects even when its layout is identical.
func (link linkProjection) project(call *ir.CallExpr, t *types.Type, arg ir.Node) ir.Node {
	if !types.Identical(t, arg.Type()) {
		return nil
	}
	for _, key := range link.path {
		u := arg.Type()
		if t.IsPtr() && u.IsPtr() {
			t, u = t.Elem(), u.Elem()
		}
		if key.field != nil {
			if !t.IsStruct() || !u.IsStruct() {
				return nil
			}
			j := slices.Index(t.Fields(), key.field)
			if j < 0 || j >= u.NumFields() || key.field.Sym != u.Field(j).Sym || key.field.Offset != u.Field(j).Offset {
				return nil
			}
			arg = typecheck.DotField(call.Pos(), arg, j)
			t = key.field.Type
		} else {
			if !t.IsArray() || !u.IsArray() || t.NumElem() != u.NumElem() || !arg.Type().IsArray() {
				return nil
			}
			arg = typecheck.Expr(ir.NewIndexExpr(call.Pos(), arg, ir.NewInt(call.Pos(), key.index)))
			t = t.Elem()
		}
		if !types.Identical(t, arg.Type()) {
			return nil
		}
	}
	return arg
}

// The front end binds a tuple once. Require its original temporaries
// in order, both for forwarding returns and short declarations.
func linkTupleCall(fn *ir.Func, values ir.Nodes) *ir.CallExpr {
	if len(values) < 2 {
		return nil
	}
	inner := resultCallInit(values[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || staticTarget(call) == nil || !verifiedResultTemps(fn, call.Fun.Type(), inner, values) {
		return nil
	}
	return call
}

// A tuple is evaluated once, before any of the new names come into
// scope. Keep all paths at this statement so each resulting borrow is
// checked against the same graph state and gets its own last use.
func (paths linkPaths) tuple(fn *ir.Func, stmt ir.Node) ir.Nodes {
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok || !freshBindings(fn, as) {
		return nil
	}
	call := linkTupleCall(fn, as.Rhs)
	if call == nil {
		return nil
	}
	values := paths.project(fn, call, as.Rhs, nil)
	if values == nil {
		return nil
	}
	for _, v := range values {
		if x := recordBase(v); x == nil || x.Canonical().Class != ir.PAUTO {
			return nil
		}
	}
	as.Rhs = values
	return splitDecls(as)
}

// An enclosing operation consumes all operands before it can change
// any link. Check the operands together, including those in a tuple
// call that the front end has moved to a temporary assignment.
// Require the same simple destination paths as shared record stores.
// No call or receive on the left may compete with the projected reads.
func (paths linkPaths) consumer(fn *ir.Func, stmt ir.Node) ir.Node {
	var rhs ir.Node
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		if snapshotPlace(as.X) {
			rhs = as.Y
		}
	case *ir.AssignListStmt:
		for _, dst := range as.Lhs {
			if !snapshotPlace(dst) {
				return stmt
			}
		}
		if len(as.Rhs) > 0 {
			if inner := resultCallInit(as.Rhs[0]); inner != nil && len(inner.Rhs) == 1 {
				call, ok := inner.Rhs[0].(*ir.CallExpr)
				if ok && staticTarget(call) != nil && verifiedResultTemps(fn, call.Fun.Type(), inner, as.Rhs) {
					rhs = call
				}
			}
		}
	}
	if rhs != nil && len(rhs.Init()) == 0 {
		if rhs.Op() == ir.OCOPY {
			return rhs
		}
		if call, ok := rhs.(*ir.CallExpr); ok && !call.GoDefer && staticTarget(call) != nil && paths[staticTarget(call)] == nil {
			return call
		}
	}
	return stmt
}

// A call sequences the field read before later calls and receives.
// Expose the path only when no other operand can change that ordering.
// Keep each path at its original site, including in a short circuit.
func (paths linkPaths) expand(fn *ir.Func, stmt ir.Node) {
	switch n := stmt.(type) {
	case *ir.IfStmt:
		stmt = n.Cond
	case *ir.ForStmt:
		if n.Cond == nil {
			return
		}
		stmt = n.Cond
	default:
		switch stmt.Op() {
		case ir.OAS, ir.OAS2:
			stmt = paths.consumer(fn, stmt)
		case ir.OASOP, ir.OPRINT, ir.OPRINTLN, ir.OCALLFUNC, ir.ORETURN, ir.OCOPY:
		default:
			return
		}
	}
	found := false
	if ir.Any(stmt, func(n ir.Node) bool {
		if n == stmt || n.Op() == ir.ODCL {
			return false
		}
		if len(n.Init()) != 0 {
			return true
		}
		if c, ok := n.(*ir.CallExpr); ok {
			found = true
			return c.Op() != ir.OCALLFUNC || paths[staticTarget(c)] == nil
		}
		switch n.Op() {
		case ir.ORECV, ir.OCOPY, ir.OCLEAR, ir.OAS, ir.OAS2, ir.OASOP, ir.OAS2FUNC, ir.OCLOSURE:
			return true
		}
		return false
	}) || !found {
		return
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		ir.EditChildren(n, edit)
		if call, ok := n.(*ir.CallExpr); ok {
			if values := paths.project(fn, call, ir.Nodes{call}, nil); values != nil {
				x := values[0]
				if root := recordBase(x); root != nil && root.Canonical().Class == ir.PAUTO {
					return x
				}
			}
			reject(call, "record projection requires a direct path from a local record")
		}
		return n
	}
	ir.EditChildren(stmt, edit)
}

func lowerLinkPaths(pkg *ir.Package) {
	var candidates []*ir.Func
	candidate := make(map[*ir.Func]bool)
	var size int
	for _, fn := range pkg.Funcs {
		if linkCandidate(fn) {
			candidates = append(candidates, fn)
			candidate[fn] = true
			size += recordCost(fn)
		}
	}
	if len(candidates) == 0 {
		return
	}

	// As for record transfers, bound duplication through diamonds.
	// A cycle in the data is fine. A recursive call has no finite path.
	budget := 8 * size
	paths := make(linkPaths)
	var tuples bool
	ir.VisitFuncsBottomUp(candidates, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !candidate[fn] {
				continue
			}
			ir.WithFunc(fn, func() {
				if path := paths.resolve(fn, &budget); path != nil {
					paths[fn] = path
					tuples = tuples || len(path) > 1
					markTemplate(pkg, fn)
				}
			})
		}
	})
	if len(paths) == 0 {
		return
	}
	// Direct instantiations call the shape. A reachable wrapper would
	// allow a function value to hide the originating path.
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		return ir.Any(fn, func(n ir.Node) bool { return paths[directTarget(n)] != nil && directTarget(n).Type().HasShape() })
	})
	for _, fn := range pkg.Funcs {
		if paths[fn] != nil {
			continue
		}
		ir.WithFunc(fn, func() {
			if tuples {
				rewriteRecordCalls(fn, func(stmt ir.Node) ir.Nodes { return paths.tuple(fn, stmt) })
			}
			new(lexicalScope).walk(fn.Body, func(stmt ir.Node, _ *lexicalScope) {
				paths.expand(fn, stmt)
			})
		})
	}
}
