// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// ContextOperation reports the cancellation operations supplied by the
// ownership compiler. Only the checked standard library declares them.
func ContextOperation(name string) bool {
	switch name {
	case "Background", "TODO", "WithCancel", "WithTimeout", "WithDeadline", "WithValue",
		"WithCancelCause", "WithTimeoutCause", "WithDeadlineCause", "Cause", "WithoutCancel":
		return true
	}
	return false
}

func contextType(t *types.Type) bool {
	return t != nil && t.IsInterface() && t.Sym() != nil && t.Sym().Pkg != nil && t.Sym().Pkg.Path == "context" && t.Sym().Name == "Context" && !t.HasShape() && !t.IsFullyInstantiated()
}

func contextOperation(fn *ir.Func) string {
	if fn == nil || fn.Sym() == nil || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "context" || fn.Sym().Linkname != "" {
		return ""
	}
	sig := fn.Type()
	if sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumResults() == 0 {
		return ""
	}
	name := fn.Sym().Name
	if name == "Cause" && sig.NumParams() == 1 && contextType(sig.Param(0).Type) && sig.NumResults() == 1 && sig.Result(0).Type == types.ErrorType {
		return name
	}
	if !contextType(sig.Result(0).Type) {
		return ""
	}
	switch name {
	case "WithoutCancel":
		if sig.NumParams() == 1 && contextType(sig.Param(0).Type) && sig.NumResults() == 1 {
			return name
		}
	case "Background", "TODO":
		if sig.NumParams() == 0 && sig.NumResults() == 1 {
			return name
		}
	case "WithValue":
		if sig.NumParams() == 3 && sig.NumResults() == 1 && contextType(sig.Param(0).Type) && sig.Param(1).Type.IsEmptyInterface() && sig.Param(2).Type.IsEmptyInterface() {
			return name
		}
	case "WithCancel", "WithTimeout", "WithDeadline", "WithCancelCause", "WithTimeoutCause", "WithDeadlineCause":
		if sig.NumResults() != 2 || sig.NumParams() < 1 || !contextType(sig.Param(0).Type) {
			return ""
		}
		f := sig.Result(1).Type
		if !f.IsKind(types.TFUNC) || f.Sym() == nil || f.Sym().Pkg != fn.Sym().Pkg || f.Recv() != nil || f.IsVariadic() || f.NumResults() != 0 {
			return ""
		}
		if name == "WithCancelCause" {
			if sig.NumParams() == 1 && f.Sym().Name == "CancelCauseFunc" && f.NumParams() == 1 && f.Param(0).Type == types.ErrorType {
				return name
			}
			return ""
		}
		if f.Sym().Name != "CancelFunc" || f.NumParams() != 0 {
			return ""
		}
		if name == "WithCancel" && sig.NumParams() == 1 {
			return name
		}
		clock, cause := strings.CutSuffix(name, "Cause")
		if cause {
			if sig.NumParams() != 3 || sig.Param(2).Type != types.ErrorType {
				return ""
			}
		} else if sig.NumParams() != 2 {
			return ""
		}
		if clock == "WithTimeout" && durationType(sig.Param(1).Type, types.PkgMap()["time"]) ||
			clock == "WithDeadline" && timestampType(sig.Param(1).Type) {
			return name
		}
	}
	return ""
}

// A context never becomes an interface box. Its controller and every
// observer must be accounted for in the original scope. Workers receive
// only the scheduler handle and any requested timestamp by value.
type cancelScope struct {
	parent   *cancelScope
	family   *cancelScope   // first derived context, nil for Background or TODO
	shared   bool           // set on family if a context or controller escapes to a worker
	ordered  bool           // distinguish the first cancellation from later ones
	expiry   int64          // outcome to publish when this deadline wins
	when     *ir.Name       // private absolute deadline, zero after manual cancellation
	children []*cancelScope // private children in declaration order
	birth    contextSite
	gate     *ir.Name
	source   *ir.Name // borrowed ancestor signal for a worker-private subtree
	local    *ir.Name
	deadline *ir.Name // immutable effective time, including inherited deadlines
}

type contextPlan struct {
	data      map[*ir.Name]*contextEntry
	frames    *contextFrames
	sites     map[ir.Node]contextSite
	fn        *ir.Func
	values    map[*ir.Name]*cancelScope
	controls  map[*ir.Name]*cancelScope
	arguments []*ir.Name // handles substituted into context helpers
	snapshots map[*ir.Name]*ir.Name
}

func takeContextIntrinsics(pkg *ir.Package) {
	if base.Ctxt.Pkgpath != "context" || !base.Flag.Std {
		return
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if fn.Type().Recv() != nil || !ContextOperation(fn.Sym().Name) {
			return false
		}
		pragma := ir.PragmaFlag(0)
		if fn.Type().NumParams() == 0 {
			pragma = ir.Noescape
		}
		if contextOperation(fn) == "" || fn.Pragma != pragma || len(fn.Body) != 0 {
			reject(fn, "invalid context operation declaration")
		}
		markIntrinsic(pkg, fn)
		return true
	})
}

// PrepareContexts exposes the calls made by context helpers before
// placing collection results and specializing interface arguments. In the entry package the reader
// already has all source bodies. Libraries must first prune unreferenced
// declarations against their importers' roots.
func PrepareContexts(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	if base.Ctxt.Pkgpath == "main" {
		pkg.OwnershipSignals = lowerContexts(pkg, read)
	}
}

// Analyze retained bodies only. An unused declaration in an imported
// package contributes no cancellation effects to this program.
func lowerContexts(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) contextSignals {
	if types.PkgMap()["context"] == nil {
		return nil
	}
	// Index static error identities before replacing Cause calls. Leave
	// initializer removal and the final audit of all references to the
	// ordinary error pass, after local factory summaries are available.
	for _, fn := range pkg.Inits {
		if fn.IsPackageInit() {
			for _, stmt := range fn.Body {
				recordSentinel(pkg, stmt, nil)
			}
		}
	}
	frames := planContextFrames(pkg, read)
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) || fn.OClosure != nil {
			continue
		}
		if !usesContext(fn) {
			continue
		}
		p := contextPlan{frames: frames, fn: fn, values: make(map[*ir.Name]*cancelScope), controls: make(map[*ir.Name]*cancelScope)}
		ir.WithFunc(fn, func() {
			if frameMain(fn) {
				wrapContextWorkers(pkg, fn)
			}
			p.bind(pkg)
			if base.Errors() == 0 {
				p.rewrite()
			}
		})
	}
	return frames.signals
}

func usesContext(fn *ir.Func) bool {
	return ir.Any(fn, func(n ir.Node) bool {
		if cl, ok := n.(*ir.ClosureExpr); ok {
			return usesContext(cl.Func)
		}
		return contextOperation(directTarget(n)) != ""
	})
}

func rootCall(n ir.Node) bool {
	switch contextOperation(directTarget(n)) {
	case "TODO", "Background":
		c := n.(*ir.CallExpr)
		return frameOperation(c) && len(c.Args) == 0 && len(c.Fun.Init()) == 0
	}
	return false
}

// WithoutCancel cuts the signal edge but retains the value chain. Only
// elide the call after proving its operand denotes a non-nil context.
func detachedParent(n ir.Node) ir.Node {
	if contextOperation(directTarget(n)) == "WithoutCancel" {
		call := n.(*ir.CallExpr)
		if frameOperation(call) && len(call.Fun.Init()) == 0 && len(call.Args) == 1 {
			return call.Args[0]
		}
	}
	return nil
}

func (p *contextPlan) parent(n ir.Node) *cancelScope {
	if rootCall(n) {
		return new(cancelScope)
	}
	if source := detachedParent(n); source != nil && p.parent(source) != nil {
		return new(cancelScope)
	}
	x, _ := n.(*ir.Name)
	return p.values[x]
}

type contextSite struct {
	block *lexicalScope
	order int
}

// A declaration dominates later statements in its own block and their
// descendants. Every pass through a loop creates a new set of bindings.
func (s contextSite) live(at contextSite) bool {
	return s.order < at.order && s.block.contains(at.block)
}

type contextBinding struct {
	init  ir.Nodes
	scope *cancelScope
	call  *ir.CallExpr
	timed bool
}

// Plan all bindings before choosing a representation. Descendants can
// introduce a timer or a worker after their parent was declared. Only
// derived contexts share a family, never unrelated children of Background.
func (p *contextPlan) bind(pkg *ir.Package) {
	if p.data == nil {
		p.data = make(map[*ir.Name]*contextEntry)
	}
	// Expose lexical declarations in callees before choosing storage.
	// Validate every substituted context, even an unused parameter.
	p.expandContextCalls()
	if base.Errors() == 0 {
		projectContextRecords(p.fn)
	}
	if base.Errors() != 0 {
		return
	}

	fn := p.fn
	var captured ir.NameSet
	ir.Visit(fn, func(n ir.Node) {
		if goStmt, ok := n.(*ir.GoDeferStmt); ok && goStmt.Op() == ir.OGO {
			if call, ok := goStmt.Call.(*ir.CallExpr); ok {
				if x, ok := call.Fun.(*ir.Name); ok {
					captured.Add(x.Canonical())
				}
			}
		}
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range cl.Func.ClosureVars {
				captured.Add(v.Canonical())
			}
		}
	})
	var root lexicalScope
	var order ir.Nodes
	p.sites = make(map[ir.Node]contextSite)
	root.walk(fn.Body, func(n ir.Node, block *lexicalScope) {
		p.sites[n] = contextSite{block, len(order)}
		order.Append(n)
	})
	bindings := make(map[ir.Node]contextBinding)
	for _, stmt := range order {
		if as, ok := stmt.(*ir.AssignStmt); ok && as.Def && as.Y != nil {
			x := recordLocal(fn, as)
			if x != nil && x.Defn == as && contextType(x.Type()) && recordDecl(as, x) && !ir.Reassigned(x) {
				if contextOperation(directTarget(as.Y)) == "WithValue" {
					b, ok := p.withValue(as.Y.(*ir.CallExpr), x)
					if !ok {
						reject(as, "WithValue requires a checked parent, a constant or empty struct key and a copyable payload")
						return
					}
					if s := p.values[x]; s.family != nil && captured.Has(x) {
						s.family.shared = true
					}
					bindings[stmt] = b
					continue
				}
				if s := p.parent(as.Y); s != nil {
					// Every immutable alias observes the same signal. An
					// alias captured later can make the whole tree shared.
					if s.family != nil && captured.Has(x) {
						s.family.shared = true
					}
					p.values[x] = s
					p.data[x] = p.entries(as.Y)
					bindings[stmt] = contextBinding{}
					continue
				}
			}
		}
		as, ok := stmt.(*ir.AssignListStmt)
		if !ok || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) != 2 || len(as.Rhs) != 2 || !freshDecls(fn, as) {
			continue
		}
		call := resultInvocation(as.Rhs)
		if call == nil {
			continue
		}
		target := directTarget(call)
		op := contextOperation(target)
		if op == "" || target.Type().NumResults() != 2 {
			continue
		}
		ctx, cancel := as.Lhs[0].(*ir.Name), as.Lhs[1].(*ir.Name)
		if !frameOperation(call) || len(call.Args) != target.Type().NumParams() ||
			!verifiedResultTemps(fn, target.Type(), resultCallInit(as.Rhs[0]), as.Rhs) ||
			ctx.Addrtaken() || cancel.Addrtaken() || ir.Reassigned(ctx) || ir.Reassigned(cancel) {
			reject(call, "cancellation requires fresh, immutable context and cancel bindings")
			return
		}
		parent := p.parent(call.Args[0])
		if parent == nil {
			reject(call, "cancellation requires a checked immutable parent")
			return
		}
		scope := &cancelScope{parent: parent, family: parent.family, birth: p.sites[stmt]}
		if scope.family == nil {
			scope.family = scope
		}
		timed := op != "WithCancel" && op != "WithCancelCause"
		if timed {
			scope.expiry = p.outcome(call.Args[2:], contextExpired)
		}
		// Only an already captured handle can cross a worker boundary.
		// Its channel stays in the scheduler. Descendants in this
		// frame own only scalar state and borrow the same handle.
		scope.source = parent.source
		if parent.gate != nil {
			scope.source = parent.gate
		}
		if timed || op == "WithCancelCause" || scope.source != nil {
			scope.family.ordered = true
		}
		if captured.Has(ctx) || captured.Has(cancel) {
			scope.family.shared = true
		}
		p.values[ctx], p.controls[cancel] = scope, scope
		p.data[ctx] = p.entries(call.Args[0])
		bindings[stmt] = contextBinding{scope: scope, call: call, timed: timed}
	}
	for _, v := range p.arguments {
		if p.values[v] == nil {
			reject(v, "context helper requires a checked immutable context")
			return
		}
	}
	// Plan in declaration order and splice at the original statement.
	// A channel captured by a worker still needs a single entry slot.
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		binding, ok := bindings[stmt]
		if !ok || base.Errors() != 0 {
			return nil
		}
		scope, call := binding.scope, binding.call
		if scope == nil {
			if len(binding.init) > 0 {
				return binding.init
			}
			return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(stmt.Pos(), nil))}
		}
		var body ir.Nodes
		pos := call.Pos()
		if !scope.family.shared && !scope.family.ordered {
			state := ir.NewAssignStmt(pos, nil, ir.NewZero(pos, types.Types[types.TINT]))
			scope.local = bindOwnerSlot(fn, state, types.Types[types.TINT])
			return ir.Nodes{typecheck.Stmt(state)}
		}
		if scope.source != nil && scope.family.shared {
			reject(call, "worker-private context cannot escape its frame")
			return nil
		}
		scope.deadline = scope.parent.deadline
		if !scope.family.shared {
			var tick, inherited ir.Node
			if binding.timed {
				tick, inherited = scope.clock(fn, call, &body)
				if tick == nil {
					return nil
				}
			}
			p.arm(scope, pos, tick, inherited, &body)
			return body
		}
		if !frameMain(fn) || scope.birth.block != &root {
			reject(call, "shared cancellation requires a scheduler entry")
			return nil
		}
		scope.gate = fn.NewLocal(pos, typecheck.LookupNum(".done", len(fn.Dcl)), types.NewChan(types.NewStruct(nil), types.Cboth))
		body.Append(makeWorkerChannel(scope.gate, 0))
		if parent := scope.parent.gate; parent != nil {
			child := typecheck.ConvNop(scope.gate, types.Types[types.TUNSAFEPTR])
			body.Append(signalCall(pos, "ownershipSignalLink", parent, child))
		}
		if binding.timed {
			scope.watch(pkg, fn, call, &body)
		}
		return body
	})
}

func timestampType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg == types.PkgMap()["time"] && t.Sym().Name == "Time" && smallAggregate(t)
}

// Compare the original times, before converting to a scheduler delay.
// Time.Before chooses monotonic or wall readings according to both
// operands. On equality the child retains its own location and reading.
func (s *cancelScope) clock(fn *ir.Func, call *ir.CallExpr, body *ir.Nodes) (ir.Node, ir.Node) {
	pos := call.Pos()
	save := func(v ir.Node) *ir.Name {
		as := ir.NewAssignStmt(pos, nil, v)
		x := bindOwnerSlot(fn, as, v.Type())
		body.Append(typecheck.Stmt(as))
		return x
	}
	d := call.Args[1]
	if durationType(d.Type(), types.PkgMap()["time"]) {
		d = clockMethod(pos, "deadline", d)
		if d == nil {
			return nil, nil
		}
	}
	s.deadline = save(d)
	var inherited ir.Node = typecheck.DefaultLit(ir.NewBool(pos, false), types.Types[types.TBOOL])
	if parent := s.parent.deadline; parent != nil {
		parent = captureLocal(fn, parent)
		earlier := clockMethod(pos, "Before", parent, s.deadline)
		if earlier == nil {
			return nil, nil
		}
		inherited = save(earlier)
		useParent := ir.NewAssignStmt(pos, s.deadline, parent)
		body.Append(typecheck.Stmt(ir.NewIfStmt(pos, inherited, ir.Nodes{useParent}, nil)))
		// The branch may write the candidate. Only the single definition
		// after the join may be captured by a worker.
		s.deadline = save(s.deadline)
	}
	tick := clockMethod(pos, "timerTick", s.deadline)
	if tick == nil {
		return nil, nil
	}
	return save(tick), inherited
}

func (s *cancelScope) watch(pkg *ir.Package, fn *ir.Func, call *ir.CallExpr, body *ir.Nodes) {
	tick, inherited := s.clock(fn, call, body)
	if tick == nil {
		return
	}
	pos := call.Pos()
	decl := ir.NewAssignStmt(pos, nil, signalCall(pos, "ownershipSignalDeadline", s.gate, tick, inherited, ir.NewInt(pos, s.expiry)))
	when := bindOwnerSlot(fn, decl, types.Types[types.TUINT64])
	body.Append(typecheck.Stmt(decl))
	task := ir.NewClosureFunc(pos, pos, ir.OGO, types.NewSignature(nil, nil, nil), fn, pkg, 0)
	task.DeclareParams(true)
	task.Endlineno = pos
	body.Append(timerWorker(pos, task, s.gate, when))
}

// Validate the complete signature before constructing a method
// expression. Its implementation still needs a checked method summary.
func clockMethod(pos src.XPos, name string, args ...ir.Node) ir.Node {
	t := args[0].Type()
	for _, m := range t.Methods() {
		sig := m.Type
		if m.Sym.Name != name || sig.Recv().Type != t || sig.IsVariadic() || sig.NumParams() != len(args)-1 || sig.NumResults() != 1 {
			continue
		}
		result := sig.Result(0).Type
		switch name {
		case "deadline":
			if !timestampType(result) {
				continue
			}
		case "Before":
			if sig.Param(0).Type != args[1].Type() || result != types.Types[types.TBOOL] {
				continue
			}
		case "timerTick":
			if result != types.Types[types.TUINT64] {
				continue
			}
		}
		return typecheck.Call(pos, typecheck.NewMethodExpr(pos, t, m.Sym), args, false)
	}
	reject(args[0], "missing or invalid checked clock method "+name)
	return nil
}

// Replace only the checked pair of result temporaries. The original
// assignment retains its destinations, evaluation order and declarations.
func (p *contextPlan) readDeadline(as *ir.AssignListStmt) {
	if as.Op() != ir.OAS2 || len(as.Rhs) != 2 {
		return
	}
	call := resultInvocation(as.Rhs)
	if call == nil {
		return
	}
	scope := p.observer(call, "Deadline")
	if scope == nil || !verifiedResultTemps(p.fn, call.Fun.Type(), resultCallInit(as.Rhs[0]), as.Rhs) {
		return
	}
	var deadline ir.Node
	if scope.deadline == nil {
		deadline = typecheck.Expr(ir.NewZero(call.Pos(), call.Fun.Type().Result(0).Type))
	} else {
		deadline = captureLocal(p.fn, scope.deadline)
	}
	as.Rhs = ir.Nodes{deadline, typecheck.DefaultLit(ir.NewBool(call.Pos(), scope.deadline != nil), types.Types[types.TBOOL])}
}

// Observe only methods dispatched on the original, immutable Context.
// In particular, a user implementation may have effects even in Err.
func contextMethod(sel *ir.SelectorExpr, method string) bool {
	return sel.Op() == ir.ODOTINTER && len(sel.Init()) == 0 && sel.Sel.Name == method &&
		contextType(sel.X.Type()) && slices.Contains(sel.X.Type().AllMethods(), sel.Selection)
}

func (p *contextPlan) observer(n ir.Node, method string) *cancelScope {
	c, ok := n.(*ir.CallExpr)
	if !ok || c.Op() != ir.OCALLINTER || c.GoDefer || c.IsDDD || c.DeferAt != nil || c.RType != nil || len(c.KeepAlive) != 0 || len(c.Args) != 0 {
		return nil
	}
	sel, ok := c.Fun.(*ir.SelectorExpr)
	if !ok || !contextMethod(sel, method) {
		return nil
	}
	// The channel representation is fixed by the scheduler. No adapter
	// can change its direction or payload.
	switch method {
	case "Deadline":
		sig := sel.Selection.Type
		if sig.NumParams() != 0 || sig.NumResults() != 2 || !timestampType(sig.Result(0).Type) || sig.Result(1).Type != types.Types[types.TBOOL] {
			return nil
		}
	case "Done":
		if !c.Type().IsChan() || c.Type().ChanDir() != types.Crecv || !EmptyStruct(c.Type().Elem()) || c.Type().Elem().Sym() != nil {
			return nil
		}
	case "Err":
		if c.Type() != types.ErrorType {
			return nil
		}
	default:
		return nil
	}
	return p.parent(contextReceiver(c, sel))
}

// A non-trivial receiver is evaluated into a compiler temporary before
// dispatch. After projection the source must itself be a proven handle.
// Never discard additional statements in the call's initializer.
func contextReceiver(c *ir.CallExpr, sel *ir.SelectorExpr) ir.Node {
	switch len(c.Init()) {
	case 0:
		return sel.X
	case 1:
		as, ok := c.Init()[0].(*ir.AssignStmt)
		tmp, named := sel.X.(*ir.Name)
		if ok && named && tmp.AutoTemp() && as.X == tmp && recordDecl(as, tmp) && as.Y != nil && len(as.Y.Init()) == 0 && contextType(as.Y.Type()) {
			return as.Y
		}
	}
	return nil
}

func (s *cancelScope) outcome(pos src.XPos) ir.Node {
	if s.gate != nil {
		return signalCall(pos, "ownershipSignalCause", s.gate)
	}
	if s.source != nil {
		return signalCall(pos, "ownershipChildCause", s.source, s.when, s.local)
	}
	if s.when != nil {
		return typecheck.Call(pos, typecheck.LookupRuntime("ownershipLocalCause"), ir.Nodes{s.when, s.local}, false)
	}
	if s.local != nil {
		// Private manual cancellation is monotone. A child observes
		// its own bit or any ancestor bit, including an earlier cancel.
		var cause ir.Node = s.local
		for p := s.parent; p != nil && p.local != nil; p = p.parent {
			cause = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OOR, cause, p.local))
		}
		return cause
	}
	return ir.NewZero(pos, types.Types[types.TINT])
}

func (p *contextPlan) compare(b *ir.BinaryExpr, x, y ir.Node) ir.Node {
	if len(y.Init()) != 0 {
		return nil
	}
	if y.Op() == ir.ONIL {
		if slot, ok := p.lookup(x); ok {
			return typecheck.DefaultLit(ir.NewBool(b.Pos(), (b.Op() == ir.OEQ) == (slot == nil)), b.Type())
		}
		if s := p.observer(x, "Done"); s != nil {
			return typecheck.DefaultLit(ir.NewBool(b.Pos(), (b.Op() == ir.OEQ) == (s.gate == nil && s.local == nil)), b.Type())
		}
	}
	left := p.observation(x)
	if left == nil {
		return nil
	}
	right := p.observation(y)
	if right == nil {
		id, ok := p.identity(y)
		if !ok {
			return nil
		}
		right = ir.NewInt(y.Pos(), id)
	}
	return typecheck.DefaultLit(typecheck.Expr(ir.NewBinaryExpr(b.Pos(), b.Op(), left, right)), b.Type())
}

func (p *contextPlan) controller(n ir.Node) *cancelScope {
	c, ok := n.(*ir.CallExpr)
	if !ok || c.Op() != ir.OCALLFUNC || !frameOperation(c) || len(c.Fun.Init()) != 0 || len(c.Args) > 1 {
		return nil
	}
	x, _ := c.Fun.(*ir.Name)
	return p.controls[x]
}

func (p *contextPlan) capture(fn *ir.Func) {
	local := usesContext(fn)
	if !local && !slices.ContainsFunc(fn.ClosureVars, func(x *ir.Name) bool {
		return p.values[x.Outer] != nil || p.controls[x.Outer] != nil || p.snapshots[x.Outer] != nil
	}) {
		return
	}
	child := contextPlan{data: make(map[*ir.Name]*contextEntry), frames: p.frames, fn: fn, values: make(map[*ir.Name]*cancelScope), controls: make(map[*ir.Name]*cancelScope)}
	// A worker can both cancel and observe one signal. Capture its handle
	// once, preserving the distinct operations allowed on each source name.
	handles := make(map[*cancelScope]*cancelScope)
	captures := fn.ClosureVars
	fn.ClosureVars = nil
	for _, x := range captures {
		child.data[x] = p.data[x.Outer]
		if p.snapshots[x.Outer] != nil {
			reject(x, "cannot capture a saved cancellation error")
		}
		dst, s := child.values, p.values[x.Outer]
		if control := p.controls[x.Outer]; control != nil {
			dst, s = child.controls, control
		}
		if s == nil {
			fn.ClosureVars = append(fn.ClosureVars, x)
			continue
		}
		if t := handles[s]; t != nil {
			dst[x] = t
			continue
		}
		t := &cancelScope{deadline: s.deadline}
		handles[s] = t
		if s.gate != nil {
			t.gate = ir.NewClosureVar(x.Pos(), fn, s.gate)
		} else if s.local != nil {
			reject(x, "cannot capture a private cancellation state")
		}
		dst[x] = t
	}
	ir.WithFunc(fn, func() {
		child.bind(typecheck.Target)
		if base.Errors() == 0 {
			child.rewrite()
		}
	})
}

// A saved Err or Cause observes the signal once. Re-reading the gate at a later
// comparison would incorrectly expose a cancellation after this point.
func (p *contextPlan) snapshot(as *ir.AssignStmt) ir.Node {
	x := recordLocal(p.fn, as)
	if x == nil || !as.Def || x.Defn != as || x.Type() != types.ErrorType || !recordDecl(as, x) || ir.Reassigned(x) {
		return nil
	}
	value := p.observation(as.Y)
	if value == nil {
		return nil
	}
	if p.snapshots == nil {
		p.snapshots = make(map[*ir.Name]*ir.Name)
	}
	stmt := ir.NewAssignStmt(as.Pos(), nil, value)
	p.snapshots[x] = bindOwnerSlot(p.fn, stmt, types.Types[types.TINT])
	return typecheck.Stmt(stmt)
}

func (p *contextPlan) rewrite() {
	var dead discardedLocals
	var at contextSite
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if site, ok := p.sites[n]; ok {
			prev := at
			at = site
			defer func() { at = prev }()
		}
		switch v := n.(type) {
		case *ir.AssignListStmt:
			p.readDeadline(v)
			p.readValue(v, &dead)
		case *ir.TypeAssertExpr:
			if r := p.assertedValue(v); r != nil {
				return r
			}
		case *ir.AssignStmt:
			if stmt := p.snapshot(v); stmt != nil {
				return stmt
			}
		case *ir.BinaryExpr:
			if (v.Op() == ir.OEQ || v.Op() == ir.ONE) && len(v.Init()) == 0 {
				if r := p.compare(v, v.X, v.Y); r != nil {
					return r
				}
				if r := p.compare(v, v.Y, v.X); r != nil {
					return r
				}
			}
		case *ir.UnaryExpr:
			if v.Op() == ir.ORECV {
				if s := p.observer(v.X, "Done"); s != nil {
					switch {
					case s.gate != nil:
						v.X = s.gate
					case s.when != nil && (s.deadline != nil || s.source != nil):
						v.X = p.signal(v, s)
					}
				}
			}
		case *ir.GoDeferStmt:
			if s := p.controller(v.Call); s != nil {
				outcome := p.outcome(v.Call.(*ir.CallExpr).Args, contextCanceled)
				if len(v.Init()) != 0 || v.DeferAt != nil {
					reject(v, "cancellation requires direct registration")
					return v
				}
				if v.Op() == ir.OGO {
					if s.gate == nil || !frameMain(p.fn) {
						reject(v, "concurrent cancellation requires a shared signal")
						return v
					}
					pos := v.Pos()
					task := ir.NewClosureFunc(pos, pos, ir.OGO, types.NewSignature(nil, nil, nil), p.fn, typecheck.Target, 0)
					task.DeclareParams(true)
					task.Endlineno = pos
					ir.WithFunc(task, func() {
						ch := ir.NewClosureVar(pos, task, s.gate)
						task.Body = ir.Nodes{cancelSignal(pos, ch, outcome)}
					})
					v.Call = typecheck.Call(pos, task.OClosure, nil, false)
					return v
				}
				// No observer of a private state survives this frame.
				if s.local != nil {
					return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
				}
				v.Call = cancelSignal(v.Pos(), s.gate, outcome)
				return v
			}
		case *ir.CallExpr:
			if s := p.controller(v); s != nil {
				outcome := p.outcome(v.Args, contextCanceled)
				if s.when != nil {
					return p.cancel(v.Pos(), s, at, outcome)
				}
				if s.local != nil {
					return typecheck.Stmt(ir.NewAssignStmt(v.Pos(), s.local, ir.NewInt(v.Pos(), outcome)))
				}
				return cancelSignal(v.Pos(), s.gate, outcome)
			}
		case *ir.Name:
			if p.values[v] != nil || p.controls[v] != nil || p.snapshots[v] != nil || v.Class == ir.PFUNC && contextOperation(v.Func) != "" {
				reject(v, "context requires a checked root, direct cancellation, Deadline assignment, Done receive or Err/Cause comparison")
			}
		case *ir.ClosureExpr:
			p.capture(v.Func)
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, n := range p.fn.Body {
		p.fn.Body[i] = edit(n)
	}
	dead.remove(p.fn)
	p.fn.Dcl = slices.DeleteFunc(p.fn.Dcl, func(v *ir.Name) bool { return p.values[v] != nil || p.controls[v] != nil || p.snapshots[v] != nil })
}
