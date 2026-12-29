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

// An owned argument of a direct launch can travel through a private,
// one-place channel. No worker can see the handle before the send.
// A worker that starts takes the owner into its own frame. If main
// exits first, channel teardown drops the undelivered payload.
//
// Only change a private signature after accounting for every reference.
// In particular an ordinary call must still borrow its argument.
func (tasks *taskChecks) lowerLaunchOwners(pkg *ir.Package) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	var main *ir.Func
	for _, fn := range pkg.Funcs {
		if fn.Sym().Name == "main" && concreteBody(fn) {
			main = fn
			break
		}
	}
	if main == nil {
		return
	}
	type plan struct {
		params                     []int
		launches, uses             int
		repeated, byValue, lowered bool
	}
	plans := make(map[*ir.Func]*plan)
	type site struct {
		*plan
		seeds ir.Nodes // parallel to params, nil entries need no capture
	}
	sites := make(map[*ir.GoDeferStmt]site)
	for _, stmt := range main.Body {
		for g, loop := range tasks.launchesIn(stmt) {
			if len(g.Init()) != 0 {
				continue
			}
			fn := directTarget(g.Call)
			if fn == nil || fn == main || !concreteBody(fn) || fn.Sym().Linkname != "" || types.IsExported(fn.Sym().Name) {
				continue
			}
			call := g.Call.(*ir.CallExpr)
			positions := launchOwnerParams(main, fn, call)
			if len(positions) == 0 {
				continue
			}
			p := plans[fn]
			if p == nil {
				// A worker entry requires a channel. If owners are the
				// only arguments, keep their private inboxes.
				handles := slices.ContainsFunc(fn.Type().Params(), func(f *types.Field) bool { return f.Type.IsChan() })
				p = &plan{params: positions, byValue: handles}
				plans[fn] = p
			}
			p.repeated = p.repeated || loop != nil
			s := site{plan: p}
			if p.byValue {
				for _, i := range positions {
					seed, ok := launchSeed(main, call.Args[i])
					if !ok {
						p.byValue = false
						break
					}
					s.seeds = append(s.seeds, seed)
				}
			}
			sites[g] = s
			p.launches++
		}
	}
	if len(plans) == 0 {
		return
	}

	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok {
			if x.Class == ir.PFUNC {
				if p := plans[x.Func]; p != nil {
					p.uses++
				}
			}
			return false
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			visit(stmt)
		}
	}
	for _, fn := range pkg.Funcs {
		if p := plans[fn]; p != nil && p.uses == p.launches && (!p.repeated || p.byValue) {
			ir.WithFunc(fn, func() { receiveLaunchOwners(fn, p.params, p.byValue) })
			p.lowered = true
		}
	}
	ir.WithFunc(main, func() {
		var body ir.Nodes
		for _, stmt := range main.Body {
			for g, _ := range tasks.launchesIn(stmt) {
				if p, ok := sites[g]; ok && p.lowered {
					if p.byValue {
						call := g.Call.(*ir.CallExpr)
						for j, i := range slices.Backward(p.params) {
							seed := p.seeds[j]
							if seed == nil {
								call.Args = slices.Delete(call.Args, i, i+1)
							} else {
								call.Args[i] = typecheck.Expr(seed)
							}
						}
					} else {
						body = append(body, sendLaunchOwners(main, g, p.params)...)
					}
				}
			}
			body = append(body, stmt)
		}
		main.Body = body
	})
}

// A fresh value has no earlier address or alias. Capture its
// initializer in the normal launch record and create the storage on
// worker entry. A loop cannot use a shared inbox, since another
// iteration might receive the argument. Never delay a call or a
// failing read. A large zero allocation requires no capture at all.
func launchSeed(main *ir.Func, arg ir.Node) (ir.Node, bool) {
	t := arg.Type()
	if !t.IsPtr() || t.Sym() != nil || !plain(t.Elem()) {
		return nil, false
	}
	if arg.Op() == ir.ONEW && len(arg.Init()) == 0 {
		if !ValueCapture(t.Elem()) {
			return nil, true
		}
		return ir.NewZero(arg.Pos(), t.Elem()), true
	}
	if def := newInitializer(main, arg); def != nil && localWord(def.Y) {
		return def.Y, true
	}
	// freshLaunchArgument has already excluded side effects.
	if lit := literalInitializer(arg); lit != nil {
		return lit, true
	}
	return nil, false
}

// A slice argument must still pass packet layout inference after
// launch lowering. That pass checks every producer and consumer
// before replacing the header with an owned array.
func launchOwnerType(t *types.Type) bool {
	return pointer(t) && validOwnedBytes(t.Elem().Size()) || fixedSlice(t) && scalar(t.Elem())
}

// Apart from the owners themselves, allow only stable handles, pure
// scalar expressions and reads of the outgoing payloads. Collect every
// owner before checking reads so a read may precede or follow its owner.
func launchOwnerParams(main, fn *ir.Func, call *ir.CallExpr) []int {
	sig := fn.Type()
	if sig.NumResults() != 0 || sig.IsVariadic() || sig.NumParams() != len(call.Args) || call.Fun != fn.Nname || len(call.Init()) != 0 || call.IsDDD || len(fn.Dcl) < len(call.Args) {
		return nil
	}
	var positions []int
	owners := make(map[*ir.Name]bool)
	for i, v := range call.Args {
		f := sig.Param(i)
		if !types.Identical(v.Type(), f.Type) {
			return nil
		}
		switch {
		case launchOwnerType(f.Type):
			if x, ok := v.(*ir.Name); ok {
				if x.Class != ir.PAUTO || x.Curfn != main || x.Addrtaken() || x.IsClosureVar() {
					return nil
				}
				owners[x] = true
			} else if !launchField(main, v) && !freshLaunchArgument(main, v) {
				return nil
			}
			p := fn.Dcl[i]
			if f.Nname != p || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || p.IsClosureVar() || ir.IsBlank(p) {
				return nil
			}
			positions = append(positions, i)
		case f.Type.IsChan():
			if len(v.Init()) != 0 || workerChannel(v) == nil {
				return nil
			}
		default:
			if !scalar(f.Type) {
				return nil
			}
		}
	}
	if len(positions) == 0 {
		return nil
	}
	for _, v := range call.Args {
		if scalar(v.Type()) && !localWord(v) && !launchRead(v, owners) {
			return nil
		}
	}
	return positions
}

// Leave the path on the send. Record lowering must replace it
// with a local owner slot before the send can pass the move check.
// Neither a dynamic index nor an arbitrary pointer dereference may
// be postponed until after another argument has been evaluated.
func launchField(main *ir.Func, v ir.Node) bool {
	for {
		base, _ := recordStep(v)
		if base == nil {
			return false
		}
		if x, ok := base.(*ir.Name); ok {
			return x.Class == ir.PAUTO && x.Curfn == main && !x.Addrtaken() && !x.IsClosureVar() && !x.AutoTemp()
		}
		v = base
	}
}

// Read a scalar before publishing any owner. For slices, layout
// inference later checks that the sender kept the original header.
// An element must be within the original length, not just capacity.
func launchRead(v ir.Node, owners map[*ir.Name]bool) bool {
	if conv, ok := v.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) &&
		len(conv.Init()) == 0 && conv.Type().IsInteger() && conv.X.Type().IsInteger() {
		v = conv.X
	}
	if borrowProjection(v, owners) {
		return true
	}
	if len(v.Init()) != 0 {
		return false
	}
	switch n := v.(type) {
	case *ir.UnaryExpr:
		x, ok := n.X.(*ir.Name)
		return ok && owners[x] && x.Type().IsSlice() && (n.Op() == ir.OLEN || n.Op() == ir.OCAP)
	case *ir.IndexExpr:
		x, ok := n.X.(*ir.Name)
		if !ok || !owners[x] || !x.Type().IsSlice() || n.Op() != ir.OINDEX || n.RType != nil || len(n.Index.Init()) != 0 {
			return false
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x {
			return false
		}
		m, ok := as.Y.(*ir.MakeExpr)
		if !ok || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 {
			return false
		}
		length, _, ok := fixedDimensions(m)
		index := bound(n.Index, -1)
		return ok && index >= 0 && index < length
	}
	return false
}

// Constructors may fail, but must not be able to rebind a sibling
// name. A direct factory with scalar arguments has no pointer into
// the caller. Check initializers separately from &local expressions.
func freshLaunchArgument(main *ir.Func, v ir.Node) bool {
	if m, ok := v.(*ir.MakeExpr); ok {
		return len(m.Init()) == 0 && slicePacket(m) != nil
	}
	if !freshPayload(main, v) {
		return false
	}
	if call, ok := v.(*ir.CallExpr); ok {
		if !scalarArguments(call, call.Fun.Type()) {
			return false
		}
		for _, arg := range call.Args {
			if !localWord(arg) {
				return false
			}
		}
		return true
	}
	if def := newInitializer(main, v); def != nil {
		return localWord(def.Y)
	}
	if lit := literalInitializer(v); lit != nil {
		for _, item := range lit.List {
			switch x := item.(type) {
			case *ir.StructKeyExpr:
				item = x.Value
			case *ir.KeyExpr:
				if x.Key.Op() != ir.OLITERAL || len(x.Key.Init()) != 0 {
					return false
				}
				item = x.Value
			}
			if !localWord(item) {
				return false
			}
		}
	}
	return true
}

// Acquire fresh values and read payloads in argument order before
// the first move. If a later constructor panics, all earlier owners
// still belong to the parent. No launch has been published. Each
// read still needs a live owner at this point. The send checks for any
// remaining loans and transfers the corresponding drop obligation.
func sendLaunchOwners(main *ir.Func, g *ir.GoDeferStmt, positions []int) ir.Nodes {
	call := g.Call.(*ir.CallExpr)
	var init ir.Nodes
	for i, arg := range call.Args {
		if arg.Type().IsChan() || arg.Op() == ir.ONAME || arg.Op() == ir.OLITERAL ||
			launchOwnerType(arg.Type()) && launchField(main, arg) {
			continue
		}
		as := ir.NewAssignStmt(arg.Pos(), ir.BlankNode, arg)
		call.Args[i] = bindOwnerSlot(main, as, arg.Type())
		init = append(init, typecheck.Stmt(as))
	}
	for _, i := range positions {
		pos := g.Pos()
		ch := main.NewLocal(pos, typecheck.LookupNum(".launch", len(main.Dcl)), call.Fun.Type().Param(i).Type)
		init = append(init, makeWorkerChannel(ch, 1), typecheck.Stmt(ir.NewSendStmt(pos, ch, call.Args[i])))
		call.Args[i] = ch
	}
	return init
}

// Keep each original name as a local. Replace its parameter with
// either the private inbox or the value used to initialize its storage.
func receiveLaunchOwners(fn *ir.Func, positions []int, seeds bool) {
	fields := slices.Clone(fn.Type().Params())
	var init ir.Nodes
	for _, i := range positions {
		p := fn.Dcl[i]
		pos := p.Pos()
		var arg *ir.Name
		elem := p.Type().Elem()
		if seeds && !ValueCapture(elem) {
			fields[i] = nil
		} else {
			typ := elem
			if !seeds {
				typ = types.NewChan(p.Type(), types.Cboth)
			}
			arg = ir.NewNameAt(pos, typecheck.LookupNum(".launchArg", i), typ)
			arg.Class, arg.Curfn = ir.PPARAM, fn
			fields[i] = types.NewField(pos, arg.Sym(), arg.Type())
			fields[i].Nname = arg
			fn.Dcl[i] = arg
		}
		fn.Dcl = append(fn.Dcl, p)
		p.Class = ir.PAUTO
		var rhs ir.Node
		if seeds {
			rhs = ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(elem))
		} else {
			rhs = ir.NewUnaryExpr(pos, ir.ORECV, arg)
		}
		as := ir.NewAssignStmt(pos, p, rhs)
		as.Def, p.Defn = true, as
		as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, p))
		init = append(init, typecheck.Stmt(as))
		if seeds && arg != nil {
			store := ir.NewAssignStmt(pos, ir.NewStarExpr(pos, p), arg)
			init = append(init, typecheck.Stmt(store))
		}
	}
	// Remove only parameter entries. Their names now declare the
	// local owners appended to Dcl above.
	for _, i := range slices.Backward(positions) {
		if fields[i] == nil {
			fields = slices.Delete(fields, i, i+1)
			fn.Dcl = slices.Delete(fn.Dcl, i, i+1)
		}
	}
	fn.Nname.SetType(types.NewSignature(nil, fields, nil))
	fn.Body = append(init, fn.Body...)
}
