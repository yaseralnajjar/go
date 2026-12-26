// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Key an instance by the declaration and its concrete arguments.
// Intern the prefixes so equal tuples share a comparable key regardless
// of the number or positions of the interface parameters.
type templateInstance struct {
	fn        *ir.Func
	receivers *templateReceiver
	arity     int // argument count after expansion of a variadic interface
}

type templateReceiver struct {
	prev  *templateReceiver
	index int
	typ   *types.Type
}

// Reading a body again can construct a fresh unnamed type for the same
// argument. Intern these types within the worklist so recursive calls
// reuse the original key. The ownership pass verifies type identity
// independently before changing a signature.
type templateTypes struct {
	tuples    map[templateReceiver]*templateReceiver
	origins   ownership.TemplateOrigins
	unnamed   map[string]*types.Type
	projected map[*ir.Name]*types.Type
}

func (m *templateTypes) dispatchType(src ir.Node, bindings map[*ir.Name]*types.Type) *types.Type {
	t := receiverType(m.origins.Lookup(src), bindings)
	if field, ok := src.(*ir.SelectorExpr); ok && t == nil {
		return m.recordReceiver(field.X, bindings)
	}
	return t
}

// A local assertion may select a method whose argument also needs
// specialization. Only request the body here. The ownership pass
// independently checks the receiver and the guarded use.
func (m *templateTypes) optionalMethod(pkg *ir.Package, fn *ir.Func, call *ir.CallExpr, bindings map[*ir.Name]*types.Type) templateInstance {
	src := ownership.OptionalReceiver(fn, call)
	if src == nil {
		return templateInstance{}
	}
	method := ownership.OptionalTarget(call, m.dispatchType(src, bindings))
	if method == nil || !pkg.OwnershipTemplates[method] && !ownership.MethodTemplateBody(method) {
		return templateInstance{}
	}
	return m.key(method, ir.Nodes{src, call.Args[0]}, bindings)
}

func (m *templateTypes) key(fn *ir.Func, args ir.Nodes, bindings map[*ir.Name]*types.Type) templateInstance {
	key := templateInstance{fn: fn}
	if fn.Type().IsVariadic() {
		key.arity = len(args)
		for i, p := range args {
			if i >= fn.Type().NumParams()-1 || fn.Type().Param(i).Type.IsInterface() {
				t := receiverType(m.origins.Lookup(p), bindings)
				key.receivers = m.intern(key.receivers, i, t)
			}
		}
		return key
	}
	for i, p := range fn.Type().RecvParams() {
		if i >= len(args) {
			return templateInstance{fn: fn}
		}
		var t *types.Type
		switch {
		case p.Type.IsInterface():
			if field, ok := args[i].(*ir.SelectorExpr); ok && field.Op() == ir.ODOTPTR {
				if x, ok := field.X.(*ir.Name); ok {
					t = m.projected[x]
				}
			}
			if t == nil {
				t = receiverType(m.origins.Lookup(args[i]), bindings)
			}
		case p == fn.Type().Recv() && p.Type.IsPtr() && p.Type.Elem().IsStruct():
			t = m.recordReceiver(args[i], bindings)
			if t == nil {
				continue
			}
		default:
			continue
		}
		key.receivers = m.intern(key.receivers, i, t)
	}
	return key
}

func (m *templateTypes) intern(prev *templateReceiver, i int, t *types.Type) *templateReceiver {
	if t != nil && t.Sym() == nil {
		if m.unnamed == nil {
			m.unnamed = make(map[string]*types.Type)
		}
		id := t.LinkString()
		if canonical := m.unnamed[id]; canonical != nil {
			t = canonical
		} else {
			m.unnamed[id] = t
		}
	}

	if m.tuples == nil {
		m.tuples = make(map[templateReceiver]*templateReceiver)
	}
	r := templateReceiver{prev, i, t}
	if old := m.tuples[r]; old != nil {
		return old
	}
	m.tuples[r] = &r
	return &r
}

// A constructor may hide the concrete receiver of a subsequent
// method call. Distinguish uses by its unique interface input so a
// forwarded call can use the same key as a direct call. This is a
// specialization hint only. The field pass replays the initializer
// and the parameter pass checks the actual receiver after projection.
func (m *templateTypes) recordReceiver(arg ir.Node, bindings map[*ir.Name]*types.Type) *types.Type {
	switch x := m.origins.Lookup(arg).(type) {
	case *ir.Name:
		return m.projected[x]
	case *ir.CallExpr:
		var source ir.Node
		for _, a := range x.Args {
			if a.Type().IsInterface() && a.Type() != types.ErrorType {
				if source != nil {
					return nil
				}
				source = a
			}
		}
		return receiverType(m.origins.Lookup(source), bindings)
	}
	return nil
}

// A library can specialize a call if every interface parameter has a
// concrete binding. A method's receiver occupies the first slot.
func (key templateInstance) concrete() bool {
	if key.fn.Type().IsVariadic() {
		for r := key.receivers; r != nil; r = r.prev {
			if r.typ == nil {
				return false
			}
		}
		return true
	}
	params := key.fn.Type().RecvParams()
	r := key.receivers
	found := false
	for i := len(params) - 1; i >= 0; i-- {
		if !params[i].Type.IsInterface() {
			continue
		}
		if r == nil || r.index != i || r.typ == nil {
			return false
		}
		r = r.prev
		found = true
	}
	return found
}

// instantiateOwnershipTemplates materializes each referenced instance
// once. Scanning the growing function list follows forwarding calls and
// terminates even on recursive references. Do this before ownership
// analysis so the imported code is checked exactly like local code.
func instantiateOwnershipTemplates(pkg *ir.Package) {
	// Delay local template bodies until their first call. This makes
	// forwarding independent of the source declaration order. Reuse
	// the original body for the first receiver. Subsequent receivers
	// need fresh names and declarations from the serialized IR.
	// A library can also close the set of callers of a private copy
	// when it supplies all its concrete receiver types.
	main := types.LocalPkg.Name == "main"
	var work []*ir.Func
	local := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if _, ok := bodyReader[fn]; ok {
			switch {
			case !main:
				// A library's original declaration may be requested by
				// a later importer. Its parameter slots and forwarding
				// edges must stay independent of private instantiations.
				if ownership.LibraryInterfaceTemplate(fn) {
					local[fn] = false
					continue
				}
			case ownership.LocalInterfaceTemplate(fn):
				local[fn] = true
				continue
			case ownership.MethodTemplateBody(fn):
				// A method always needs a fresh signature. Keep the
				// original method type intact for interface resolution.
				local[fn] = false
				continue
			}
		}
		work = append(work, fn)
	}
	if len(local) == 0 && len(pkg.OwnershipTemplates) == 0 {
		return
	}
	var receivers templateTypes
	copies := make(map[templateInstance]*ir.Func)
	bindings := make(map[*ir.Name]*types.Type)
	// Scanning a fresh body can reveal recursive calls with permuted
	// receivers. Close a back edge on the active declaration instead
	// of expanding every permutation. The parameter solver checks
	// that the incoming types agree, including on recursive edges.
	type expansion struct{ decl, caller *ir.Func }
	parents := make(map[*ir.Func]expansion)
	var caller *ir.Func
	instance := func(key templateInstance, site ir.Node) *ir.Func {
		if fn := copies[key]; fn != nil {
			return fn
		}
		for f := caller; f != nil; f = parents[f].caller {
			if parents[f].decl == key.fn {
				if key.fn.Type().IsVariadic() {
					base.ErrorfAt(site.Pos(), 0, "ownership: recursive variadic specialization requires an unchanged argument list")
					return nil
				}
				return f
			}
		}
		fn := key.fn
		if local[fn] && !fn.Type().IsVariadic() {
			local[fn] = false
			work = append(work, fn)
		} else {
			first := len(pkg.Funcs)
			fn = ReadOwnershipTemplate(pkg, fn)
			if fn == nil {
				base.ErrorfAt(site.Pos(), 0, "ownership: no interface template body for %v", key.fn)
				return nil
			}
			work = append(work, pkg.Funcs[first:]...)
		}
		if len(fn.Body) == 0 {
			base.ErrorfAt(site.Pos(), 0, "ownership: empty interface template for %v", key.fn)
			return nil
		}
		if key.fn.Type().IsVariadic() && !ownership.ExpandInterfaceArguments(fn, key.arity) {
			base.ErrorfAt(site.Pos(), 0, "ownership: variadic interface arguments must be consumed by a direct range or forwarding call")
			return nil
		}
		// An interface template may reach a private helper through
		// multiple forwarding packages. Preserve the original call
		// before any call site is rebound to a local instance.
		if key.fn.Sym().Pkg != types.LocalPkg && key.fn.Type().Recv() == nil {
			ownership.RecordTemplateCalls(pkg, fn)
		}
		copies[key] = fn
		parents[fn] = expansion{key.fn, caller}
		if (!main || key.fn.Type().IsVariadic()) && !ownership.StandaloneTemplate(key.fn) {
			if pkg.OwnershipInstances == nil {
				pkg.OwnershipInstances = make(map[*ir.Func]bool)
			}
			pkg.OwnershipInstances[fn] = true
		}
		for r := key.receivers; r != nil; r = r.prev {
			if r.typ != nil {
				x := fn.Type().Param(r.index).Nname.(*ir.Name)
				if x.Type().IsInterface() {
					bindings[x] = r.typ
				} else {
					if receivers.projected == nil {
						receivers.projected = make(map[*ir.Name]*types.Type)
					}
					receivers.projected[x] = r.typ
				}
			}
		}
		return fn
	}
	bindMethod := func(call *ir.CallExpr, key templateInstance) {
		fn := instance(key, call)
		if fn == nil {
			return
		}
		if pkg.OwnershipMethodCalls == nil {
			pkg.OwnershipMethodCalls = make(map[*ir.CallExpr]*ir.Func)
		}
		pkg.OwnershipMethodCalls[call] = fn
	}
	for i := 0; i < len(work); i++ {
		caller = work[i]
		if call, method, arg := ownership.OptionalMethod(caller, bindings); method != nil {
			bindMethod(call, templateInstance{fn: method, receivers: receivers.intern(nil, 1, arg)})
		}
		ir.Visit(caller, func(v ir.Node) {
			call, ok := v.(*ir.CallExpr)
			if ok && call.Op() == ir.OCALLINTER && pkg.OwnershipMethodCalls[call] == nil {
				if key := receivers.optionalMethod(pkg, caller, call, bindings); key.fn != nil {
					bindMethod(call, key)
				} else if main {
					sel := call.Fun.(*ir.SelectorExpr)
					t := receivers.dispatchType(sel.X, bindings)
					if method := ownership.RecordDispatchTarget(call, t); method != nil && (pkg.OwnershipTemplates[method] || ownership.MethodTemplateBody(method)) {
						bindMethod(call, templateInstance{fn: method})
					}
				}
			}
			if !ok || call.Op() != ir.OCALLFUNC {
				return
			}
			name, _ := call.Fun.(*ir.Name)
			if sel, ok := call.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR && sel.Selection != nil && len(sel.Init()) == 0 {
				name = ir.MethodExprName(sel)
				// A promoted method or implicit receiver conversion
				// requires the wrapper that a private copy would bypass.
				if name == nil || name.Func == nil || name.Func.Type().Recv() == nil ||
					!types.Identical(sel.X.Type(), name.Func.Type().Recv().Type) || len(call.Args) != len(name.Func.Type().RecvParams()) ||
					!types.Identical(call.Args[0].Type(), sel.X.Type()) {
					return
				}
			}
			if name == nil || name.Class != ir.PFUNC {
				return
			}
			_, private := local[name.Func]
			if !private && !pkg.OwnershipTemplates[name.Func] || ownership.CallbackIndex(name.Func) >= 0 || ownership.LaunchTemplate(pkg, name.Func) || ownership.ContextTemplate(pkg, name.Func) || ownership.SliceUpdateTemplate(pkg, name.Func) || ownership.CollectionTemplate(pkg, name.Func) || ownership.GraphTemplate(pkg, name.Func) || ownership.SyncMethodTemplate(pkg, name.Func) || ownership.ResultPathTemplate(pkg, name.Func) {
				return
			}
			args := call.Args
			if name.Func.Type().IsVariadic() {
				var ok bool
				args, ok = ownership.InterfaceArguments(call)
				if !ok {
					return
				}
			}
			key := receivers.key(name.Func, args, bindings)
			if !main && !ownership.StandaloneTemplate(name.Func) && !key.concrete() {
				return
			}
			if fn := instance(key, call); fn != nil {
				if name.Func.Type().IsVariadic() {
					call.Args = args
					call.IsDDD = false
				}
				call.Fun = fn.Nname
			}
		})
	}
}

// ReadOwnershipTemplate reads a fresh body instead of sharing the original function's
// locals, method selectors, or mutable parameter types.
func ReadOwnershipTemplate(pkg *ir.Package, original *ir.Func) *ir.Func {
	pri, ok := bodyReaderFor(original)
	if !ok {
		return nil
	}
	sig := original.Type()
	sym := typecheck.LookupNum(".ownershipTemplate.", pkg.OwnershipNextTemplate)
	pkg.OwnershipNextTemplate++
	pos := original.Nname.Pos()
	fn := ir.NewFunc(pos, pos, sym, types.NewSignature(nil, templateFields(sig.RecvParams()), templateFields(sig.Results())))
	if sig.Recv() != nil {
		if pkg.OwnershipMethodOrigins == nil {
			pkg.OwnershipMethodOrigins = make(map[*ir.Func]*ir.Func)
		}
		pkg.OwnershipMethodOrigins[fn] = original
	}
	fn.Nname.Defn = fn
	fn.Pragma = ir.Noinline
	first := len(pkg.Funcs)
	pkg.Funcs = append(pkg.Funcs, fn)
	pri.funcBody(fn)
	readBodies(pkg, false, nil)
	ownership.ResolveTemplateFunctions(pkg, pkg.Funcs[first:])
	return fn
}

// DeclareParams populates Nname on the fields. Keep the original
// imported signature independent of the local calling convention.
func templateFields(fields []*types.Field) []*types.Field {
	out := make([]*types.Field, len(fields))
	for i, f := range fields {
		out[i] = types.NewField(f.Pos, f.Sym, f.Type)
	}
	return out
}

// These bindings guide code generation only. The ownership pass
// independently verifies each conversion, assignment and forwarding
// edge before changing a signature.
func receiverType(a ir.Node, bindings map[*ir.Name]*types.Type) *types.Type {
	if x, ok := a.(*ir.Name); ok {
		if t := bindings[x]; t != nil {
			return t
		}
		return typecheck.Target.OwnershipSingletons[x]
	}
	conv, ok := a.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE {
		return nil
	}
	t := conv.X.Type()
	base := t
	if t.IsPtr() {
		base = t.Elem()
	}
	if (base.Sym() == nil && !conv.Type().IsEmptyInterface()) || base.IsInterface() || base.HasShape() || base.IsFullyInstantiated() {
		return nil
	}
	return t
}
