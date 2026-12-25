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

// Group by concrete receiver types in parameter order. At most two
// independently varying receivers keep the number of instances per
// declaration at most quadratic even if recursive calls permute them.
// Wider signatures retain one shared instance, checked as before.
type templateInstance struct {
	fn        *ir.Func
	receivers [2]templateReceiver
}

type templateReceiver struct {
	index int
	typ   *types.Type
}

// Reading a body again can construct a fresh unnamed type for the same
// argument. Intern these types within the worklist so recursive calls
// reuse the original key. The ownership pass verifies type identity
// independently before changing a signature.
type templateTypes struct {
	origins   ownership.TemplateOrigins
	unnamed   map[string]*types.Type
	projected map[*ir.Name]*types.Type
}

// A local assertion may select a method whose argument also needs
// specialization. Only request the body here. The ownership pass
// independently checks the receiver and the guarded use.
func (m *templateTypes) optionalMethod(pkg *ir.Package, fn *ir.Func, call *ir.CallExpr, bindings map[*ir.Name]*types.Type) templateInstance {
	src := ownership.OptionalReceiver(fn, call)
	if src == nil {
		return templateInstance{}
	}
	t := receiverType(m.origins.Lookup(src), bindings)
	if field, ok := src.(*ir.SelectorExpr); ok && t == nil {
		t = m.recordReceiver(field.X, bindings)
	}
	method := ownership.OptionalTarget(call, t)
	if method == nil || !pkg.OwnershipTemplates[method] && !ownership.MethodTemplateBody(method) {
		return templateInstance{}
	}
	return m.key(method, ir.Nodes{src, call.Args[0]}, bindings)
}

func (m *templateTypes) key(fn *ir.Func, args ir.Nodes, bindings map[*ir.Name]*types.Type) templateInstance {
	key := templateInstance{fn: fn}
	n := 0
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
		if n == len(key.receivers) {
			return templateInstance{fn: fn}
		}
		if t != nil && t.Sym() == nil {
			if m.unnamed == nil {
				m.unnamed = make(map[string]*types.Type)
			}
			id := t.LinkString()
			if prev := m.unnamed[id]; prev != nil {
				t = prev
			} else {
				m.unnamed[id] = t
			}
		}
		key.receivers[n] = templateReceiver{i, t}
		n++
	}
	return key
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

// concrete reports whether the key accounts for every interface
// parameter of a free function. An unknown or wider signature stays
// a template until a consumer can prove its calling convention.
func (key templateInstance) concrete() bool {
	if key.fn.Type().Recv() != nil {
		return false
	}
	n := 0
	for i, p := range key.fn.Type().Params() {
		if p.Type.IsInterface() {
			if n == len(key.receivers) || key.receivers[n].index != i || key.receivers[n].typ == nil {
				return false
			}
			n++
		}
	}
	return n != 0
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
	if !main && len(pkg.OwnershipTemplates) == 0 {
		return
	}
	var work []*ir.Func
	local := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if _, ok := bodyReader[fn]; ok && main {
			switch {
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
	instance := func(key templateInstance, site ir.Node) *ir.Func {
		if fn := copies[key]; fn != nil {
			return fn
		}
		fn := key.fn
		if local[fn] {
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
		// An interface template may reach a private helper through
		// multiple forwarding packages. Preserve the original call
		// before any call site is rebound to a local instance.
		if key.fn.Sym().Pkg != types.LocalPkg && key.fn.Type().Recv() == nil {
			ownership.RecordTemplateCalls(pkg, fn)
		}
		copies[key] = fn
		for _, r := range key.receivers {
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
		if main {
			if call, method, arg := ownership.OptionalMethod(work[i], bindings); method != nil {
				bindMethod(call, templateInstance{fn: method, receivers: [2]templateReceiver{{1, arg}}})
			}
		}
		ir.Visit(work[i], func(v ir.Node) {
			call, ok := v.(*ir.CallExpr)
			if ok && main && call.Op() == ir.OCALLINTER && pkg.OwnershipMethodCalls[call] == nil {
				if key := receivers.optionalMethod(pkg, work[i], call, bindings); key.fn != nil {
					bindMethod(call, key)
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
			key := receivers.key(name.Func, call.Args, bindings)
			specialize := !main && !ownership.StandaloneTemplate(name.Func)
			if specialize && !key.concrete() {
				return
			}
			if fn := instance(key, call); fn != nil {
				if specialize {
					if pkg.OwnershipInstances == nil {
						pkg.OwnershipInstances = make(map[*ir.Func]bool)
					}
					pkg.OwnershipInstances[fn] = true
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
