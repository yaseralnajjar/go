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
	"cmd/internal/src"
)

// A method on a fixed synchronization record can name the same storage
// as its caller. Specialize by declaration and receiver identity, never
// by type alone. Each body goes through the ordinary field, guard and
// worker audits, including calls introduced by callback specialization.
type syncMethodKey struct {
	method *ir.Func
	root   ir.Node
}

type syncMethods struct {
	fresh, used ir.NameSet
	loans       map[*types.Type]bool // concrete receiver types in interface conversions
	inputs      ir.NameSet           // specialized formals that must borrow a local receiver
	local       map[*ir.Func]*ir.Func
	pkg         *ir.Package
	read        func(*ir.Package, *ir.Func) *ir.Func
	methods     map[*ir.Func]bool
	instances   map[syncMethodKey]*ir.Func
	locals      map[*ir.Name]*ir.AssignStmt
	roots       map[*ir.Name]ir.Node
	paths       map[receiverStep]ir.Node
	bound       map[*ir.Name]*ir.Name
}

// A synchronization method needs the identity of its receiver. Its
// directory entry requests a typed body, never permission to call it.
// Derive the classification from the signature on both sides of the
// archive boundary, including methods omitted by dependency selection.
func syncRecordMethod(fn *ir.Func) bool {
	sig := fn.Type()
	r := sig.Recv()
	if r == nil || !r.Type.IsPtr() || sig.IsVariadic() || sig.HasShape() || timerMethod(fn) {
		return false
	}
	t := r.Type.Elem()
	if t.Sym() == nil || t.IsFullyInstantiated() || !t.IsStruct() || methodTemplateSignature(fn) {
		return false
	}
	records := syncRecords{channels: true, contains: make(map[*types.Type]bool)}
	return records.aggregate(t)
}

// SyncMethodTemplate delays instantiation until the caller can bind
// the method to storage. Two receivers of one type need separate bodies.
func SyncMethodTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && syncRecordMethod(fn)
}

// Each synchronous expansion needs a private frame with the same
// receiver binding and argument order as the selected instance.
type methodFrames map[*ir.Func]func() *ir.Func

func bindSyncMethods(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) (methodFrames, *syncMethods) {
	records := syncRecords{channels: true, contains: make(map[*types.Type]bool)}
	p := syncMethods{pkg: pkg, read: read, methods: make(map[*ir.Func]bool)}
	for fn := range pkg.OwnershipTemplates {
		if syncRecordMethod(fn) {
			p.methods[fn] = true
		}
	}
	export := base.Ctxt.Pkgpath != "main" && base.Flag.Cfg.OwnershipRoots != nil
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) || fn.Pragma&^ir.Noinline != 0 ||
			fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || !syncRecordMethod(fn) {
			continue
		}
		p.methods[fn] = true
		if export {
			markTemplate(pkg, fn)
		}
	}
	// The syntax pass allows a structured launch in a selected
	// dependency method. Only a checked instance in the caller can
	// supply its worker graph. Never emit a callable method for it.
	if export {
		for _, fn := range pkg.Funcs {
			if fn.Type().Recv() != nil && !p.methods[fn] && ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGO }) {
				reject(fn, "method launch requires a fixed synchronization receiver")
			}
		}
	}
	if len(p.methods) == 0 && (base.Ctxt.Pkgpath != "main" || types.PkgMap()["sync"] == nil) {
		return nil, &p
	}
	p.instances = make(map[syncMethodKey]*ir.Func)
	p.local = make(map[*ir.Func]*ir.Func)
	p.locals = make(map[*ir.Name]*ir.AssignStmt)
	p.roots = make(map[*ir.Name]ir.Node)
	p.paths = make(map[receiverStep]ir.Node)
	p.bound = make(map[*ir.Name]*ir.Name)
	for _, x := range pkg.Externs {
		if x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
			x.Sym().Linkname == "" && x.Defn == nil && x.Embed == nil && records.aggregate(x.Type()) {
			p.roots[x] = x
		}
	}
	// Only a single-entry main can use a fixed storage identity.
	// In other frames retain the original fresh allocation per invocation.
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) || p.original(fn) || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
			continue
		}
		fixed := frameMain(fn) && entryFrame(fn)
		if fixed {
			fn.Body = records.splitDeclarations(fn)
		}
		for _, stmt := range fn.Body {
			x := records.declaration(fn, stmt)
			if x == nil {
				continue
			}
			if !fixed {
				if pointer(x.Type()) && !x.Addrtaken() || x.Type().IsStruct() && plain(x.Type()) {
					p.fresh.Add(x)
				}
				continue
			}
			as := stmt.(*ir.AssignStmt)
			y := as.Y
			if y != nil && y.Op() == ir.OPTRLIT {
				y = y.(*ir.AddrExpr).X
			}
			if y == nil || y.Op() == ir.ONEW || inputLiteral(y) {
				p.locals[x] = as
			}
		}
	}
	if !export && len(p.locals)+len(p.roots)+len(p.fresh) == 0 {
		return nil, &p
	}

	// The reader appends private copies and their nested closures. A
	// recursive method edge finds the already registered instance.
	for i := 0; i < len(pkg.Funcs); i++ {
		fn := pkg.Funcs[i]
		if !p.original(fn) {
			ir.EditChildrenWithHidden(fn, p.bind)
		}
	}
	direct := p.bindPublishedFields()
	if len(p.local) != 0 && len(p.loans) == 0 {
		p.verifyLocalMethods()
	}

	if !export && len(p.instances)+len(p.local) == 0 && !direct {
		return nil, &p
	}
	// The main package has no importers. Retire the entire method
	// set for a specialized receiver, including unused methods that
	// call another method on it. verifyTemplates rejects any reference
	// left without a checked instance.
	if base.Ctxt.Pkgpath == "main" {
		bound := make(map[*types.Type]bool)
		for method := range p.local {
			bound[method.Type().Recv().Type.Elem()] = true
		}
		for key := range p.instances {
			bound[key.method.Type().Recv().Type.Elem()] = true
		}
		for fn := range p.methods {
			if bound[fn.Type().Recv().Type.Elem()] {
				markTemplate(pkg, fn)
			}
		}
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		for f := fn; f != nil; f = f.ClosureParent {
			if p.methods[f] && pkg.OwnershipTemplates[f] {
				fn.Body = nil
				return true
			}
		}
		return false
	})
	if len(p.instances) == 0 && !direct {
		return nil, &p
	}
	var inputs receiverInputs
	for _, fn := range pkg.Funcs {
		if frameMain(fn) {
			ir.WithFunc(fn, func() { inputs.declare(&p, fn) })
		}
	}
	for _, fn := range pkg.Funcs {
		p.rewrite(fn)
	}
	if len(inputs.order) > 0 && base.Errors() == 0 {
		inputs.expandUpdates(&p)
		if base.Errors() == 0 {
			inputs.lift(&p)
		}
	}
	if base.Errors() == 0 {
		p.exposeSnapshots(&inputs)
	}
	frames := make(methodFrames)
	for key, fn := range p.instances {
		if handoffWorker(fn) && key.method.Pragma == 0 {
			frames[fn] = func() *ir.Func {
				return p.frame(key, fn, &inputs)
			}
		}
	}
	return frames, &p
}

// Expose fresh receiver bindings before specializing method calls.
// Require independent operands, as in the later declaration pass.
func (p syncRecords) splitDeclarations(fn *ir.Func) ir.Nodes {
	var body ir.Nodes
	start := 0
	for i, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignListStmt)
		if !ok || !slices.ContainsFunc(as.Lhs, func(n ir.Node) bool {
			t := n.Type()
			return t.IsPtr() && p.aggregate(t.Elem())
		}) || !independentDecls(fn, as, nil) {
			continue
		}
		body = append(body, fn.Body[start:i]...)
		body = append(body, splitDecls(as)...)
		start = i + 1
	}
	if start == 0 {
		return fn.Body
	}
	return append(body, fn.Body[start:]...)
}

func (p *syncMethods) original(fn *ir.Func) bool {
	for fn.ClosureParent != nil {
		fn = fn.ClosureParent
	}
	return p.methods[fn]
}

// Only a pure address of a private record or an already proven non-nil
// pointer can disappear from the argument list. A method value saves
// that address at binding time, so replacing the pointer is forbidden.
func (p *syncMethods) instance(sel *ir.SelectorExpr, recv ir.Node) *ir.Func {
	if sel.Selection == nil || sel.Prealloc != nil || len(sel.Init()) != 0 || len(recv.Init()) != 0 {
		return nil
	}
	name := ir.MethodExprName(sel)
	if name == nil || !p.methods[name.Func] || !types.Identical(recv.Type(), name.Type().Recv().Type) {
		return nil
	}
	var root ir.Node
	switch x := recv.(type) {
	case *ir.Name:
		root = p.location(x)
	case *ir.AddrExpr:
		if x.Op() == ir.OADDR && x.Prealloc == nil {
			root = p.location(x.X)
		}
	}
	if root == nil || !types.Identical(root.Type(), recv.Type().Elem()) {
		return nil
	}
	key := syncMethodKey{name.Func, root}
	if fn := p.instances[key]; fn != nil {
		return fn
	}
	fn := p.read(p.pkg, name.Func)
	if !p.attach(fn, key) {
		reject(sel, "cannot verify synchronization method receiver")
		return nil
	}

	p.instances[key] = fn
	markTemplate(p.pkg, name.Func)
	return fn
}

// A binding identifies storage by the declaration and every embedded
// field or constant array index. Intern paths so that a recursive call
// on the same subrecord sees the original instance. Never follow a
// pointer stored in a field, even if its target type is the same.
type receiverStep struct {
	parent ir.Node
	key    recordKey
}

func (p *syncMethods) location(n ir.Node) ir.Node {
	if len(n.Init()) != 0 {
		return nil
	}
	if x, ok := n.(*ir.Name); ok {
		x = x.Canonical()
		if root := p.roots[x]; root != nil {
			return root
		}
		if p.locals[x] == nil {
			return nil
		}
		t := x.Type()
		if t.IsPtr() {
			t = t.Elem()
		}
		root := ir.NewNameAt(x.Pos(), typecheck.LookupNum(".syncReceiver", len(p.pkg.Externs)), t)
		root.Class = ir.PEXTERN
		p.pkg.Externs = append(p.pkg.Externs, root)
		p.roots[x] = root
		return root
	}
	base, key := recordStep(n)
	if base == nil || n.Type().IsPtr() {
		return nil
	}
	parent := p.location(base)
	if parent == nil {
		return nil
	}
	step := receiverStep{parent, key}
	if root := p.paths[step]; root != nil {
		return root
	}
	node := ir.Copy(n)
	if key.field != nil {
		if !parent.Type().IsStruct() || !slices.Contains(parent.Type().Fields(), key.field) {
			return nil
		}
		projectCell(node, parent)
	} else {
		node.(*ir.IndexExpr).X = parent
	}
	p.paths[step] = node
	return node
}

// Both fixed and borrowed instances come from the same typed method
// template. Verify the origin and explicit receiver before changing
// its calling convention or borrowing any fields.
func (p *syncMethods) receiver(fn, method *ir.Func) *ir.Name {
	if fn == nil || len(fn.Dcl) == 0 || p.pkg.OwnershipMethodOrigins[fn] != method {
		return nil
	}
	recv := fn.Dcl[0]
	sig := fn.Type()
	if sig.NumParams() != method.Type().NumParams()+1 || sig.Param(0).Nname != recv ||
		recv.Class != ir.PPARAM || recv.Curfn != fn || recv.Addrtaken() ||
		!types.Identical(recv.Type(), method.Type().Recv().Type) {
		return nil
	}
	delete(p.pkg.OwnershipMethodOrigins, fn)
	if method.Sym().Pkg != types.LocalPkg {
		RecordTemplateCalls(p.pkg, fn)
	}
	return recv
}

func (p *syncMethods) attach(fn *ir.Func, key syncMethodKey) bool {
	recv := p.receiver(fn, key.method)
	if recv == nil || !types.Identical(recv.Type().Elem(), key.root.Type()) {
		return false
	}
	sig := fn.Type()
	p.roots[recv] = key.root
	fn.Dcl = fn.Dcl[1:]
	fn.Nname.SetType(types.NewSignature(nil, sig.Params()[1:], sig.Results()))
	return true
}

// Read from the original declaration. A specialized symbol has no
// serialized body of its own. Reuse the fixed receiver graph so that
// nested calls and channel arguments keep their original identities.
func (p *syncMethods) boundFrame(key syncMethodKey) *ir.Func {
	fn := readFrame(p.pkg, key.method, p.read)
	if !p.attach(fn, key) {
		return nil
	}
	ir.EditChildrenWithHidden(fn, p.bind)
	p.rewrite(fn)
	return fn
}

func (p *syncMethods) frame(key syncMethodKey, instance *ir.Func, in *receiverInputs) *ir.Func {
	fn := p.boundFrame(key)
	if fn == nil {
		return nil
	}
	bindings := make(map[receiverUse]*ir.Name)
	addReceiverParams(fn, in.arguments[instance], bindings)
	if !types.Identical(fn.Type(), instance.Type()) {
		return nil
	}
	in.rewrite(fn, nil, func(u receiverUse) *ir.Name {
		if x := bindings[u]; x != nil {
			return x
		}
		reject(fn, "missing input for synchronous receiver")
		return u.source
	})
	return fn
}

func (p *syncMethods) bind(n ir.Node) ir.Node {
	switch v := n.(type) {
	case *ir.ConvExpr:
		p.prepareLoan(v)
	case *ir.CallExpr:
		if sel, ok := v.Fun.(*ir.SelectorExpr); ok && v.Op() == ir.OCALLFUNC && sel.Op() == ir.OMETHEXPR && len(v.Args) != 0 {
			if fn := p.localMethod(sel, v.Args[0]); fn != nil {
				bindLocalCall(v, fn)
			} else if fn := p.instance(sel, v.Args[0]); fn != nil {
				v.Fun = fn.Nname
				v.Args = v.Args[1:]
				if fn.Type().NumResults() > 1 {
					v.SetType(fn.Type().ResultsTuple())
				}
			}
		}
	case *ir.SelectorExpr:
		if v.Op() == ir.OMETHVALUE {
			if fn := p.instance(v, v.X); fn != nil {
				if !types.Identical(v.Type(), fn.Type()) {
					reject(v, "invalid bound method signature")
					return n
				}
				return fn.Nname
			}
		}
	case *ir.AssignStmt:
		x, ok := v.X.(*ir.Name)
		if ok && v.Def && x.Defn == v && x.Class == ir.PAUTO && !x.IsClosureVar() && !x.AutoTemp() && recordDecl(v, x) &&
			v.Y != nil && v.Y.Op() == ir.OMETHVALUE && !ir.Reassigned(x) {
			if f, ok := p.bind(v.Y).(*ir.Name); ok && f.Class == ir.PFUNC && types.Identical(x.Type(), f.Type()) {
				p.bound[x] = f
				empty := ir.NewBlockStmt(v.Pos(), nil)
				empty.SetTypecheck(1)
				return empty
			}
		}
	}
	ir.EditChildrenWithHidden(n, p.bind)
	return n
}

func (p *syncMethods) rewrite(fn *ir.Func) {
	remove := func(x *ir.Name) bool {
		x = x.Canonical()
		return p.bound[x] != nil || p.roots[x] != nil && p.roots[x] != x
	}
	fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return false
		}
		x, ok := as.X.(*ir.Name)
		return ok && remove(x) && p.locals[x] == as
	})
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if sel, ok := n.(*ir.SelectorExpr); ok && (sel.Op() == ir.ODOT || sel.Op() == ir.ODOTPTR) && len(sel.Init()) == 0 && sel.Prealloc == nil {
			if x, ok := sel.X.(*ir.Name); ok {
				if root := p.roots[x.Canonical()]; root != nil {
					return projectCell(sel, ir.DeepCopy(src.NoXPos, root))
				}
			}
		}
		if x, ok := n.(*ir.Name); ok {
			if f := p.bound[x.Canonical()]; f != nil {
				return f
			}
			if remove(x) {
				reject(n, "synchronization receiver must remain bound to one record")
			}
			return n
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
	fn.Dcl = slices.DeleteFunc(fn.Dcl, remove)
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
}
