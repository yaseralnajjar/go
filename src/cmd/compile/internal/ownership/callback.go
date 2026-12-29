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

// CallbackIndex identifies a candidate for specialization. No effect
// information is implied by the signature. Check the parameter uses in
// the defining package and again on each private copy.
func CallbackIndex(fn *ir.Func) int {
	if fn == nil {
		return -1
	}
	t := fn.Type()
	if t.Recv() != nil || t.IsVariadic() || t.HasShape() && !shapeFunction(t) {
		return -1
	}
	index := -1
	for i, p := range t.Params() {
		if p.Type.Kind() == types.TFUNC {
			if index != -1 || !callbackContract(p.Type) || p.Sym == nil || p.Sym.IsBlank() {
				return -1
			}
			index = i
		}
	}
	if index < 0 || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 ||
		ir.IsIntrinsicSym(fn.Sym()) {
		return -1
	}
	// A string signature permits specialization only. Infer the result's
	// ownership and retention effects from the rewritten body, including
	// all arguments introduced for captures.
	if !callbackResults(t) && !freshStringType(t) {
		return -1
	}
	for i, p := range t.Params() {
		if i != index && !copyResult(p.Type) && !view(p.Type) && !stringList(p.Type) && !pointer(p.Type) {
			return -1
		}
	}
	return index
}

// The template pass replaces every use with a direct call. Unlike
// a stored closure, the callback can therefore use the full borrow and
// result checks of the target. The signature alone implies no effects.
func callbackContract(t *types.Type) bool {
	if t.Kind() != types.TFUNC || t.Recv() != nil || t.IsVariadic() || !callbackResults(t) {
		return false
	}
	for _, p := range t.Params() {
		if !copyResult(p.Type) && !view(p.Type) {
			return false
		}
	}
	return true
}

// A slice in a result tuple may borrow from an input, even when
// accompanied by a trailing error. Infer its source after lifting
// captures and specializing the body. All exits must agree.
func callbackResults(sig *types.Type) bool {
	fields := sig.Results()
	if prefix := errorPrefix(fields, false); prefix != nil {
		fields = prefix
	}
	if len(fields) == 0 || plainPrefix(fields) {
		return true
	}
	t := sliceResultType(fields)
	if t == nil {
		return false
	}
	for _, p := range sig.Params() {
		if types.Identical(p.Type, t) {
			return true
		}
	}
	return false
}

func callbackTarget(fn *ir.Func) bool {
	return fn.RangeParent == nil && !fn.Type().HasShape() && callbackContract(fn.Type())
}

// Assigning a function to a defined function type can introduce a
// representation-preserving conversion. Keep any evaluation or type
// change other than the name visible to the ordinary checker.
func callbackValue(arg ir.Node) ir.Node {
	for {
		c, ok := arg.(*ir.ConvExpr)
		if !ok || c.Op() != ir.OCONVNOP || len(c.Init()) != 0 || len(c.X.Init()) != 0 || c.TypeWord != nil || c.SrcRType != nil || c.ElemRType != nil || c.ElemElemRType != nil ||
			c.Type().Kind() != types.TFUNC || c.X.Type().Kind() != types.TFUNC || !types.IdenticalStrict(c.Type().Underlying(), c.X.Type().Underlying()) {
			return arg
		}
		arg = c.X
	}
}

// Shape bodies are available in the importing package. Never change
// the shared shape's calling convention. Specialize a private copy.
func callbackDefinition(fn *ir.Func) bool {
	return concreteBody(fn) || shapeFunction(fn.Type()) && len(fn.Body) != 0 && fn.OClosure == nil && !fn.Wrapper() && (fn.Dupok() || fn.Sym().Pkg == types.LocalPkg)
}

// A callback can only be called synchronously or passed unchanged
// to another template. No function value will remain after expansion.
func callbackBody(fn *ir.Func, index int) *ir.Name {
	if !callbackDefinition(fn) || index >= len(fn.Dcl) {
		return nil
	}
	param := fn.Dcl[index]
	if param != fn.Type().Param(index).Nname || param.Class != ir.PPARAM || param.Addrtaken() {
		return nil
	}
	var used bool
	var invalid func(ir.Node, ir.Node, ir.Node) bool
	invalid = func(n, parent, grand ir.Node) bool {
		if n.Op() == ir.OCLOSURE {
			return true
		}
		if callbackValue(n) == param {
			c, ok := parent.(*ir.CallExpr)
			if !ok || c.Op() != ir.OCALLFUNC || !synchronousCallback(c, grand) {
				return true
			}
			used = true
			if c.Fun == param {
				return false
			}
			i := CallbackIndex(directTarget(c))
			return i < 0 || callbackValue(c.Args[i]) != param
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n, parent) })
	}
	if invalid(fn, nil, nil) || !used {
		return nil
	}
	return param
}

func synchronousCallback(c *ir.CallExpr, parent ir.Node) bool {
	delayed, _ := parent.(*ir.GoDeferStmt)
	return (delayed == nil || delayed.Call != c) && !c.GoDefer && !c.IsDDD &&
		c.RType == nil && c.DeferAt == nil && len(c.KeepAlive) == 0 &&
		len(c.Args) == c.Fun.Type().NumParams()
}

func exportCallbacks(pkg *ir.Package) {
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		i := CallbackIndex(fn)
		if i < 0 || callbackBody(fn, i) == nil {
			return false
		}
		markTemplate(pkg, fn)
		fn.Body = nil
		return true
	})
}

// The environment travels in ordinary parameters. Copy stable
// bindings and borrow mutable, pointer-free locals by address. The
// checker must prove each resulting borrow at the call site.
type callbackBinding struct {
	signature *types.Type // original type before lifting the captures
	param     *ir.Name
	entry     *ir.Func
	args      ir.Nodes
}

// Keep the assignment facts from before lifting the first literal.
// Rewriting its captures would otherwise hide writes from a later
// literal in the same host.
type callbackHost struct {
	fn          *ir.Func
	assignments *ir.ReassignOracle
	borrowed    map[*ir.Name]bool
	writers     captureWriters
	locals      map[*ir.Name]*callbackBinding
}

func (h *callbackHost) bind(arg ir.Node, closed bool) *callbackBinding {
	switch x := callbackValue(arg).(type) {
	case *ir.Name:
		if b := h.locals[x]; b != nil {
			return b
		}
		if x.Class == ir.PFUNC && x.Func != nil && x.Func.Nname == x && x.Func.OClosure == nil && callbackTarget(x.Func) {
			return &callbackBinding{entry: x.Func, signature: x.Type()}
		}
	case *ir.ClosureExpr:
		fn := x.Func
		if len(x.Init()) != 0 || fn.ClosureParent != h.fn || !closed && !callbackTarget(fn) || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE }) {
			return nil
		}
		if len(fn.ClosureVars) != 0 && h.assignments == nil {
			h.assignments = new(ir.ReassignOracle)
			h.assignments.Init(h.fn)
			h.borrowed = make(map[*ir.Name]bool)
			h.writers = make(captureWriters)
		}
		b := &callbackBinding{entry: fn, signature: fn.Type()}
		for _, v := range fn.ClosureVars {
			a := v.Outer
			if a == nil || a.Curfn != h.fn || a.IsClosureVar() || a.AutoTemp() || a.Class != ir.PAUTO && a.Class != ir.PPARAM ||
				a.Addrtaken() && !h.borrowed[a] || !copyResult(a.Type()) && !pointer(a.Type()) && !view(a.Type()) && !stringList(a.Type()) {
				return nil
			}
			if h.assignments.Reassigned(a) {
				if !ValueCapture(a.Type()) || a.Class != ir.PAUTO {
					return nil
				}
				h.borrowed[a] = true
				b.args.Append(ir.NewAddrExpr(x.Pos(), a))
			} else {
				b.args.Append(a)
			}
		}
		liftEnvironment(fn, func(v *ir.Name) bool { return h.borrowed[v.Outer] })
		fn.OClosure = nil
		fn.ClosureParent = nil
		return b
	}
	return nil
}

// Replace one function parameter with the captured arguments, keeping
// parameter order in both the declaration list and the signature.
func (b *callbackBinding) specialize(fn *ir.Func, i int) *callbackBinding {
	p := callbackBody(fn, i)
	if p == nil || !types.Identical(p.Type().Underlying(), b.signature.Underlying()) {
		return nil
	}
	out := &callbackBinding{param: p, entry: b.entry, signature: b.signature}
	var fields []*types.Field
	var names []*ir.Name
	for j, a := range b.args {
		x := ir.NewNameAt(p.Pos(), typecheck.LookupNum(".callback", j), a.Type())
		x.Class, x.Curfn = ir.PPARAM, fn
		f := types.NewField(p.Pos(), x.Sym(), x.Type())
		f.Nname = x
		fields = append(fields, f)
		names = append(names, x)
		out.args.Append(x)
	}
	sig := fn.Type()
	params := sig.Params()
	fn.Dcl = slices.Replace(fn.Dcl, i, i+1, names...)
	fn.Nname.SetType(types.NewSignature(nil, slices.Concat(params[:i], fields, params[i+1:]), sig.Results()))
	return out
}

// A closed local can use a direct call without rewriting its
// parameters. Higher-order inputs require separate template checks.
func closedFunction(x *ir.Name, v ir.Node) bool {
	lit, ok := v.(*ir.ClosureExpr)
	if !ok || len(lit.Func.ClosureVars) != 0 || lit.Func.RangeParent != nil || callbackSignature(lit.Func) {
		return false
	}
	sig := lit.Func.Type()
	return !sig.HasShape() && !sig.IsVariadic() && x.Type().Sym() == nil && types.Identical(x.Type(), sig) &&
		!slices.ContainsFunc(sig.Params(), func(f *types.Field) bool { return f.Type.Kind() == types.TFUNC })
}

// Lift locals passed to callback templates and closed functions whose
// signatures need the ordinary argument and result ownership checks.
// A definition evaluates no user code. Every use must subsequently
// disappear into a direct call, including uses through nested operands.
func (h *callbackHost) collect() {
	if !slices.ContainsFunc(h.fn.Dcl, func(x *ir.Name) bool { return x.Class == ir.PAUTO && x.Type().Kind() == types.TFUNC }) {
		return
	}
	var wanted map[*ir.Name]bool
	ir.VisitList(h.fn.Body, func(n ir.Node) {
		i := CallbackIndex(directTarget(n))
		if i < 0 {
			return
		}
		c := n.(*ir.CallExpr)
		if i >= len(c.Args) {
			return
		}
		x, ok := callbackValue(c.Args[i]).(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != h.fn || x.IsClosureVar() || x.Addrtaken() || x.AutoTemp() {
			return
		}
		if wanted == nil {
			wanted = make(map[*ir.Name]bool)
		}
		wanted[x] = true
	})
	for _, stmt := range h.fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || as.Y == nil || len(as.Init()) != 1 {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Class != ir.PAUTO || x.Curfn != h.fn || x.IsClosureVar() || x.Addrtaken() || x.AutoTemp() {
			continue
		}
		closed := closedFunction(x, as.Y)
		if !wanted[x] && !closed || ir.Reassigned(x) {
			continue
		}
		decl, ok := as.Init()[0].(*ir.Decl)
		if !ok || decl.X != x || len(decl.Init()) != 0 {
			continue
		}
		if f, ok := callbackValue(as.Y).(*ir.Name); ok && f.Class != ir.PFUNC {
			continue
		}
		if b := h.bind(as.Y, closed); b != nil {
			if h.locals == nil {
				h.locals = make(map[*ir.Name]*callbackBinding)
			}
			h.locals[x] = b
		}
	}
	if len(h.locals) == 0 {
		return
	}
	h.fn.Body = slices.DeleteFunc(h.fn.Body, func(n ir.Node) bool {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return false
		}
		x, ok := as.X.(*ir.Name)
		return ok && x.Defn == as && h.locals[x] != nil
	})
	h.fn.Dcl = slices.DeleteFunc(h.fn.Dcl, func(x *ir.Name) bool { return h.locals[x] != nil })
}

// One private body per (template, callback) bounds the work even for
// mutually recursive forwarding. A template cannot create new closures.
type callbackInstance struct{ template, entry *ir.Func }
type callbackPlan struct {
	pkg       *ir.Package
	read      func(*ir.Package, *ir.Func) *ir.Func
	instances map[callbackInstance]*ir.Func
	bindings  map[*ir.Func]*callbackBinding
}

func expandCallbacks(pkg *ir.Package, readTemplate func(*ir.Package, *ir.Func) *ir.Func, records *dispatchRecords) {
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		return ir.Any(fn, func(n ir.Node) bool {
			f := directTarget(n)
			return f != nil && f.Sym().Pkg == fn.Sym().Pkg && f.Dupok() && shapeFunction(f.Type()) && CallbackIndex(f) >= 0
		})
	})
	plan := callbackPlan{pkg: pkg, read: readTemplate, instances: make(map[callbackInstance]*ir.Func), bindings: make(map[*ir.Func]*callbackBinding)}
	for k := 0; k < len(pkg.Funcs); k++ {
		fn := pkg.Funcs[k]
		if CallbackIndex(fn) >= 0 {
			continue
		}
		// A projected function is an ordinary local. Prove that one
		// target reaches the call on every path before binding its effects.
		if ir.Any(fn, func(n ir.Node) bool {
			return CallbackIndex(directTarget(n)) >= 0
		}) && records.split(fn, functionField) != 0 {
			resolveLocalFunctions(fn)
		}
		host := callbackHost{fn: fn}
		host.collect()
		if !plan.expand(&host) || !host.writers.check(fn) {
			return
		}
	}
	proveCallbackIndices(pkg, plan.bindings)
}

func (plan *callbackPlan) expand(h *callbackHost) bool {
	env := plan.bindings[h.fn]
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		parent := w.parent
		switch c := n.(type) {
		case *ir.Name:
			if env != nil && c == env.param || h.locals[c] != nil {
				reject(n, "callback requires only direct synchronous calls")
				return true
			}
		case *ir.ClosureExpr:
			for _, v := range c.Func.ClosureVars {
				if h.locals[v.Canonical()] != nil {
					reject(c, "callback cannot be captured")
					return true
				}
			}
		case *ir.CallExpr:
			if c.Op() == ir.OCALLFUNC && !plan.call(h, env, c, parent) {
				return true
			}
		}
		return w.children(n)
	}
	return !w.visit(h.fn)
}

// A lifted local borrows its environment independently at each call.
// Never share a mutable address expression between two call sites.
func (h *callbackHost) arguments(dst *ir.Func, b *callbackBinding, call *ir.CallExpr) ir.Nodes {
	if len(b.args) == 0 {
		return nil
	}
	args := make(ir.Nodes, len(b.args))
	for i, arg := range b.args {
		h.writers.borrow(dst.Nname, arg)
		args[i] = ir.DeepCopy(call.Pos(), arg)
	}
	return args
}

func (plan *callbackPlan) call(h *callbackHost, env *callbackBinding, c *ir.CallExpr, parent ir.Node) bool {
	name, _ := c.Fun.(*ir.Name)
	binding := h.locals[name]
	if env != nil && name == env.param {
		binding = env
	}
	if b := binding; b != nil {
		if !synchronousCallback(c, parent) {
			reject(c, "callback requires a synchronous call")
			return false
		}
		// Result temporaries refer to a tuple owned by the old signature.
		// Validate it before changing the target. Lifting an environment
		// prepends arguments but never changes the declared results.
		if sig := b.entry.Type(); sig.NumResults() > 1 {
			if !types.Identical(c.Fun.Type().Underlying(), b.signature.Underlying()) || c.Type() != c.Fun.Type().ResultsTuple() {
				reject(c, "callback result tuple does not match its binding")
				return false
			}
			c.SetType(sig.ResultsTuple())
		}
		args := b.args
		if b != env {
			args = h.arguments(b.entry, b, c)
		}
		c.Fun = b.entry.Nname
		c.Args = slices.Concat(args, c.Args)
		return true
	}
	target := directTarget(c)
	i := CallbackIndex(target)
	if i < 0 || !plan.pkg.OwnershipTemplates[target] && !callbackDefinition(target) {
		return true
	}
	if !synchronousCallback(c, parent) {
		reject(c, "callback requires a synchronous call")
		return false
	}
	b := env
	if b == nil || callbackValue(c.Args[i]) != b.param {
		b = h.bind(c.Args[i], false)
	}
	if b == nil {
		reject(c, "callback requires a direct function or a stable local binding")
		return false
	}
	dst := plan.instance(target, b, i, c)
	if dst == nil {
		return false
	}
	if shapeFunction(target.Type()) && !retargetCallbackDictionary(plan.pkg, c, target, dst) {
		return false
	}
	args := b.args
	if b != env {
		args = h.arguments(dst, b, c)
	}
	c.Fun = dst.Nname
	if dst.Type().NumResults() > 1 {
		c.SetType(dst.Type().ResultsTuple())
	}
	c.Args = slices.Replace(c.Args, i, i+1, args...)
	return true
}

func (plan *callbackPlan) instance(target *ir.Func, b *callbackBinding, i int, site ir.Node) *ir.Func {
	key := callbackInstance{target, b.entry}
	if dst := plan.instances[key]; dst != nil {
		return dst
	}
	dst := plan.read(plan.pkg, target)
	if dst == nil || CallbackIndex(dst) != i {
		reject(site, "missing callback template")
		return nil
	}
	bound := b.specialize(dst, i)
	if bound == nil {
		reject(site, "callback must be called directly or forwarded unchanged")
		return nil
	}
	plan.instances[key], plan.bindings[dst] = dst, bound
	pkg := plan.pkg
	if target.Sym().Pkg != types.LocalPkg && pkg.OwnershipTemplates[target] {
		if pkg.OwnershipCallbackOrigins == nil {
			pkg.OwnershipCallbackOrigins = make(map[*ir.Func]*ir.Func)
		}
		pkg.OwnershipCallbackOrigins[dst] = target
	}
	return dst
}

// Keep the original hidden argument and slot. Only the target changes,
// to the checked copy just read from this shape's own serialized body.
func retargetCallbackDictionary(pkg *ir.Package, c *ir.CallExpr, target, dst *ir.Func) bool {
	if !shapeFunction(dst.Type()) || dst.Type().Param(0).Type != target.Type().Param(0).Type {
		reject(c, "callback specialization changed the generic dictionary")
		return false
	}
	if proof, ok := pkg.OwnershipSubdicts[c]; ok {
		if c.Fun != target.Nname || proof.Target != target.Nname || proof.Argument != c.Args[0] {
			reject(c, "invalid callback subdictionary")
			return false
		}
		proof.Target = dst.Nname
		pkg.OwnershipSubdicts[c] = proof
	}
	return true
}
