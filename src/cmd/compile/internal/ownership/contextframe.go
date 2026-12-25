// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// ContextTemplate reports whether the body needs the caller's cancellation
// scopes. A Context has no single concrete receiver to specialize on.
func ContextTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && contextSignature(fn)
}

// A private record can carry several independent contexts. Project
// only copyable siblings here. Owning siblings require the later
// record pass, which has the caller's drop and slice provenance maps.
func contextRecord(t *types.Type) bool {
	if t.IsPtr() {
		t = t.Elem()
	}
	if !t.IsStruct() || t.HasShape() {
		return false
	}
	found := false
	for _, f := range t.Fields() {
		if contextType(f.Type) {
			found = true
		} else if !scalar(f.Type) {
			return false
		}
	}
	return found
}

func projectContextRecords(fn *ir.Func) {
	var only ir.NameSet
	for _, x := range fn.Dcl {
		if x.Class == ir.PAUTO && contextRecord(x.Type()) {
			only.Add(x)
		}
	}
	if len(only) != 0 {
		recordSelection{only: only}.lowerLocalRecords(fn, nil, new(ownerSlotPlan))
	}
}

func contextSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.IsVariadic() || sig.HasShape() || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) ||
		sig.NumResults() > 1 || sig.NumResults() == 1 && (sig.Result(0).Sym != nil || !plainResult(sig.Result(0).Type)) {
		return false
	}
	found := false
	for _, f := range sig.RecvParams() {
		if contextRecord(f.Type) {
			found = true
		} else if f == sig.Recv() {
			if !syncRecordMethod(fn) {
				return false
			}
		} else if contextType(f.Type) {
			found = true
		} else if !plainResult(f.Type) && !f.Type.IsChan() {
			return false
		}
	}
	return found
}

// Each direct call borrows its caller's signals. Keep the source body
// until the consumer has bound every context to a checked scope. In
// particular, an Err observation cannot be moved to the call boundary.
type contextFrames struct {
	signals contextSignals
	causes  map[string]int64
	read    func(*ir.Package, *ir.Func) *ir.Func
	seen    map[*ir.Func]bool
	budget  int
}

func planContextFrames(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) *contextFrames {
	f := &contextFrames{read: read, seen: make(map[*ir.Func]bool)}
	if types.LocalPkg.Name != "main" && base.Flag.Cfg.OwnershipRoots == nil {
		return f
	}
	var helpers []*ir.Func
	for _, fn := range pkg.Funcs {
		if concreteDeclaration(fn) && contextSignature(fn) {
			helpers = append(helpers, fn)
		}
	}
	if len(helpers) == 0 {
		return f
	}
	ir.VisitFuncsBottomUp(helpers, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			if !concreteDeclaration(fn) || !contextSignature(fn) {
				continue
			}
			if recursive || !contextFrameBody(fn) {
				reject(fn, "context helper requires immutable handles and nonrecursive, self-contained control flow")
				continue
			}
			markTemplate(pkg, fn)
		}
	})
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !ContextTemplate(pkg, fn) {
			return false
		}
		// A caller may materialize the result even when all calls
		// disappear into private frames. Keep its defining descriptor
		// for debuggers, just as for a projected singleton.
		for _, r := range fn.Type().Results() {
			if sym := r.Type.Sym(); sym != nil && sym.Pkg == types.LocalPkg {
				reflectdata.NeedRuntimeType(r.Type)
			}
		}
		fn.Body = nil
		return true
	})
	return f
}

func contextFrameBody(fn *ir.Func) bool {
	if !frameParameters(fn) {
		return false
	}
	for _, f := range fn.Type().RecvParams() {
		if !contextType(f.Type) && !f.Type.IsPtr() {
			continue
		}
		x, _ := f.Nname.(*ir.Name)
		if x == nil || x.Addrtaken() || x.Curfn != fn || x.Class != ir.PPARAM || ir.Reassigned(x) {
			return false
		}
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		switch n.Op() {
		case ir.ODEFER:
			return !localContextDefer(fn, n.(*ir.GoDeferStmt))
		case ir.OGO, ir.ORECOVER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
			return true
		}
		return false
	})
}

// A helper's defer must end with that call. Only a direct cancel of a
// fresh private context can disappear at frame exit. The binding pass
// independently checks the declaration and rules out escaping observers.
func localContextDefer(fn *ir.Func, d *ir.GoDeferStmt) bool {
	call, ok := d.Call.(*ir.CallExpr)
	if !ok || !frameOperation(call) || len(call.Args) > 1 || len(d.Init()) != 0 || d.DeferAt != nil {
		return false
	}
	x, ok := call.Fun.(*ir.Name)
	if !ok || x.Curfn != fn || x.Addrtaken() || ir.Reassigned(x) {
		return false
	}
	as, ok := x.Defn.(*ir.AssignListStmt)
	if !ok || !as.Def || len(as.Lhs) != 2 || as.Lhs[1] != x || len(as.Rhs) != 2 {
		return false
	}
	ctor := resultInvocation(as.Rhs)
	if ctor == nil || contextOperation(directTarget(ctor)) == "" {
		return false
	}
	return len(call.Args) == 0 || contextOperation(directTarget(ctor)) == "WithCancelCause"
}

// The unified reader turns a method into a template with the receiver
// as its first parameter. Require an exact receiver, with no implicit
// indirection or promotion, before using that representation.
func contextTarget(call *ir.CallExpr) *ir.Func {
	if call == nil || call.Op() != ir.OCALLFUNC {
		return nil
	}
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR && sel.Selection != nil && sel.Prealloc == nil && len(sel.Init()) == 0 && len(call.Args) > 0 {
		name := ir.MethodExprName(sel)
		if name != nil && name.Type().Recv() != nil && types.IdenticalStrict(name.Type().Recv().Type, call.Args[0].Type()) {
			return name.Func
		}
		return nil
	}
	return directTarget(call)
}

func stableHandle(fn *ir.Func, arg ir.Node) *ir.Name {
	x, ok := arg.(*ir.Name)
	if !ok || x.Curfn != fn || len(x.Init()) != 0 || x.Addrtaken() || x.Canonical().Addrtaken() || ir.Reassigned(x.Canonical()) {
		return nil
	}
	return x
}

func (p *contextPlan) expandContextCalls() {
	pkg := typecheck.Target
	frames := p.frames
	frames.budget += 8 * recordCost(p.fn)
	rewriteStatements(p.fn, func(stmt ir.Node) ir.Nodes {
		call, use := launcherCall(stmt)
		// A send evaluates its channel first. Only a stable local handle
		// can be re-read after the helper has finished.
		if send, ok := stmt.(*ir.SendStmt); ok && len(send.Init()) == 0 && stableHandle(p.fn, send.Chan) != nil {
			call, _ = send.Value.(*ir.CallExpr)
			use = &send.Value
		}
		// The first argument of a direct call is evaluated unconditionally
		// before all later arguments. Never move it across a callee load.
		if call != nil && !ContextTemplate(pkg, contextTarget(call)) && len(call.Args) > 0 && frameOperation(call) &&
			(call.Op() == ir.OPRINT || call.Op() == ir.OPRINTLN || directTarget(call) != nil) {
			use = &call.Args[0]
			call, _ = (*use).(*ir.CallExpr)
		}
		if call == nil || base.Errors() != 0 {
			return nil
		}
		target := contextTarget(call)
		if !ContextTemplate(pkg, target) {
			return nil
		}
		if target.Type().Recv() == nil && call.Fun != target.Nname || !frameOperation(call) || !synchronousCallback(call, nil) || call.Reshape {
			reject(call, "context helper requires a direct synchronous call")
			return nil
		}
		fn := readFrame(pkg, target, frames.read)
		if fn == nil || fn.Type().NumParams() != len(call.Args) || !contextFrameBody(fn) {
			reject(call, "missing or invalid context helper body")
			return nil
		}
		// As for channel helpers, bound duplication across diamonds.
		cost := recordCost(fn)
		if !frames.seen[target] {
			frames.seen[target] = true
			frames.budget += 8 * cost
		}
		frames.budget -= cost
		if frames.budget < 0 {
			reject(call, "context call graph exceeds the checked expansion budget")
			return nil
		}
		if target.Sym().Pkg != types.LocalPkg {
			RecordTemplateCalls(pkg, fn)
		}
		return p.contextBody(fn, call, use, stmt)
	})
}

// A handle denotes the original immutable binding. Ordinary arguments
// are evaluated once, in order, in fresh locals. Keep result storage in
// the caller and all other declarations in a block at the call site.
func (p *contextPlan) contextBody(fn *ir.Func, call *ir.CallExpr, use *ir.Node, stmt ir.Node) ir.Nodes {
	copies := make(map[*ir.Name]*ir.Name)
	for i, f := range fn.Type().Params() {
		arg := call.Args[i]
		// A previous frame may have resolved a directional parameter
		// to the caller's bidirectional handle. Preserve the element
		// type and never convert between opposite directions.
		if !types.Identical(arg.Type(), f.Type) && !(f.Type.IsChan() && arg.Type().IsChan() &&
			arg.Type().ChanDir() == types.Cboth && types.Identical(arg.Type().Elem(), f.Type.Elem())) {
			reject(arg, "inconsistent context helper argument")
			return nil
		}
		x := f.Nname.(*ir.Name)
		switch {
		case contextType(f.Type):
			// Leave a field projection in argument order. The record pass
			// rewrites its source before bind verifies the new local alias.
			if _, ok := arg.(*ir.SelectorExpr); ok {
				continue
			}
			v, _ := arg.(*ir.Name)
			if rootCall(arg) {
				v = p.fn.NewLocal(arg.Pos(), typecheck.LookupNum(".root", len(p.fn.Dcl)), f.Type)
				p.values[v] = new(cancelScope)
			}
			if v == nil || len(arg.Init()) != 0 {
				reject(arg, "context helper requires a checked immutable context")
				return nil
			}
			copies[x] = v
		case f.Type.IsPtr():
			// No pointer copy is needed. Both names must denote the same
			// location throughout the call. All uses of the pointee remain
			// visible to the record or synchronization checker.
			r := stableHandle(p.fn, arg)
			if r == nil {
				reject(arg, "context helper requires a stable receiver")
				return nil
			}
			copies[x] = r
		case f.Type.IsChan():
			ch := workerChannel(arg)
			if ch == nil || ch.Addrtaken() || ch.Curfn != p.fn || ir.Reassigned(ch.Canonical()) {
				reject(arg, "context helper requires stable channel arguments")
				return nil
			}
			copies[x] = ch
		}
	}
	var out ir.Nodes
	body := fn.Body
	if fn.Type().NumResults() == 0 {
		if use != nil || !channelExits(body, true, false) {
			reject(call, "cannot resolve context helper exits")
			return nil
		}
	} else {
		t := fn.Type().Result(0).Type
		decl := ir.NewAssignStmt(call.Pos(), nil, nil)
		tmp := bindOwnerSlot(p.fn, decl, t)
		body = frameTail(body, t, tmp, func(v ir.Node) bool { return len(v.Init()) == 0 })
		if body == nil {
			reject(call, "cannot resolve context helper result paths")
			return nil
		}
		out.Append(typecheck.Stmt(decl))
		if use != nil {
			*use = tmp
		}
	}
	adoptFrameLocals(p.fn, fn)
	body = bindFrame(p.fn, fn, call, body, copies)
	for _, f := range fn.Type().Params() {
		if contextType(f.Type) {
			p.arguments = append(p.arguments, copies[f.Nname.(*ir.Name)])
		}
	}
	out.Append(typecheck.Stmt(ir.NewBlockStmt(call.Pos(), body)))
	if use != nil {
		out.Append(stmt)
	}
	return out
}

// Convert go serve(ctx, args...) to a worker literal capturing ctx.
// Only immutable bindings may be captured. All other operands remain
// arguments to the launch and are evaluated in the launching goroutine.
// The ordinary worker checks then prove the channel and value transfers.
func wrapContextWorkers(pkg *ir.Package, fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		g, ok := n.(*ir.GoDeferStmt)
		if !ok || g.Op() != ir.OGO || len(g.Init()) != 0 || g.DeferAt != nil {
			return
		}
		call, ok := g.Call.(*ir.CallExpr)
		if !ok || !frameOperation(call) || call.Reshape {
			return
		}
		target := directTarget(call)
		if !ContextTemplate(pkg, target) || call.Fun != target.Nname || !synchronousCallback(call, nil) {
			return
		}
		var fields []*types.Field
		var args ir.Nodes
		for i, f := range target.Type().Params() {
			arg := call.Args[i]
			if contextType(f.Type) {
				x, ok := arg.(*ir.Name)
				if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || ir.Reassigned(x) || len(x.Init()) != 0 || !types.Identical(x.Type(), f.Type) {
					reject(arg, "context worker requires an immutable local context")
					return
				}
				continue
			}
			fields = append(fields, types.NewField(arg.Pos(), typecheck.LookupNum(".arg", i), f.Type))
			args.Append(arg)
		}
		pos := g.Pos()
		task := ir.NewClosureFunc(pos, pos, ir.OGO, types.NewSignature(nil, fields, nil), fn, pkg, 0)
		task.DeclareParams(true)
		task.Endlineno = pos
		j := 0
		for i, f := range target.Type().Params() {
			if contextType(f.Type) {
				call.Args[i] = captureLocal(task, call.Args[i].(*ir.Name))
			} else {
				call.Args[i] = task.Dcl[j]
				j++
			}
		}
		task.Body = ir.Nodes{call}
		g.Call = typecheck.Call(pos, task.OClosure, args, false)
	})
}
