// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// fieldResults propagates the origin of a projected borrow backwards
// through direct returns. A local edge is evidence only when its chain
// ends at a projection or a checked import. A cycle proves nothing.
// Rebuild the graph after lowering without using any local summaries.
func fieldResults(pkg *ir.Package, funcs []*ir.Func) map[*ir.Func]uint64 {
	offsets := make(map[*ir.Func]uint64)
	// A returned expression can compose several getters. Its offset
	// is the sum of their offsets and the final selector. Publish it
	// only after every call has been proved in its own input layout.
	type pending struct {
		fn      *ir.Func
		offset  uint64
		missing int
	}
	type edge struct {
		caller *pending
		step   fieldStep
	}
	callers := make(map[*ir.Func][]edge)
	var work []*ir.Func
	resolve := func(c *pending) {
		if c.missing == 0 && fieldResultLayout(c.fn, c.offset) {
			offsets[c.fn] = c.offset
			work = append(work, c.fn)
		}
	}
	for _, fn := range funcs {
		p, result := fieldReturn(fn)
		if p == nil {
			continue
		}
		call, suffix, ok := fieldProjection(result, p)
		if !ok {
			continue
		}
		if call == nil {
			offsets[fn] = suffix
			work = append(work, fn)
			continue
		}
		root, steps := fieldChain(call, make([]fieldStep, 0, 1))
		if root != p {
			continue
		}
		c := &pending{fn: fn, offset: suffix, missing: len(steps)}
		for _, step := range steps {
			target := step.fn
			if target.Sym().Pkg == types.LocalPkg || !exportableGetter(target) {
				callers[target] = append(callers[target], edge{c, step})
				continue
			}
			fact := pkg.OwnershipSummaries[target]
			if target.Sym().Pkg.Direct && step.valid(fact) {
				c.offset += fact.FieldOffset
				c.missing--
			}
		}
		resolve(c)
	}
	// Visit each dependency once. A missing proof or a cycle leaves
	// at least one outstanding edge, regardless of declaration order.
	for i := 0; i < len(work); i++ {
		fn := work[i]
		for _, e := range callers[fn] {
			if e.step.matches(offsets[fn]) {
				e.caller.offset += offsets[fn]
				e.caller.missing--
				resolve(e.caller)
			}
		}
	}
	return offsets
}

// Instantiations and their generated adapters are checked in every
// package that emits them. Never import a proof about a shared body.
func exportableGetter(fn *ir.Func) bool {
	return !fn.Type().HasShape() && !fn.Wrapper()
}

func fieldReturn(fn *ir.Func) (*ir.Name, ir.Node) {
	if len(fn.Body) != 1 || !fieldResultSignature(fn) {
		return nil, nil
	}
	if exportableGetter(fn) {
		if !concreteBody(fn) {
			return nil, nil
		}
	} else if fn.OClosure != nil || fn.Pragma&^(ir.Noinline|ir.Nosplit) != 0 {
		return nil, nil
	}
	p, _ := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() {
		return nil, nil
	}
	result := singleReturn(fn.Body[0])
	if result == nil || !types.Identical(result.Type(), fn.Type().Result(0).Type) {
		return nil, nil
	}
	if fn.Wrapper() {
		if target := directTarget(result); target == nil || !target.Type().HasShape() {
			return nil, nil
		}
	}
	return p, result
}

// fieldProjection checks the path from p or the result of a direct
// call to the returned address. In the latter case compute the suffix
// relative to the call result. The caller must still prove the edge.
// Both parts are bounded by verified Go object sizes before addition.
func fieldProjection(result ir.Node, p *ir.Name) (*ir.CallExpr, uint64, bool) {
	if call, ok := result.(*ir.CallExpr); ok {
		return call, 0, true
	}
	addr, ok := result.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.Prealloc != nil {
		return nil, 0, false
	}
	base := p.Type().Elem()
	var call *ir.CallExpr
	path := projectionPath{fromCall: func(x *ir.CallExpr) loan {
		if !pointer(x.Type()) {
			return loan{}
		}
		call = x
		base = x.Type().Elem()
		return loan{root: p, hi: base.Size()}
	}}
	l := path.resolve(addr.X)
	if l.root != p || l.lo < 0 || l.hi-l.lo != addr.X.Type().Size() {
		return nil, 0, false
	}
	offset := uint64(l.lo)
	return call, offset, validFieldOffset(base, addr.X.Type(), offset)
}

func fieldResultSignature(fn *ir.Func) bool {
	sig := fn.Type()
	i := firstDataParam(fn)
	if fn.Wrapper() && (!fn.Dupok() || sig.HasShape()) {
		return false
	}
	if fn.Sym().Linkname != "" || sig.Recv() != nil || sig.IsVariadic() ||
		sig.NumParams() != i+1 || sig.NumResults() != 1 || sig.Result(0).Sym != nil {
		return false
	}
	if sig.HasShape() && (sig.Param(0).Sym == nil || sig.Param(0).Sym.Name != typecheck.LocalDictName) {
		return false
	}
	p, r := sig.Param(i), sig.Result(0)
	return borrowFormal(p) && fieldTypes(p.Type, r.Type)
}

// The source is never copied. An array can contain many small
// elements without changing the cost of checking one index.
func fieldTypes(in, out *types.Type) bool {
	if !pointer(in) || !pointer(out) || !packageField(out.Elem()) {
		return false
	}
	t := in.Elem()
	return !t.IsShape() && (t.IsStruct() && packageField(t) || t.IsArray() && validOwnedBytes(t.Size()) && packageField(t.Elem()))
}

// An imported offset must name a real subobject of the exact result
// type. Merely fitting inside the allocation would allow interior bytes
// of a scalar, a different field type or alignment padding.
func validFieldOffset(t, result *types.Type, offset uint64) bool {
	for {
		if t.Size() <= 0 || offset >= uint64(t.Size()) {
			return false
		}
		switch {
		case t.IsArray():
			t = t.Elem()
			if t.Size() <= 0 {
				return false
			}
			offset %= uint64(t.Size())
		case t.IsStruct():
			var child *types.Type
			for _, f := range t.Fields() {
				if start := uint64(f.Offset); offset >= start && offset-start < uint64(f.Type.Size()) {
					offset -= start
					child = f.Type
					break
				}
			}
			if child == nil {
				return false
			}
			t = child
		default:
			return false
		}
		if offset == 0 && types.Identical(t, result) {
			return true
		}
	}
}

func validFieldResult(fn *ir.Func, fact ir.OwnershipSummary) bool {
	return fieldResultSignature(fn) && allZero(fact.ReadOnly) && fieldResultLayout(fn, fact.FieldOffset)
}

func fieldResultLayout(fn *ir.Func, offset uint64) bool {
	sig := fn.Type()
	return validFieldOffset(sig.Param(firstDataParam(fn)).Type.Elem(), sig.Result(0).Type.Elem(), offset)
}

func fieldGetter(v ir.Node) *ir.Func {
	if fn := directTarget(v); fn != nil && typecheck.Target != nil && typecheck.Target.OwnershipSummaries[fn].Result == fieldResult {
		return fn
	}
	return nil
}

// A fieldStep projects a fixed subobject from its only data argument.
type fieldStep struct {
	call *ir.CallExpr
	fn   *ir.Func
}

// Trace only direct, effect-free address calculations. A call in the
// chain still needs its own proof. Neither a pointer-producing factory
// nor a relay is a getter merely because the result types line up.
func fieldChain(call *ir.CallExpr, steps []fieldStep) (*ir.Name, []fieldStep) {
	for {
		fn := directTarget(call)
		if fn == nil || !fieldResultSignature(fn) || call.Fun != fn.Nname || call.IsDDD ||
			call.GoDefer || call.RType != nil || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Init()) != 0 {
			return nil, nil
		}
		i := firstDataParam(fn)
		if len(call.Args) != i+1 || !types.Identical(call.Args[i].Type(), fn.Type().Param(i).Type) ||
			!types.Identical(call.Type(), fn.Type().Result(0).Type) {
			return nil, nil
		}
		steps = append(steps, fieldStep{call, fn})
		switch x := call.Args[i].(type) {
		case *ir.CallExpr:
			call = x
		case *ir.Name:
			if x.IsClosureVar() || x.Addrtaken() {
				return nil, nil
			}
			// A reshaped result has its concrete type at the call.
			// Validate the dictionary in the enclosing function and
			// check that concrete layout when applying the offset.
			for _, s := range steps {
				if s.fn.Type().HasShape() && (x.Curfn == nil || !fieldTypes(s.call.Args[1].Type(), s.call.Type()) ||
					!(&checker{fn: x.Curfn}).dictionaryArg(s.call, s.fn, s.call.Args[0])) {
					return nil, nil
				}
			}
			return x, steps
		default:
			return nil, nil
		}
	}
}

// Check each concrete layout even when several instantiations share a
// shape. Each offset fits within the previous subobject, so the sum
// cannot exceed the size of the original object.
func (s fieldStep) matches(offset uint64) bool {
	arg := s.call.Args[firstDataParam(s.fn)]
	return validFieldOffset(arg.Type().Elem(), s.call.Type().Elem(), offset)
}

func (s fieldStep) valid(fact ir.OwnershipSummary) bool {
	return fact.Result == fieldResult && validFieldResult(s.fn, fact) && s.matches(fact.FieldOffset)
}

// Keeping this separate from relaySource prevents a projected pointer
// from acquiring the right to move or release the containing object.
func fieldResultLoan(call *ir.CallExpr, c *checker) loan {
	p, steps := fieldChain(call, make([]fieldStep, 0, 1))
	if p == nil {
		return loan{}
	}
	var start int64
	for _, s := range steps {
		if c != nil && !c.functions[s.fn] && (!exportableGetter(s.fn) || !s.fn.Sym().Pkg.Direct) {
			return loan{}
		}
		fact := typecheck.Target.OwnershipSummaries[s.fn]
		if !s.valid(fact) {
			return loan{}
		}
		start += int64(fact.FieldOffset)
	}
	return loan{root: p, lo: start, hi: start + call.Type().Elem().Size(), viaRelay: true}
}

// A field result is usable only where the caller expects a borrow.
// The getter itself only computes an address. Preserve the original
// root so writes and argument effects flow through it just as they
// would through an explicit field projection.
func (c *checker) fieldBorrow(call *ir.CallExpr, def *ir.AssignStmt) loan {
	l := fieldResultLoan(call, c)
	if l.root == nil || l.root.Curfn != c.fn {
		reject(call, "returned field requires a direct call on a named owner or parameter")
		return loan{}
	}
	// A short declaration can project an existing loan. Inference
	// must have included this edge in the copy graph. Check the
	// source again against the binding active at this exact point.
	if root := c.borrowRoots[l.root]; root != nil {
		base, ok := c.reborrows[l.root]
		if def == nil || !def.Def || def.Y != call || !ok || base.root != root ||
			!pointer(root.Type()) || base.ranged || base.stride != 0 || base.hi-base.lo != l.root.Type().Elem().Size() {
			reject(call, "projecting a borrowed field requires a fixed pointer source and a short declaration")
			return loan{}
		}
		l = l.relativeTo(base)
	}
	if c.tables[l.root] != nil {
		reject(call, "cannot return a field of a frozen table row")
		return loan{}
	}
	if c.ownerAt(l.root, call).root == nil {
		return loan{}
	}
	return l
}
