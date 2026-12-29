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

// Keep the checked ABI private. Only the standard sync package can
// declare these operations. Each borrows and modifies one 32-bit word.
func installMutexOperation(fn *ir.Func, e *effects) {
	name := ""
	switch fn.Sym().Name {
	case "lock":
		name = "ownershipMutexLock"
	case "unlock":
		name = "ownershipMutexUnlock"
	case "rwlock":
		name = "ownershipRWMutexLock"
	case "rlock":
		name = "ownershipRWMutexRLock"
	case "rwunlock":
		name = "ownershipRWMutexUnlock"
	case "runlock":
		name = "ownershipRWMutexRUnlock"
	default:
		reject(fn, "unknown mutex operation")
		return
	}
	op := typecheck.LookupRuntime(name)
	sig := fn.Type()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || fn.Pragma != ir.Noescape ||
		sig.Recv() != nil || sig.HasShape() || !types.Identical(sig, op.Type()) {
		reject(fn, "invalid mutex operation")
		return
	}
	var args ir.Nodes
	for _, param := range sig.Params() {
		p, ok := param.Nname.(*ir.Name)
		if !ok || p == nil || ir.IsBlank(p) || p.Curfn != fn {
			reject(fn, "expected mutex operation parameter")
			return
		}
		if p.Type().IsPtr() {
			e.pass(p, nil)
		}
		args.Append(p)
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		call := typecheck.Call(fn.Pos(), op, args, false)
		fn.Body = ir.Nodes{call}
		if sig.NumResults() != 0 {
			fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), fn.Body))}
		}
	})
}

// A shared mutex must have one stable address. No copy, pointer alias
// or indirect call may outlive the checked critical section.
func mutexType(t *types.Type) bool {
	if t == nil || !t.IsStruct() || t.Sym() == nil {
		return false
	}
	s := t.Sym()
	return s.Pkg.Path == "sync" && (s.Name == "Mutex" || s.Name == "RWMutex") ||
		s.Pkg.Path == "sync/atomic" && s.Name == "pointerLock"
}

func mutexCall(n ir.Node) (*ir.Name, string) {
	target, method := mutexTarget(n)
	if target.field != nil && !localSyncReceiver(target.root) {
		return nil, ""
	}
	return target.root, method
}

// Static records are split after deferred releases are resolved.
// A borrowed receiver retains its real storage through both audits.
// Keep the selected field to distinguish locks on the same receiver.
func mutexTarget(n ir.Node) (receiverField, string) {
	call, ok := n.(*ir.CallExpr)
	if !ok || len(call.Args) != 1 || len(call.Init()) != 0 || call.DeferAt != nil || call.RType != nil || call.IsDDD {
		return receiverField{}, ""
	}
	x, sel := directSyncCall(call)
	if sel == nil {
		return receiverField{}, ""
	}
	receiver := call.Args[0].(*ir.AddrExpr).X
	target := receiverField{root: x}
	if x != nil {
		if !syncCell(x) {
			return receiverField{}, ""
		}
	} else {
		field, ok := receiver.(*ir.SelectorExpr)
		if !ok || len(field.Init()) != 0 || field.Prealloc != nil || field.Selection == nil {
			return receiverField{}, ""
		}
		root, ok := field.X.(*ir.Name)
		if !ok {
			return receiverField{}, ""
		}
		if localSyncReceiver(root) {
			if !directReceiverField(field, root) {
				return receiverField{}, ""
			}
		} else if field.Op() != ir.ODOT || root.Class != ir.PEXTERN || !root.Type().IsStruct() || !slices.Contains(root.Type().Fields(), field.Selection) {
			return receiverField{}, ""
		}
		target = receiverField{root, field.Selection}
	}
	t := receiver.Type()
	if !mutexType(t) || sel.Selection == nil ||
		sel.Sel == nil || sel.Sel.IsBlank() || sel.Selection.Sym != sel.Sel ||
		sel.Prealloc != nil || sel.X == nil || sel.X.Op() != ir.OTYPE || len(sel.X.Init()) != 0 {
		return receiverField{}, ""
	}
	// A selector alone cannot establish the lock mode. Check the selected
	// method and receiver against the declaration that will be called.
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil || name.Sym().Pkg != t.Sym().Pkg || name.Sym().Linkname != "" {
		return receiverField{}, ""
	}
	sig := name.Func.Type()
	r := sig.Recv()
	if r == nil || !r.Type.IsPtr() || !types.Identical(r.Type.Elem(), t) ||
		!types.Identical(sel.X.Type(), r.Type) || !types.Identical(call.Args[0].Type(), r.Type) ||
		sig.NumParams() != 0 || name.Sym() != ir.MethodSymSuffix(r.Type, sel.Sel, "") {
		return receiverField{}, ""
	}
	return target, sel.Sel.Name
}

// The scheduler can hand a worker back to g0 at a channel operation.
// Every path under a lock must reach its matching release. Only ordered
// mutex calls may block, without returning control to the scheduler.
// Check every occurrence of a protected global, including in helpers.
type mutexAudit struct {
	fn       *ir.Func
	startup  bool
	helpers  map[*ir.Func]ir.OwnershipLockHelper
	required map[*ir.Func]ir.OwnershipLockHelper
	work     int64      // largest nested iteration count, including helper calls
	fixed    bool       // check established guards and lock ranks
	rebound  ir.NameSet // newly shared cells in the parent after worker lifting
	bad      ir.Node
	reason   string
	uses     map[*ir.Name]int
	stores   map[*ir.IndexExpr]*ir.OwnershipSequence
	indices  map[*ir.Name]ir.OwnershipCellIndex
	keys     indexIntervals // immutable range keys in enclosing loops
	writes   func() *ir.ReassignOracle
	trips    int64      // product of enclosing iteration limits
	inputs   ir.NameSet // immutable captures before worker lifting
	guards   map[*ir.Name][]ir.OwnershipGuard
	calls    map[*ir.CallExpr]bool
	order    []lockEdge
	ranks    map[*ir.Name]int
}

// The audit sees all accesses only for a private value. A lock in
// one package cannot establish a discipline for its importers.
func guardableValue(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg &&
		!types.IsExported(x.Sym().Name) && packageValue(x)
}

// Before assigning a guard, a private zero-initialized array may also
// qualify as an immutable lookup table. Count every use, even those in
// functions visited before the first critical section. Only a successful
// package audit can choose mutable storage and exclude table lookups.
func (a *mutexAudit) candidate(x *ir.Name) bool {
	return guardableValue(x) || !a.fixed && x.Defn == nil && x.Embed == nil &&
		packageStorage(x) && privateTable(x) && sharedField(x.Type())
}

func newMutexAudit(guards map[*ir.Name][]ir.OwnershipGuard) *mutexAudit {
	a := &mutexAudit{
		uses:   make(map[*ir.Name]int),
		calls:  make(map[*ir.CallExpr]bool),
		guards: guards,
		fixed:  guards != nil,
	}
	if !a.fixed {
		a.guards = make(map[*ir.Name][]ir.OwnershipGuard)
	}
	return a
}

func (a *mutexAudit) fail(n ir.Node, reason string) {
	if a.bad == nil {
		a.bad, a.reason = n, reason
	}
}

func (tasks *taskChecks) auditMutexes(pkg *ir.Package) {
	a := newMutexAudit(pkg.OwnershipGuards)
	a.ranks = pkg.OwnershipLockRanks
	a.indices = pkg.OwnershipCellIndices
	a.helpers = pkg.OwnershipLockHelpers
	if !a.fixed {
		a.helpers = lockHelpers(pkg)
		a.required = make(map[*ir.Func]ir.OwnershipLockHelper)
		for _, main := range pkg.Funcs {
			if frameMain(main) {
				a.inputs = tasks.workerInputs(main)
				break
			}
		}
	}
	if a.fixed {
		// Initially only worker accesses refer to the shared cell.
		// After bindShare the parent can cover more bytes than any
		// worker, for example by replacing a whole record. Check
		// those regions against all existing guards and freeze them
		// for the final pre-walk verification.
		for _, s := range pkg.OwnershipShares {
			a.rebound.Add(s.Cell)
		}
	}
	for _, fn := range pkg.Funcs {
		// Initializers run before any launch. Still audit lock pairing.
		a.startup = slices.Contains(pkg.Inits, fn)
		a.inspect(fn)
	}
	if !a.valid() {
		reject(a.bad, a.reason)
		return
	}
	if !a.fixed {
		ranks, bad := lockRanks(a.order)
		if bad != nil {
			reject(bad, "cannot establish an acyclic acquisition order for nested mutexes")
			return
		}
		pkg.OwnershipLockRanks = ranks
		pkg.OwnershipLockHelpers = a.required
		for x := range a.guards {
			if privateTable(x) {
				pkg.OwnershipSharedStorage.Add(x)
			}
		}
		pkg.OwnershipGuards = a.guards
	}
}

// Recheck every access against the original lock identity. This includes
// hidden operands and code introduced after the package audit.
func verifyMutexes(fn *ir.Func, guards map[*ir.Name][]ir.OwnershipGuard, ranks map[*ir.Name]int) bool {
	a := newMutexAudit(guards)
	a.fixed = true
	a.ranks = ranks
	if typecheck.Target != nil {
		a.indices = typecheck.Target.OwnershipCellIndices
		a.helpers = typecheck.Target.OwnershipLockHelpers
	}
	a.inspect(fn)
	return a.valid()
}

// Each recognized section accounts for its own uses. The full walk
// sees every use, including those outside the section and in helpers.
func (a *mutexAudit) valid() bool {
	for x, n := range a.uses {
		if n != 0 && (mutexType(x.Type()) || a.guards[x] != nil) {
			a.fail(x, "mutex or protected variable used outside its critical section")
		}
	}
	return a.bad == nil
}

func (a *mutexAudit) inspect(fn *ir.Func) {
	a.fn = fn
	if saved, ok := a.helpers[fn]; a.fixed && ok {
		if actual := lockHelper(fn, a.helpers); actual.Lock != saved.Lock || actual.Trips > saved.Trips {
			a.fail(fn, "cannot verify critical section helper after lowering")
			return
		}
	}
	a.writes = nil
	a.checkSequenceWrites(fn)
	a.list(fn.Body)
	if frameMain(fn) {
		a.initialStores(fn)
	}
	if a.fixed && frameMain(fn) {
		a.transfers(fn, typecheck.Target.OwnershipShares)
	}
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		switch v := n.(type) {
		case *ir.Name:
			if v.Op() != ir.ONAME {
				return false
			}
			if a.guards[v] != nil && !a.candidate(v) {
				a.fail(v, "protected variable no longer has private storage")
				return false
			}
			if mutexType(v.Type()) || !a.startup && a.candidate(v) {
				if decl, ok := parent.(*ir.Decl); ok && decl.X == v {
					return false
				}
				if as, ok := parent.(*ir.AssignStmt); ok && as.X == v && as.Y == nil && v.Class == ir.PAUTO && mutexType(v.Type()) {
					return false
				}
				a.uses[v]++
			}
			return false
		case *ir.CallExpr:
			var target *ir.Func
			if sel, ok := v.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR {
				if sel.Selection == nil {
					a.fail(v, "missing method selection")
					return false
				}
				if name := ir.MethodExprName(sel); name != nil {
					target = name.Func
				}
			} else {
				target = directTarget(v)
			}
			if target != nil && target.Sym().Pkg != nil && target.Sym().Pkg.Path == "sync" && !a.calls[v] {
				a.fail(v, "mutex operation outside a balanced critical section")
			}
		case *ir.BlockStmt:
			a.list(v.List)
		case *ir.ForStmt:
			a.list(v.Body)
		case *ir.RangeStmt:
			a.list(v.Body)
		case *ir.IfStmt:
			if x, op := mutexCall(v.Cond); op == "TryLock" || op == "TryRLock" {
				a.section(x, v.Cond, v.Body, op == "TryRLock")
			} else {
				a.list(v.Body)
			}
			a.list(v.Else)
		case *ir.CaseClause:
			a.list(v.Body)
		case *ir.CommClause:
			a.list(v.Body)
		}
		return ir.DoChildrenWithHidden(n, func(c ir.Node) bool { return visit(c, n) })
	}
	for _, n := range fn.Body {
		visit(n, nil)
	}
	if len(a.stores) != 0 {
		a.fail(fn, "unguarded shared sequence store")
	}
}

// Before the first call, branch or launch in a single-entry main,
// a plain store to private storage cannot overlap another access.
// Count just the destination, never the operands. Repeat the proof on
// lowered IR so that no moved store can cross a publication point.
func (a *mutexAudit) initialStores(fn *ir.Func) {
	var checked bool
	for _, stmt := range fn.Body {
		if stmt.Op() != ir.OAS && stmt.Op() != ir.ODCL {
			return
		}
		var impure func(ir.Node) bool
		impure = func(n ir.Node) bool {
			switch n.Op() {
			case ir.ODCL, ir.ONAME, ir.OLITERAL, ir.ONIL:
			case ir.OAS:
				if n != stmt {
					return true
				}
			default:
				return true
			}
			return ir.DoChildrenWithHidden(n, impure)
		}
		if impure(stmt) {
			return
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Y == nil || as.Def {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || !scalar(x.Type()) || !guardableValue(x) {
			continue
		}
		if !checked {
			if !entryFrame(fn) {
				return
			}
			checked = true
		}
		a.uses[x]--
	}
}

func (a *mutexAudit) list(body ir.Nodes) {
	for i, n := range body {
		if x, op := mutexCall(n); op == "Lock" || op == "RLock" {
			a.section(x, n, body[i+1:], op == "RLock")
		}
	}
}

// Every blocking acquisition under another mutex must increase in rank.
// Include the first acquisition of a checked helper. Its body has
// its own audit, so immediate nesting captures every wait chain.
type lockEdge struct {
	outer, inner *ir.Name
	at           ir.Node
}

// Assign the same ranks regardless of the traversal order. Removing all
// sources succeeds exactly when there is no cycle. Repeated edges count
// once per acquisition site on both sides of the algorithm.
func lockRanks(edges []lockEdge) (map[*ir.Name]int, ir.Node) {
	if len(edges) == 0 {
		return nil, nil
	}
	after := make(map[*ir.Name][]*ir.Name)
	pending := make(map[*ir.Name]int)
	for _, e := range edges {
		after[e.outer] = append(after[e.outer], e.inner)
		pending[e.inner]++
	}
	ranks := make(map[*ir.Name]int)
	ready := make([]*ir.Name, 0, len(after))
	for x := range after {
		if pending[x] == 0 {
			ranks[x] = 1
			ready = append(ready, x)
		}
	}
	for i := 0; i < len(ready); i++ {
		x := ready[i]
		for _, y := range after[x] {
			ranks[y] = max(ranks[y], ranks[x]+1)
			pending[y]--
			if pending[y] == 0 {
				ready = append(ready, y)
			}
		}
	}
	for _, e := range edges {
		if pending[e.inner] != 0 && pending[e.outer] != 0 {
			return nil, e.at
		}
	}
	return ranks, nil
}

type heldMutex struct {
	name  *ir.Name
	start *ir.CallExpr // nil for an enclosing section that must remain held
	read  bool
}

func (a *mutexAudit) section(x *ir.Name, start ir.Node, body ir.Nodes, read bool) {
	call := start.(*ir.CallExpr)
	// The full walk also visits blocks checked as part of an outer section.
	if a.bad == nil && !a.calls[call] {
		a.region(heldMutex{x, call, read}, body)
	}
}

// A nested section must release in reverse order. Branches and blocks
// inherit their enclosing guard and must restore it on fallthrough.
// Only the innermost mutex may guard an access.
func (a *mutexAudit) region(held heldMutex, body ir.Nodes) bool {
	var stack []heldMutex
	for _, stmt := range body {
		x, op := mutexCall(stmt)
		switch op {
		case "Lock", "RLock":
			if held.name != nil && !a.nested(held.name, x, stmt) {
				return false
			}
			stack = append(stack, held)
			held = heldMutex{x, stmt.(*ir.CallExpr), op == "RLock"}
		case "Unlock", "RUnlock":
			if held.start == nil || x != held.name || (op == "RUnlock") != held.read {
				a.fail(stmt, "mutex unlock does not match the innermost acquisition")
				return false
			}
			if localSyncReceiver(x) {
				start, _ := mutexTarget(held.start)
				end, _ := mutexTarget(stmt)
				if start != end {
					a.fail(stmt, "mutex unlock requires the same receiver field")
					return false
				}
			} else {
				a.uses[x] -= 2
			}
			a.calls[held.start] = true
			a.calls[stmt.(*ir.CallExpr)] = true
			if len(stack) == 0 {
				return true
			}
			held = stack[len(stack)-1]
			stack = stack[:len(stack)-1]
		default:
			if !a.statement(held.name, stmt, held.read) {
				if held.name == nil {
					a.fail(stmt, "parent work before Wait must be nonblocking and reach the matching join")
				} else {
					a.fail(stmt, "critical section requires nonblocking scalar operations or fixed value copies and a matching unlock")
				}
				return false
			}
		}
	}
	if held.start != nil {
		a.fail(held.start, "missing mutex unlock")
		return false
	}
	return true
}

// Check the bytes actually read or written, including the full extent
// of any aggregate copy. Copies cannot contain pointers or lock state.
func (a *mutexAudit) place(lock *ir.Name, n ir.Node, write bool) *ir.Name {
	if n == nil || n.Type() == nil || !packageField(n.Type()) {
		return nil
	}
	if localSyncReceiver(lock) && lock.Curfn == a.fn && directReceiverField(n, lock) {
		return lock
	}
	x, ok := ir.OuterValue(n).(*ir.Name)
	if !ok || x.Type() == nil || !sharedField(x.Type()) {
		return nil
	}
	if at, ok := n.(*ir.IndexExpr); ok {
		if seq := a.stores[at]; seq != nil {
			if write && a.access(lock, whole(seq.Count)) && a.access(lock, whole(seq.Cell)) {
				delete(a.stores, at)
				if !a.fixed {
					at.SetBounded(true)
				}
				return seq.Cell
			}
			return nil
		}
	}
	// Each subscript is itself a nonblocking, fault-free computation
	// whose reads must be protected by this same lock.
	path := projectionPath{local: x, checkIndex: func(at *ir.IndexExpr) (indexInterval, bool) {
		r, ok := a.indexRange(at)
		return r, ok && a.expr(lock, at.Index)
	}}
	region := path.resolve(n)
	if region.root != x.Canonical() {
		return nil
	}
	switch {
	case x.Class == ir.PEXTERN:
		if lock == nil {
			a.fail(n, "shared access before the join requires the protecting mutex")
			return nil
		}
		if a.access(lock, region) {
			return x
		}
	case a.inputs.Has(x):
		// A read-only capture becomes a parameter. The fixed audit
		// must see the actual parameter after lifting.
		if !write {
			return x
		}
	case x.Class == ir.PAUTO || x.Class == ir.PPARAM || x.Class == ir.PPARAMOUT:
		if !x.IsClosureVar() && !x.Addrtaken() {
			return x
		}
	}
	return nil
}

// A worker inherits the original interval through immutable parameters.
// The declaration itself is rechecked in verifyCellIndices.
func (a *mutexAudit) indexRange(at *ir.IndexExpr) (indexInterval, bool) {
	size := at.X.Type().NumElem()
	// A saved selector can be widened and shifted when a slice
	// aliases part of an array. Check the origin of every snapshot
	// before using its interval in the rewritten expression.
	var facts indexIntervals
	if (len(a.indices) != 0 || len(a.keys) != 0) && ir.Any(at.Index, func(n ir.Node) bool {
		v, ok := n.(*ir.Name)
		if !ok {
			return false
		}
		if r, ok := a.keys[v]; ok {
			facts.set(v, r)
			return false
		}
		x := v.Canonical()
		saved := a.indices[x]
		key := saved.Origin
		if key == nil {
			return false
		}
		if !at.Bounded() || saved.Length <= 0 || saved.Length > size || saved.Hi >= uint64(saved.Length) ||
			x != key && (x.Class != ir.PPARAM || ir.Reassigned(x) || a.indices[key] != saved) {
			return true
		}
		facts.set(v, indexInterval{saved.Lo, saved.Hi, saved.Step})
		return false
	}) {
		return indexInterval{}, false
	}
	r := facts.interval(at.Index)
	return r, r.hi < uint64(size)
}

func (a *mutexAudit) expr(lock *ir.Name, n ir.Node) bool {
	if n == nil || len(n.Init()) != 0 || n.Type() == nil || !scalar(n.Type()) {
		return false
	}
	switch v := n.(type) {
	case *ir.Name, *ir.SelectorExpr, *ir.IndexExpr, *ir.CallExpr:
		return a.readValue(lock, n)
	case *ir.BasicLit:
		return true
	case *ir.ConvExpr:
		return (v.Op() == ir.OCONV || v.Op() == ir.OCONVNOP) &&
			v.TypeWord == nil && v.SrcRType == nil && v.ElemRType == nil && v.ElemElemRType == nil &&
			v.Type().IsInteger() && v.X.Type().IsInteger() && a.expr(lock, v.X)
	case *ir.BinaryExpr:
		if v.RType != nil {
			return false
		}
		switch v.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		default:
			if !mutexArithmetic(v.Op(), v.X, v.Y) {
				return false
			}
		}
		return a.expr(lock, v.X) && a.expr(lock, v.Y)
	case *ir.LogicalExpr:
		return a.expr(lock, v.X) && a.expr(lock, v.Y)
	case *ir.UnaryExpr:
		switch v.Op() {
		case ir.ONEG, ir.ONOT, ir.OBITNOT, ir.OPLUS:
			return a.expr(lock, v.X)
		}
	}
	return false
}

// A composite literal is safe under the guard only when computing
// each field is safe. Its keys cannot introduce any extra evaluation.
func (a *mutexAudit) value(lock *ir.Name, v ir.Node) bool {
	if scalar(v.Type()) {
		return a.expr(lock, v)
	}
	lit, ok := v.(*ir.CompLitExpr)
	if !ok {
		return a.readValue(lock, v)
	}
	if lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT || lit.Prealloc != nil || lit.RType != nil ||
		len(lit.Init()) != 0 || !packageField(lit.Type()) {
		return false
	}
	for _, entry := range lit.List {
		x, reason := literalOperand(entry)
		if reason != "" || !a.value(lock, x) {
			return false
		}
	}
	return true
}

func (a *mutexAudit) statements(lock *ir.Name, body ir.Nodes, read bool) bool {
	return a.region(heldMutex{name: lock, read: read}, body)
}

// Integer range evaluates its bound once and always terminates if
// every iteration falls through. A loop inherits the enclosing lock
// and must restore it on every backedge. Only a fresh, immutable key
// contributes a bound, and only while checking its body.
func (a *mutexAudit) integerRange(lock *ir.Name, r *ir.RangeStmt, read bool) bool {
	if r.X == nil || r.X.Type() == nil || !r.X.Type().IsInteger() || r.Value != nil || r.RType != nil || r.Prealloc != nil ||
		r.KeyTypeWord != nil || r.KeySrcRType != nil || r.ValueTypeWord != nil || r.ValueSrcRType != nil ||
		!listRangeDecls(r) || !a.expr(lock, r.X) {
		return false
	}
	// A scheduler poll can park this goroutine or return through a
	// cancellation edge. Prove that the entire nest fits the ordinary
	// iteration budget. The final audit must still reject any inserted
	// poll, including one charged to work outside this section.
	outer := a.trips
	trips := indexIntervals(nil).integerTrips(r.X)
	if trips < 0 || trips > parallelWork/max(1, outer) {
		a.fail(r, "loop under a guard requires a bounded iteration count within the scheduler budget")
		return false
	}
	if r.Key != nil {
		key, ok := r.Key.(*ir.Name)
		if !ok || key.Defn != r || !r.Def || key.Curfn != a.fn || key.Class != ir.PAUTO ||
			key.Addrtaken() || key.IsClosureVar() || !key.Type().IsInteger() {
			return false
		}
		if a.writes == nil {
			a.writes = indexOracle(a.fn)
		}
		if a.keys.recordRange(a.fn, r, a.writes()) == nil {
			return false
		}
		defer delete(a.keys, key)
	}
	a.trips = max(1, outer) * trips
	a.work = max(a.work, a.trips)
	ok := a.statements(lock, r.Body, read)
	a.trips = outer
	return ok
}

// Main runs outside helper batches (ownershipSchedule and
// ownershipTryParallel). It can create a slot or wake receivers without
// parking. Workers may need to yield for scheduler ownership first.
// Neither operation transfers a payload or waits for another goroutine.
// The ordinary channel checks still prove creation and exclusive close.
func (a *mutexAudit) channel(n ir.Node) bool {
	if !frameMain(a.fn) {
		return false
	}
	switch s := n.(type) {
	case *ir.UnaryExpr:
		return !a.fixed && s.Op() == ir.OCLOSE && len(s.Init()) == 0 && channelLocal(a.fn, s.X) != nil
	case *ir.AssignStmt:
		x := channelLocal(a.fn, s.X)
		if s.Op() != ir.OAS || x == nil || x.Defn != s || !s.Def || !recordDecl(s, x) {
			return false
		}
		if a.fixed {
			if !schedulerHandle(s.Y) || !types.Identical(s.Y.Type(), x.Type()) {
				return false
			}
			call := s.Y.(*ir.ConvExpr).X.(*ir.CallExpr)
			return bound(call.Args[2], -1) >= 0
		}
		mk, ok := s.Y.(*ir.MakeExpr)
		return ok && mk.Op() == ir.OMAKECHAN && len(mk.Init()) == 0 && (mk.Len == nil || len(mk.Len.Init()) == 0 && bound(mk.Len, -1) >= 0)
	case *ir.CallExpr:
		return a.fixed && borrowRuntimeCall(s) == "ownershipClose" && frameProbe(a.fn, s, "ownershipClose", nil)
	case *ir.BlockStmt:
		// A private make needs only the original local declaration.
		if a.fixed && len(s.List) == 1 && len(s.Init()) == 0 {
			d, ok := s.List[0].(*ir.Decl)
			return ok && d.Op() == ir.ODCL && len(d.Init()) == 0 && channelLocal(a.fn, d.X) != nil
		}
	}
	return false
}

func (a *mutexAudit) statement(lock *ir.Name, n ir.Node, read bool) bool {
	if as, ok := n.(*ir.AssignStmt); ok {
		// deadlocals may discard a snapshot whose only observable
		// result is the presence bit. Verify the entire replacement.
		if a.fixed && as.X == ir.BlankNode && as.Y != nil && as.Y.Op() == ir.OLITERAL && len(as.Y.Init()) == 0 && ir.IsZero(as.Y) {
			if len(as.Init()) == 0 {
				return true
			}
			d, ok := as.Init()[0].(*ir.Decl)
			return ok && d.Op() == ir.ODCL && d.X.Class == ir.PAUTO && d.X.Curfn == a.fn && recordDecl(as, d.X)
		}
	}

	if lock != nil && a.channel(n) {
		return true
	}
	if r, ok := n.(*ir.RangeStmt); ok {
		return a.integerRange(lock, r, read)
	}
	if len(n.Init()) != 0 {
		switch as := n.(type) {
		case *ir.AssignStmt:
			x, ok := as.X.(*ir.Name)
			if !ok || !recordDecl(as, x) {
				return false
			}
			// A declaration without an initializer zeros only its own local.
			if !as.Def {
				return as.Y == nil && x.Class == ir.PAUTO && a.place(lock, x, true) == x
			}
		case *ir.AssignListStmt:
			if _, ok := assignmentDecls(a.fn, as); !ok {
				return false
			}
		default:
			return false
		}
	}
	// A branch rejoins the same critical section only if every path
	// falls through. In particular, neither arm can release the lock.
	switch s := n.(type) {
	case *ir.CallExpr:
		return a.guardedCall(lock, s)
	case *ir.IfStmt:
		return a.expr(lock, s.Cond) && a.statements(lock, s.Body, read) && a.statements(lock, s.Else, read)
	case *ir.BlockStmt:
		return a.statements(lock, s.List, read)
	}
	assign := func(x, y ir.Node) bool {
		dst := a.place(lock, x, true)
		if dst == nil || read && dst.Class == ir.PEXTERN {
			return false
		}
		if scalar(x.Type()) {
			return a.expr(lock, y)
		}
		return y != nil && types.Identical(x.Type(), y.Type()) && a.value(lock, y)
	}
	switch s := n.(type) {
	case *ir.AssignStmt:
		if cell, write := sharedCopy(s); cell != nil {
			return lock != nil && !(write && read) && a.access(lock, whole(cell))
		}
		return assign(s.X, s.Y)
	case *ir.AssignListStmt:
		// Certify each address and operand without changing evaluation
		// order. A tuple-valued call or receive cannot pass this check.
		if s.Op() != ir.OAS2 || len(s.Lhs) != len(s.Rhs) {
			return false
		}
		for i, x := range s.Lhs {
			if !assign(x, s.Rhs[i]) {
				return false
			}
		}
		return true
	case *ir.AssignOpStmt:
		return mutexArithmetic(s.AsOp, s.X, s.Y) && assign(s.X, s.Y)
	}
	return false
}

func (a *mutexAudit) access(lock *ir.Name, region loan) bool {
	x := region.root
	if lock.Class != ir.PEXTERN || !a.candidate(x) {
		return false
	}
	if a.startup {
		return true
	}
	guards := a.guards[x]
	if !guardedRegion(guards, lock, region) {
		if a.fixed && !(a.rebound.Has(x) && frameMain(a.fn)) {
			return false
		}
		for _, g := range guards {
			if g.Lock != lock && region.overlaps(loan{lo: g.Lo, hi: g.Hi, OwnershipPattern: g.OwnershipPattern}) {
				return false
			}
		}
		a.guards[x] = append(guards, region.guard(lock))
	}
	a.uses[x]--
	return true
}

func (l loan) guard(lock *ir.Name) ir.OwnershipGuard {
	return ir.OwnershipGuard{Lock: lock, Lo: l.lo, Hi: l.hi, OwnershipPattern: l.OwnershipPattern}
}

// A later pass may narrow a dense access. A strided access must
// reproduce the original pattern, including the gaps between fields.
func guardedRegion(guards []ir.OwnershipGuard, lock *ir.Name, region loan) bool {
	want := region.guard(lock)
	for _, g := range guards {
		if g == want || g.Lock == lock && g.Stride == 0 && region.hi >= 0 && g.Lo <= region.lo && region.hi <= g.Hi {
			return true
		}
	}
	return false
}

// The expression and compound assignment forms must agree. Neither
// may introduce a fault edge that bypasses the matching unlock.
func mutexArithmetic(op ir.Op, x, y ir.Node) bool {
	return nonTrappingArithmetic(op) ||
		arithmetic(op) && x.Type().IsInteger() && !integerTrap(op, y)
}

// The receiver of an immediately deferred unlock has a fixed address.
// Recognize the pair before moving either statement.
func deferredUnlock(acquire, stmt ir.Node) (receiverField, ir.Node) {
	d, ok := stmt.(*ir.GoDeferStmt)
	if !ok || d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
		return receiverField{}, nil
	}
	x, lock := mutexTarget(acquire)
	y, unlock := mutexTarget(d.Call)
	if x.root != nil && x == y && (lock == "Lock" && unlock == "Unlock" || lock == "RLock" && unlock == "RUnlock") {
		return x, d.Call
	}
	return receiverField{}, nil
}

// Evaluate the return value once before releasing the locks in LIFO order.
// The section audit must still prove that no intervening statement can
// trap, yield to the scheduler, or bypass any of these releases.
func lowerDeferredUnlock(fn *ir.Func) {
	for i := 1; i < len(fn.Body); i++ {
		first, release := deferredUnlock(fn.Body[i-1], fn.Body[i])
		if release == nil {
			continue
		}
		releases := ir.Nodes{release}
		pending := map[receiverField]bool{first: true}
		tail := fn.Body[i+1:]
		var ret *ir.ReturnStmt
		if len(tail) > 0 {
			ret, _ = tail[len(tail)-1].(*ir.ReturnStmt)
			if ret != nil {
				if len(ret.Init()) != 0 {
					return
				}
				for _, result := range ret.Results {
					if result.Type() == nil || !packageField(result.Type()) {
						return
					}
				}
				tail = tail[:len(tail)-1]
			}
		}
		for j, stmt := range tail {
			switch stmt.(type) {
			case *ir.AssignStmt, *ir.AssignOpStmt, *ir.IfStmt, *ir.BlockStmt:
			case *ir.UnaryExpr:
				if stmt.Op() != ir.OCLOSE {
					return
				}
			case *ir.CallExpr:
				// An explicit unlock followed by reacquisition could let
				// a return or panic bypass a moved defer in the gap.
				if lock, _ := mutexTarget(stmt); lock.root == nil || pending[lock] {
					return
				}
			case *ir.GoDeferStmt:
				if j == 0 {
					return
				}
				lock, call := deferredUnlock(tail[j-1], stmt)
				if call == nil {
					return
				}
				pending[lock] = true
				releases = append(releases, call)
			default:
				return
			}
		}
		body := fn.Body[:i]
		for _, stmt := range tail {
			if stmt.Op() != ir.ODEFER {
				body = append(body, stmt)
			}
		}
		// Snapshot every result before releasing any lock. The audit
		// checks each generated assignment under the original guard.
		if ret != nil {
			for i, v := range ret.Results {
				tmp := typecheck.TempAt(v.Pos(), fn, v.Type())
				body = append(body, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v)))
				ret.Results[i] = tmp
			}
		}
		for _, call := range slices.Backward(releases) {
			body = append(body, call)
		}
		if ret != nil {
			body = append(body, ret)
		}
		fn.Body = body
		return
	}
}
