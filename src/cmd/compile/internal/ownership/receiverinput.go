// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A record can combine address-sensitive state with immutable inputs.
// Leave the former in its original protection domain. Send the latter
// through the same argument and cancellation checks as explicit inputs.
type receiverField struct {
	root  *ir.Name
	field *types.Field
}

type receiverInputs struct {
	fields    map[receiverField]*ir.Name
	arguments map[*ir.Func][]*ir.Name
	mutable   ir.NameSet // receiver-local channel bindings with stores
	private   ir.NameSet // distinct bindings introduced for the receiver
	order     []*ir.Name
}

func inputLiteral(n ir.Node) bool {
	lit, ok := n.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT {
		return false
	}
	for _, e := range lit.List {
		t := e.(*ir.StructKeyExpr).Field.Type
		if !t.IsChan() && !ValueCapture(t) {
			return false
		}
	}
	return true
}

// A direct selector needs a shared publication cell only if the field
// can change and a closure can observe it. Promoting every enclosing
// record would also change the lifetime and guard requirements of
// unrelated fields, even for a channel that is never replaced.
func (p *syncMethods) bindPublishedFields() bool {
	if len(p.locals) == 0 {
		return false
	}
	records := syncRecords{contains: make(map[*types.Type]bool)}
	field := func(n ir.Node) receiverField {
		sel, ok := n.(*ir.SelectorExpr)
		if !ok || sel.Op() != ir.ODOT && sel.Op() != ir.ODOTPTR || !sel.Type().IsChan() && !snapshotType(sel.Type()) {
			return receiverField{}
		}
		x, ok := sel.X.(*ir.Name)
		if !ok || p.locals[x.Canonical()] == nil {
			return receiverField{}
		}
		t := x.Type()
		if t.IsPtr() {
			t = t.Elem()
		}
		if !records.aggregate(t) {
			return receiverField{}
		}
		return receiverField{x.Canonical(), sel.Selection}
	}
	written := make(map[receiverField]bool)
	var observed []receiverField
	for _, fn := range p.pkg.Funcs {
		ir.Visit(fn, func(n ir.Node) {
			// Taking the address permits an indirect store.
			storageTargets(n, func(dst ir.Node) {
				if f := field(dst); f.root != nil {
					written[f] = true
				}
			})
			if fn.ClosureParent != nil {
				if f := field(n); f.root != nil {
					observed = append(observed, f)
				}
			}
		})
	}
	// Allocate in source order, independent of the order of the maps.
	direct := false
	for _, f := range observed {
		if written[f] {
			p.location(f.root)
			direct = true
		}
	}
	return direct
}

// Scalar writes require a protection domain. Channel writes instead
// require a separate binding, even when the initializer is a local name.
// An explicit initial value alone does not make a field immutable.
// Track each root separately, including writes in specialized methods
// and closures. The lock audit must still account for every access.
func (p *syncMethods) mutableFields() map[receiverField]bool {
	written := make(map[receiverField]bool)
	records := syncRecords{contains: make(map[*types.Type]bool)}
	store := func(n ir.Node) bool {
		sel, ok := n.(*ir.SelectorExpr)
		if !ok || sel.Op() != ir.ODOT && sel.Op() != ir.ODOTPTR || !scalar(sel.Type()) && !sel.Type().IsChan() {
			return false
		}
		if x, ok := sel.X.(*ir.Name); ok {
			if root, _ := p.roots[x.Canonical()].(*ir.Name); root != nil && (sel.Type().IsChan() || records.aggregate(root.Type())) {
				written[receiverField{root, sel.Selection}] = true
			}
		}
		return false // visit every destination of a parallel assignment
	}
	for _, fn := range p.pkg.Funcs {
		ir.Visit(fn, func(n ir.Node) { writesTarget(n, store) })
	}
	return written
}

// Evaluate the literal exactly once, at the original declaration. Even
// an unused field can have side effects. A channel name must be the
// original handle, never a second creation or a new ownership root.
func (in *receiverInputs) declare(p *syncMethods, main *ir.Func) {
	written := p.mutableFields()
	rewriteStatements(main, func(n ir.Node) ir.Nodes {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return nil
		}
		x, ok := as.X.(*ir.Name)
		if !ok || p.locals[x] != as || p.roots[x] == nil {
			return nil
		}
		var body ir.Nodes
		for key, value := range recordElements(main, as.Y) {
			field := receiverField{p.roots[x].(*ir.Name), key.field}
			if written[field] && !key.field.Type.IsChan() {
				pos := value.Pos()
				dst := typecheck.Expr(ir.NewSelectorExpr(pos, ir.OXDOT, field.root, key.field.Sym))
				body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, dst, value)))
				continue
			}
			if in.fields == nil {
				in.fields = make(map[receiverField]*ir.Name)
			}
			t := key.field.Type
			source, _ := value.(*ir.Name)
			if written[field] || !t.IsChan() || source == nil || source.Curfn != main || source.Class != ir.PAUTO || !types.Identical(source.Type(), t) || ir.Reassigned(source) {
				source = main.NewLocal(value.Pos(), typecheck.LookupNum(".receiverInput", len(in.order)), t)
				init := ir.NewAssignStmt(value.Pos(), source, value)
				init.Def = true
				source.Defn = init
				in.private.Add(source)
				init.PtrInit().Append(ir.NewDecl(value.Pos(), ir.ODCL, source))
				body.Append(typecheck.Stmt(init))
			}
			if written[field] {
				in.mutable.Add(source)
			}
			in.fields[field] = source
			if !slices.Contains(in.order, source) {
				in.order = append(in.order, source)
			}
		}
		return body
	})
}

func (in *receiverInputs) field(n ir.Node) *ir.Name {
	sel, ok := n.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOT || len(sel.Init()) != 0 || sel.Prealloc != nil {
		return nil
	}
	x, _ := sel.X.(*ir.Name)
	return in.fields[receiverField{x, sel.Selection}]
}

// A pointer to a subfield would also allow a write to the snapshot.
func (in *receiverInputs) store(n ir.Node) bool {
	for n != nil {
		switch n.Op() {
		case ir.ODOT:
			if in.field(n) != nil {
				return true
			}
			n = n.(*ir.SelectorExpr).X
		case ir.OINDEX:
			n = n.(*ir.IndexExpr).X
		case ir.OCONVNOP:
			n = n.(*ir.ConvExpr).X
		case ir.OPAREN:
			n = n.(*ir.ParenExpr).X
		default:
			return false
		}
	}
	return false
}

type receiverUse struct {
	fn     *ir.Func
	source *ir.Name
}

type receiverPlan struct {
	published ir.NameSet
	needed    map[receiverUse]bool
	calls     map[*ir.Func]int
}

// Compute the inputs required by each method, including those only
// forwarded to a descendant. Iterate over the reverse call graph so a
// recursive component reaches a fixed point without cloning any bodies.
func (in *receiverInputs) plan(pkg *ir.Package) receiverPlan {
	var rebound ir.NameSet
	parents := make(map[*ir.Func][]*ir.Func)
	calls := make(map[*ir.Func]int)
	needed := make(map[receiverUse]bool)
	var queue []receiverUse
	require := func(fn *ir.Func, source *ir.Name) {
		u := receiverUse{fn, source}
		if !needed[u] {
			needed[u] = true
			queue = append(queue, u)
		}
	}
	for _, fn := range pkg.Funcs {
		if fn.ClosureParent != nil {
			parents[fn] = append(parents[fn], fn.ClosureParent)
		}
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			if writesTarget(n, in.store) || n.Op() == ir.OADDR && in.store(n.(*ir.AddrExpr).X) {
				// A single writer in the declaring frame can either
				// rebind a local or publish a new identity to readers.
				// Taking the address would bypass both proofs.
				var x *ir.Name
				if as, ok := n.(*ir.AssignStmt); ok && as.Op() == ir.OAS {
					x = in.field(as.X)
				}
				if x == nil || !in.private.Has(x) || !x.Type().IsChan() {
					reject(n, "initialized receiver input must remain immutable")
					return true
				}
				rebound.Add(x)
			}
			if source := in.field(n); source != nil {
				require(fn, source)
				return false
			}
			if target := directTarget(n); target != nil {
				parents[target] = append(parents[target], fn)
				calls[target]++
			}
			return ir.DoChildrenWithHidden(n, visit)
		}
		visit(fn)
	}

	var published ir.NameSet
	for i := 0; i < len(queue); i++ {
		u := queue[i]
		if u.fn == u.source.Curfn {
			continue
		}
		if rebound.Has(u.source) {
			published.Add(u.source)
			continue
		}
		for _, parent := range parents[u.fn] {
			require(parent, u.source)
		}
	}
	return receiverPlan{needed: needed, calls: calls, published: published}
}

// A signature may only change on a private body whose references
// are all known calls. No function value may retain the old ABI.
func (in *receiverInputs) lift(p *syncMethods) {
	plan := in.plan(p.pkg)
	if len(plan.published) != 0 && base.Errors() == 0 {
		in.publishChannels(p.pkg, plan.published)
		if base.Errors() != 0 {
			return
		}
		plan = in.plan(p.pkg)
		if len(plan.published) != 0 {
			for x := range plan.published {
				reject(x, "unresolved shared channel binding")
				return
			}
		}
	}
	if base.Errors() != 0 {
		return
	}
	refs := functionReferences(p.pkg)
	var unused ir.NameSet
	for field := range in.fields {
		unused.Add(field.root)
	}
	in.arguments = make(map[*ir.Func][]*ir.Name)
	instances := make(map[*ir.Func]bool)
	for _, fn := range p.instances {
		instances[fn] = true
	}
	bindings := make(map[receiverUse]*ir.Name)
	var bind func(receiverUse) *ir.Name
	bind = func(u receiverUse) *ir.Name {
		if x := bindings[u]; x != nil {
			return x
		}
		if u.fn == u.source.Curfn {
			return u.source
		}
		if parent := u.fn.ClosureParent; parent != nil {
			x := ir.NewClosureVar(u.source.Pos(), u.fn, bind(receiverUse{parent, u.source}))
			bindings[u] = x
			return x
		}
		base.FatalfAt(u.fn.Pos(), "missing receiver input")
		return nil
	}
	for _, fn := range p.pkg.Funcs {
		if fn.ClosureParent != nil || frameMain(fn) {
			continue
		}
		for _, source := range in.order {
			u := receiverUse{fn, source}
			if !plan.needed[u] {
				continue
			}
			if !instances[fn] || plan.calls[fn] != refs[fn] {
				reject(fn, "receiver inputs require direct calls or worker launches")
				return
			}
			in.arguments[fn] = append(in.arguments[fn], source)
		}
		addReceiverParams(fn, in.arguments[fn], bindings)
	}
	for _, fn := range p.pkg.Funcs {
		in.rewrite(fn, unused, bind)
	}

	// A record consisting entirely of inputs needs no shared cell.
	p.pkg.Externs = slices.DeleteFunc(p.pkg.Externs, unused.Has)
}

// Keep the explicit and replayed signatures in the same field order.
func addReceiverParams(fn *ir.Func, sources []*ir.Name, bindings map[receiverUse]*ir.Name) {
	if len(sources) == 0 {
		return
	}
	var args workerParams
	sig := fn.Type()
	for i, source := range sources {
		bindings[receiverUse{fn, source}] = args.add(fn, sig.NumParams()+i, source)
	}
	fn.Dcl = slices.Insert(fn.Dcl, sig.NumParams(), args.decls...)
	fn.Nname.SetType(types.NewSignature(nil, slices.Concat(sig.Params(), args.fields), sig.Results()))
}

func (in *receiverInputs) rewrite(fn *ir.Func, unused ir.NameSet, bind func(receiverUse) *ir.Name) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if x := in.field(n); x != nil {
			return bind(receiverUse{fn, x})
		}
		if x, ok := n.(*ir.Name); ok {
			delete(unused, x)
		}
		if target := directTarget(n); target != nil {
			call := n.(*ir.CallExpr)
			for _, source := range in.arguments[target] {
				call.Args.Append(bind(receiverUse{fn, source}))
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
}
