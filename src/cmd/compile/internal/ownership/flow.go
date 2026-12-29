// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A flowPoint groups accesses that cannot be separated by a lifetime end.
// In particular, operands of a parallel assignment stay together. A path
// ending in a return or panic has no ordinary successor. Retained uses
// (e.g. deferred pointers) are excluded by the borrow eligibility check.
type flowPoint struct {
	pred []*flowPoint
	succ *flowPoint // first successor for borrow checks, others in flowGraph.branches
	uses []flowAccess
	def  *ir.Name
	grow *ir.Name // append can replace and free this backing array
	seen *ir.Name
}

type flowAccess struct {
	loan
	call   *ir.CallExpr // possible read of this pointer argument
	fields []byte       // possible receiver accesses during a direct method call
	read   bool         // only the scalar value is observed, never its address
}

type callReads func(*ir.CallExpr, *ir.Name) bool

type flowGraph struct {
	walk   nodeWalk
	point  *flowPoint   // current destination of the operand walk
	getter *ir.CallExpr // outermost call in a chain of field getters

	keys         entryKeys                   // optional, for independent map entries
	arrayIndices arrayFacts                  // subscripts for pointer reborrows
	reads        callReads                   // classify calls for a joined loan
	drops        slotRetirements             // synthetic retirements during move inference
	stores       map[ir.Node]*borrowStore    // optional, for path-sensitive scalar writes
	calls        map[borrowCall]*borrowStore // potential writes through pointer arguments
	branches     map[*flowPoint][]*flowPoint // additional successors for borrow checks
	sites        map[*flowPoint]ir.Node      // optional, source statements for borrow diagnostics
	// Index only the names whose lifetimes are needed by the caller.
	uses    map[*ir.Name][]*flowPoint
	valid   bool
	forward *forwardFlow // optional, for checking lowered code
}

// A forward check needs the statement at each point and its successors.
// Keep these out of the points used only for backward liveness.
type forwardFlow struct {
	joins        int                       // number of points with more than one predecessor, for sizing state tables
	operand      func(ir.Node, *flowPoint) // observe each occurrence, including shared names
	entries      map[ir.Node]*flowPoint    // before a selected lexical statement, outside its initializers and backedges
	events       map[ir.Node]*flowPoint    // selected operations, including select communications
	rangeInputs  map[*flowPoint]*flowPoint // range step to its one-time header evaluation
	headers      map[*flowPoint]ir.Node    // loop entries before the condition or range step
	presence     *presenceFlow             // optional, for nullable operands
	values       *valueFlow                // optional, for facts at operand evaluation points
	atomic       map[ir.Node]bool          // independently verified, indivisible statement sequences
	stmt         map[*flowPoint]ir.Node
	next         map[*flowPoint][]*flowPoint
	guards       map[*flowPoint]flowGuard // stable branch decisions for lifetime checks
	predicate    map[*flowPoint]ir.Node   // actual operand controlling the outgoing edges
	initializers map[*flowPoint][]flowInit
}

// The forward auditors all use the same graph builder. Register the
// names of interest in uses before building the body.
func newForwardGraph() *flowGraph {
	return &flowGraph{
		valid: true,
		uses:  make(map[*ir.Name][]*flowPoint),
		forward: &forwardFlow{
			stmt: make(map[*flowPoint]ir.Node),
			next: make(map[*flowPoint][]*flowPoint),
		},
	}
}

type flowInit struct {
	body     ir.Nodes
	optional bool
}

// An initializer can return through an unwind guard before its enclosing
// statement takes effect. Model it as control flow, including its drops.
// A nested operand may be skipped (for example on the right of &&).
// Preserve a bypass edge so it cannot establish an obligation on all
// paths. Collecting operands together still conservatively keeps loans
// live to the end of the statement.
func (g *flowGraph) evaluation(p *flowPoint) *flowPoint {
	if g.forward == nil {
		return p
	}
	lists := g.forward.initializers[p]
	if a := g.forward.presence; a != nil {
		// A boolean used as an argument or nested value rejoins
		// before the statement. The result conveys no fact to
		// sibling operands. Only its own right side is conditional.
		for _, cond := range a.nested[p] {
			p = g.condition(new(flowPoint), cond, p, p)
		}
	}
	for i := len(lists) - 1; i >= 0; i-- {
		before := g.list(lists[i].body, p, flowTargets{})
		if lists[i].optional && before != p {
			gate := new(flowPoint)
			g.edge(gate, p)
			g.edge(gate, before)
			before = gate
		}
		p = before
	}
	return p
}

func (g *flowGraph) edge(from, to *flowPoint) {
	if to != nil {
		to.pred = append(to.pred, from)
		if f := g.forward; f != nil {
			if len(to.pred) == 2 {
				f.joins++
			}
			f.next[from] = append(f.next[from], to)
		} else if g.branches != nil {
			// Most statements have just one successor.
			if from.succ == nil {
				from.succ = to
			} else {
				g.branches[from] = append(g.branches[from], to)
			}
		}
	}
}

func (g *flowGraph) access(p *flowPoint, use flowAccess) {
	x := use.root
	if points, tracked := g.uses[x]; tracked && x != p.def {
		// Keep all accesses but visit the point only once per name.
		if len(points) == 0 || points[len(points)-1] != p {
			g.uses[x] = append(points, p)
		}
		p.uses = append(p.uses, use)
	}
}

func (p *flowPoint) accessedPlace(x *ir.Name, parent ir.Node) loan {
	l := whole(x)
	// Record the base separately so the traversal still visits every
	// operation in a nonconstant index, including reads through aliases.
	if idx, ok := parent.(*ir.IndexExpr); ok && idx.X == x && idx.Op() == ir.OINDEX && idx.RType == nil && view(x.Type()) {
		return l.indexed(idx.Index, idx.Type().Size())
	}
	if !pointerSlice(x.Type()) {
		return l
	}
	// Growing the pointer array preserves its objects.
	// Visit the appended expression separately because
	// its evaluation may borrow one of those objects.
	switch v := parent.(type) {
	case *ir.AssignStmt:
		if x == p.grow && v.X == x {
			l.hi = 0
		}
	case *ir.CallExpr:
		if borrowRuntimeCall(v) == "ownershipReplacePointer" && len(v.Args) == 4 && v.Args[0] == x {
			return pointerElementLoan(x, v.Args[1])
		}
		if v.Op() == ir.OAPPEND && len(v.Args) > 0 && v.Args[0] == x {
			l.hi = 0
		}
	case *ir.IndexExpr:
		if v.X == x && v.Op() == ir.OINDEX {
			l = pointerElementLoan(x, v.Index)
		}
	case *ir.UnaryExpr:
		if v.Op() == ir.OLEN || v.Op() == ir.OCAP {
			l.hi = 0
		}
	}

	return l
}

// Length cannot access a borrowed payload. A lookup in an identity
// map only copies a value and cannot retain its key. A lookup in a
// map of pointers can expose the payload and must remain visible.
func (p *flowPoint) accessesTable(table *ir.Name) bool {
	return entryKeys(nil).conflict(p, table, nil, false)
}

func (g *flowGraph) record(p *flowPoint, n ir.Node) {
	if n == nil {
		return
	}
	// A graph records many statements. Keep one visitor and change
	// only the destination when beginning the next operand.
	if g.walk.visit == nil {
		g.walk.visit = g.recordNode
	}
	g.point = p
	g.walk.visit(n)
	g.point = nil
}

// Every assignment input and return value runs before the statement completes.
// In particular the first result of a multiple-result call carries
// the call in its initializer. Only the immediate operand qualifies:
// a short-circuit expression can skip its own descendants.
func eagerInput(stmt, operand ir.Node) bool {
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		return as.Y == operand
	case *ir.AssignListStmt:
		return slices.Contains(as.Rhs, operand)
	case *ir.ReturnStmt:
		return slices.Contains(as.Results, operand)
	}
	return false
}

func (g *flowGraph) recordNode(n ir.Node) bool {
	p := g.point
	parent, grand := g.walk.parent, g.walk.grand
	if f := g.forward; f != nil {
		if parent != nil && slices.Contains(parent.Init(), n) {
			return false
		}
		if f.operand != nil {
			f.operand(n, p)
		}
		if f.events != nil {
			if prior, tracked := f.events[n]; tracked {
				if prior != nil {
					g.valid = false
				}
				f.events[n] = p
			}
		}
		if f.presence != nil && f.presence.record(n, p) {
			return false
		}
		if f.values != nil {
			f.values.record(n, p, f.stmt[p])
		}
		if init := n.Init(); len(init) != 0 {
			if f.initializers == nil {
				f.initializers = make(map[*flowPoint][]flowInit)
			}
			optional := n != f.stmt[p] && (parent != f.stmt[p] || !eagerInput(parent, n))
			f.initializers[p] = append(f.initializers[p], flowInit{init, optional})
		}
	}
	if x, ok := n.(*ir.Name); ok {
		if _, tracked := g.uses[x]; tracked {
			use := flowAccess{loan: p.accessedPlace(x, parent), fields: receiverAccess(x, parent), read: scalarRead(parent, grand)}
			if g.getter != nil && fieldGetter(parent) != nil {
				if l := fieldResultLoan(g.getter, nil); l.root == x {
					use.loan = l
				}
			}
			if parent != nil && parent.Op() == ir.OLEN && x.Type().IsMap() {
				use.read = true
			}
			if idx, ok := parent.(*ir.IndexExpr); ok && g.forward != nil && idx.Op() == ir.OINDEXMAP && idx.X == x && identityMap(x.Type()) {
				use.read = mapLookup(idx, grand)
			}
			if g.forward == nil {
				use.call = immediateCall(x, parent)
				if use.call != nil && g.calls != nil {
					g.bindCall(use.call, x, p)
				}
			} else if g.reads != nil {
				// A length, capacity or nil test needs this generation
				// of the header, but touches no element of its storage.
				// Keep it visible to the lifetime check.
				if parent != nil && (parent.Op() == ir.OLEN || parent.Op() == ir.OCAP || nilOperand(parent) == x) && view(x.Type()) {
					use.hi = use.lo
					use.read = true
				}
				if call := immediateCall(x, parent); call != nil {
					use.read = g.reads(call, x)
				}
			}
			if idx, ok := parent.(*ir.IndexExpr); ok && g.keys != nil && idx.Op() == ir.OINDEXMAP && idx.X == x && mapLookup(idx, grand) {
				g.keyedAccess(p, use, idx.Index, false)
			} else {
				g.access(p, use)
			}
		}
		return false
	}
	// Forming each intermediate address does not read the enclosing
	// object. Record only the final subobject, but still visit every
	// operand, including dictionary arguments.
	if g.getter == nil && fieldGetter(n) != nil {
		g.getter = n.(*ir.CallExpr)
		stop := g.walk.children(n)
		g.getter = nil
		return stop
	}
	// A fixed projection contains exactly one name and no
	// hidden effects. Unknown indices require the full operand walk.
	if l := fixedPlace(n); l.root != nil {
		g.access(p, flowAccess{loan: l, read: scalarRead(n, parent)})
		return false
	}
	// Fold only the base of a computed array access. The
	// subscript may read or call through a different loan.
	if g.forward == nil && (n.Op() == ir.OINDEX || n.Op() == ir.ODOT) {
		if l, idx := g.arrayIndices.element(n); idx != nil && l.hi >= 0 {
			g.access(p, flowAccess{loan: l, read: scalarRead(n, parent)})
			return g.walk.subscript(idx, parent)
		}
	}
	return g.walk.children(n)
}

// A lookup reads a copy. Check the enclosing assignment as well as
// the frontend mark so a rewritten store cannot masquerade as a read.
func mapLookup(idx *ir.IndexExpr, parent ir.Node) bool {
	if idx.Assigned {
		return false
	}
	switch n := parent.(type) {
	case *ir.AssignStmt:
		return n.X != idx
	case *ir.AssignOpStmt:
		return n.X != idx
	case *ir.AssignListStmt:
		return !slices.Contains(n.Lhs, ir.Node(idx))
	}
	return true
}

// A scalar load cannot extend the lifetime of an alias. Classify
// unknown contexts as exclusive, including addresses and assignment
// targets. A call can only copy the scalar, even if its result escapes.
func scalarRead(place, context ir.Node) bool {
	if place == nil || !scalarProjection(place) {
		return false
	}
	switch n := context.(type) {
	case *ir.BinaryExpr, *ir.LogicalExpr, *ir.ConvExpr, *ir.CallExpr, *ir.ReturnStmt:
		return true
	case *ir.UnaryExpr:
		return n.X == place && (n.Op() == ir.ONEG || n.Op() == ir.ONOT || n.Op() == ir.OBITNOT || n.Op() == ir.OPLUS)
	case *ir.SendStmt:
		return n.Value == place
	case *ir.AssignListStmt:
		return n.Op() == ir.OAS2 && slices.Contains(n.Rhs, place) && !slices.Contains(n.Lhs, place)
	case *ir.AssignStmt:
		return n.Y == place && n.X != place
	case *ir.AssignOpStmt:
		return n.Y == place && n.X != place
	}
	return false
}

func scalarProjection(n ir.Node) bool {
	switch n.Op() {
	case ir.ODEREF, ir.ODOT, ir.ODOTPTR, ir.OINDEX:
		return scalar(n.Type())
	}
	return false
}

// Only a pointer-free local can supply a stack region. OuterValue
// stops at a dereference or slice index, both of which designate
// separate storage. The selection pass also checks lexical containment.
func stackPlaceRoot(n ir.Node) *ir.Name {
	x, ok := ir.OuterValue(n).(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() || x.Type().HasShape() || !packageField(x.Type()) {
		return nil
	}
	return x
}

// Resolve field and constant array or slice projections to one root
// and a byte interval. Refuse pointer chasing, dynamic offsets and nodes
// with additional operands. The checker independently recomputes the
// interval while proving the root live at the borrow.
func fixedPlace(n ir.Node) loan {
	if n.Op() != ir.ODOT && n.Op() != ir.ODOTPTR && n.Op() != ir.OINDEX || !packageField(n.Type()) {
		return loan{}
	}
	return projectionRange(n, stackPlaceRoot(n))
}

// A supplied local is a value capture or a fixed stack slot. For a
// reborrow, only the ordinary pointer and view roots are valid.
func projectionRange(n ir.Node, local *ir.Name) loan {
	return projectedRange(n, local, nil)
}

// A stack address may have one variable subscript. Resolve the suffix
// relative to element zero and save the enclosing array separately.
// All other callers require fixed projections throughout.
type arrayStep struct {
	index *ir.IndexExpr
	array loan
}

func projectedRange(n ir.Node, local *ir.Name, step *arrayStep) loan {
	return projectionPath{local: local, step: step}.resolve(n)
}

// A pointer base must be a name. Only the field-result analysis can
// substitute a direct call, after checking its source independently.
type projectionPath struct {
	local     *ir.Name
	step      *arrayStep
	fromCall  func(*ir.CallExpr) loan
	fromSlice func(*ir.IndexExpr) loan
	// The caller proves both effects and bounds for a dynamic
	// selector. Only then use its interval to project the access.
	checkIndex func(*ir.IndexExpr) (indexInterval, bool)
}

func (path projectionPath) deref(base ir.Node) loan {
	switch x := base.(type) {
	case *ir.Name:
		return path.resolve(x)
	case *ir.CallExpr:
		if path.fromCall != nil {
			return path.fromCall(x)
		}
	}
	return loan{}
}

func (path projectionPath) resolve(n ir.Node) loan {
	if len(n.Init()) != 0 {
		return loan{}
	}
	switch x := n.(type) {
	case *ir.Name:
		if x == path.local || !x.IsClosureVar() && (pointer(x.Type()) || recordReceiver(x.Type())) {
			return whole(x)
		}
	case *ir.StarExpr:
		if x.Op() == ir.ODEREF {
			return path.deref(x.X)
		}
	case *ir.SelectorExpr:
		if x.Prealloc != nil {
			break
		}
		var l loan
		switch x.Op() {
		case ir.ODOT:
			l = path.resolve(x.X)
		case ir.ODOTPTR:
			l = path.deref(x.X)
		}
		if l.root != nil {
			return l.field(x)
		}
	case *ir.IndexExpr:
		if x.Op() != ir.OINDEX || x.RType != nil || len(x.Index.Init()) != 0 {
			break
		}
		if x.X.Type().IsSlice() && path.fromSlice != nil {
			return path.fromSlice(x)
		}
		if step := path.step; step != nil && x.Index.Op() != ir.OLITERAL && x.X.Type().IsArray() {
			array := projectionRange(x.X, path.local)
			if array.root != nil && array.hi-array.lo == x.X.Type().Size() {
				step.index, step.array = x, array
				return array.elements(0, 1, x.Type().Size())
			}
			break
		}
		if x.Index.Op() != ir.OLITERAL {
			if path.checkIndex == nil || !x.X.Type().IsArray() || x.X.Type().NumElem() == 0 {
				break
			}
			if l := path.resolve(x.X); l.root != nil {
				if r, ok := path.checkIndex(x); ok && r.hi < uint64(x.X.Type().NumElem()) {
					return r.access(l, x)
				}
			}
			break
		}
		i := bound(x.Index, -1)
		if p, ok := x.X.(*ir.Name); ok && view(p.Type()) && !p.IsClosureVar() && i >= 0 {
			return whole(p).elements(i, i+1, x.Type().Size())
		}
		if x.X.Type().IsArray() && i >= 0 && i < x.X.Type().NumElem() {
			if l := path.resolve(x.X); l.root != nil {
				return interval(uint64(i), uint64(i)).access(l, x)
			}
		}
	}
	return loan{}
}

func (a flowAccess) intersects(b loan) bool {
	return a.loan.overlapsFields(b, a.root, a.fields)
}

// In a single indexed replacement the index and RHS are
// evaluated before the old object can be invalidated.
// An element loan may end in either operand. An alias
// needed after the store must cross the exclusive write.
// The forward audit sees the actual lowered operations.
func (g *flowGraph) elementStore(as *ir.AssignStmt, store, next *flowPoint) *flowPoint {
	idx, ok := as.X.(*ir.IndexExpr)
	if !ok || as.Def || len(as.Init()) != 0 || idx.Op() != ir.OINDEX || idx.RType != nil || len(idx.Init()) != 0 {
		return nil
	}
	s, ok := idx.X.(*ir.Name)
	if !ok || !pointerSlice(s.Type()) {
		return nil
	}
	eval := new(flowPoint)
	g.record(eval, idx.Index)
	g.record(eval, as.Y)
	g.edge(eval, store)
	g.access(store, flowAccess{loan: pointerElementLoan(s, idx.Index)})
	g.edge(store, next)
	return eval
}

// A single map assignment or delete reads its operands before it
// changes the index or releases a displaced object. Keep the operands
// together. In particular another access to the map during evaluation
// still conflicts with a projection of the entry. A parallel assignment
// has several commit points and cannot use this rule.
func (g *flowGraph) mapUpdate(n ir.Node, commit, next *flowPoint) *flowPoint {
	if len(n.Init()) != 0 {
		return nil
	}
	var table, key, value, typ ir.Node
	switch v := n.(type) {
	case *ir.AssignStmt:
		idx, ok := v.X.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEXMAP || v.Def || len(idx.Init()) != 0 {
			return nil
		}
		table, key, value, typ = idx.X, idx.Index, v.Y, idx.RType
	case *ir.CallExpr:
		if v.Op() != ir.ODELETE || len(v.Args) != 2 || v.Fun != nil || len(v.KeepAlive) != 0 || v.GoDefer {
			return nil
		}
		table, key, typ = v.Args[0], v.Args[1], v.RType
	default:
		return nil
	}
	m, ok := table.(*ir.Name)
	if !ok || !m.Type().IsMap() || !pointer(m.Type().Elem()) {
		return nil
	}
	if _, tracked := g.uses[m]; !tracked {
		return nil
	}
	eval := new(flowPoint)
	g.record(eval, typ)
	g.record(eval, key)
	g.record(eval, value)
	g.edge(eval, commit)
	g.keyedAccess(commit, flowAccess{loan: whole(m)}, key, value != nil)
	g.edge(commit, next)
	return g.evaluation(eval)
}

// Build predecessors in reverse source order. The two branch targets
// describe the innermost breakable statement and loop, respectively.
type flowTargets struct {
	brk, cont *flowPoint
	named     *flowLabel
}

type flowLabel struct {
	label     *types.Sym
	brk, cont *flowPoint
	outer     *flowLabel
}

// A switch shadows break but inherits the current loop's continue.
// Only explicitly labeled statements need a separate lookup entry.
func (t flowTargets) enter(label *types.Sym, brk, cont *flowPoint) flowTargets {
	if label != nil {
		t.named = &flowLabel{label, brk, cont, t.named}
	}
	t.brk = brk
	if cont != nil {
		t.cont = cont
	}
	return t
}

func (g *flowGraph) list(body ir.Nodes, next *flowPoint, targets flowTargets) *flowPoint {
	for i := len(body) - 1; i >= 0; i-- {
		next = g.stmt(body[i], next, targets)
		if f := g.forward; f != nil && f.entries != nil {
			if _, tracked := f.entries[body[i]]; tracked {
				entry := new(flowPoint)
				g.edge(entry, next)
				f.entries[body[i]] = entry
				next = entry
			}
		}
	}
	return next
}

// condition keeps short-circuit operands on separate paths. Each
// completed operand leaves only a boolean, so an exclusive borrow can
// end before the next test. Keep unsplit operands (including calls and
// their arguments) together. Leave expressions with init lists intact
// for evaluation to account for their guards and cleanup.
func (g *flowGraph) condition(p *flowPoint, cond ir.Node, yes, no *flowPoint) *flowPoint {
	if cond != nil && len(cond.Init()) == 0 {
		switch n := cond.(type) {
		case *ir.LogicalExpr:
			right := g.condition(new(flowPoint), n.Y, yes, no)
			if n.Op() == ir.OANDAND {
				yes = right
			} else {
				no = right
			}
			return g.condition(p, n.X, yes, no)
		case *ir.UnaryExpr:
			if n.Op() == ir.ONOT {
				return g.condition(p, n.X, no, yes)
			}
		}
	}
	g.record(p, cond)
	g.edge(p, yes)
	if cond != nil && no != yes {
		g.edge(p, no)
	}
	// Record the controlling operand after splitting short circuits
	// and negations. Lifetime checks also need untracked boolean guards.
	if f := g.forward; f != nil {
		// Lowering a comparison can introduce a conversion between
		// boolean types. Keep its operands at the original evaluation
		// point and propagate the predicate through the conversion.
		for {
			v, ok := cond.(*ir.ConvExpr)
			if !ok || v.Op() != ir.OCONVNOP || !v.Type().IsBoolean() || !v.X.Type().IsBoolean() || len(v.Init()) != 0 {
				break
			}
			cond = v.X
		}
		_, cmp := cond.(*ir.BinaryExpr)
		x, _ := cond.(*ir.Name)
		_, tracked := g.uses[x]
		// A publication event can commit only on its true edge.
		_, event := f.events[cond]
		if cmp || x != nil && (tracked || f.guards != nil || f.presence != nil) || event && cond != nil && cond.Op() == ir.OCALLFUNC {
			if f.predicate == nil {
				f.predicate = make(map[*flowPoint]ir.Node)
			}
			f.predicate[p] = cond
		}
	}
	return g.evaluation(p)
}

// A standalone boolean result joins at the store or return. Keep the
// whole statement together for indirect destinations, multiple results
// and calls whose other arguments may still hold a loan.
func logicalResult(stmt ir.Node) ir.Node {
	var value ir.Node
	switch n := stmt.(type) {
	case *ir.ReturnStmt:
		if len(n.Results) == 1 {
			value = n.Results[0]
		}
	case *ir.AssignStmt:
		if x, ok := n.X.(*ir.Name); ok && x.Class == ir.PAUTO && !x.Addrtaken() && x.Type() != nil && x.Type().IsBoolean() {
			value = n.Y
		}
	}
	if logicalOperand(&value) != nil {
		return value
	}
	return nil
}

// Build bodies first. Fallthrough skips the next test, and a default
// anywhere in the source is reached only after the final test fails.
func (g *flowGraph) dispatch(p *flowPoint, n *ir.SwitchStmt, next *flowPoint, targets flowTargets) {
	g.record(p, n.Tag)
	targets = targets.enter(n.Label, next, nil)
	bodies := make([]*flowPoint, len(n.Cases))
	miss := next
	for i := len(n.Cases) - 1; i >= 0; i-- {
		body, branch := switchBody(n.Cases, i)
		exit := next
		if branch != nil {
			exit = bodies[i+1]
		}
		bodies[i] = g.list(body, exit, targets)
		if len(n.Cases[i].List) == 0 {
			miss = bodies[i]
		}
	}
	// A saved tag containing a pointer may retain its storage
	// throughout dispatch. Keep all those comparisons together.
	// Literal cases have no observable evaluation order.
	ordered := false
	for _, cc := range n.Cases {
		for _, v := range cc.List {
			ordered = ordered || v.Op() != ir.OLITERAL || len(v.Init()) != 0
		}
	}
	if !ordered || n.Tag != nil && (n.Tag.Type() == nil || n.Tag.Type().HasPointers()) {
		for i, cc := range n.Cases {
			for _, v := range cc.List {
				g.record(p, v)
			}
			if len(cc.List) != 0 {
				g.edge(p, bodies[i])
			}
		}
		g.edge(p, miss)
		return
	}
	for i := len(n.Cases) - 1; i >= 0; i-- {
		list := n.Cases[i].List
		for j := len(list) - 1; j >= 0; j-- {
			test := new(flowPoint)
			if n.Tag == nil {
				miss = g.condition(test, list[j], bodies[i], miss)
				continue
			}
			if f := g.forward; f != nil && f.values != nil && f.values.switchCase != nil {
				f.values.switchCase(test, n.Tag, list[j])
			}
			g.record(test, list[j])
			g.edge(test, bodies[i])
			g.edge(test, miss)
			miss = g.evaluation(test)
		}
	}
	g.edge(p, miss)
}

func (g *flowGraph) stmt(stmt ir.Node, next *flowPoint, targets flowTargets) *flowPoint {
	p := new(flowPoint)
	if g.forward != nil {
		g.forward.stmt[p] = stmt
		if g.forward.atomic[stmt] {
			g.edge(p, next)
			return p
		}
	}
	switch n := stmt.(type) {
	case *ir.Decl:
		// The defining assignment starts the lifetime. A declaration
		// in its initializer does not read the uninitialized slot.
		if g.forward != nil {
			return next
		}
		g.record(p, n)
		g.edge(p, next)
		return p
	case *ir.BlockStmt:
		return g.list(stmt.Init(), g.list(n.List, next, targets), targets)
	case *ir.IfStmt:
		yes := g.list(n.Body, next, targets)
		no := g.list(n.Else, next, targets)
		return g.list(stmt.Init(), g.condition(p, n.Cond, yes, no), targets)
	case *ir.ForStmt:
		// Backedges must enter before the first operand's initializers.
		head := new(flowPoint)
		if g.forward != nil && g.forward.headers != nil {
			g.forward.headers[head] = n
		}
		post := head
		if n.Post != nil {
			post = g.stmt(n.Post, head, targets)
		}
		body := g.list(n.Body, post, targets.enter(n.Label, next, post))
		g.edge(head, g.condition(p, n.Cond, body, next))
		// Only backedges exist until the initializer and preceding
		// statements are connected. Keep continues through the post.
		if f := g.forward; f != nil && f.values != nil && f.values.loops != nil {
			f.values.loops[n] = loopEdges{head, len(head.pred)}
		}
		return g.list(stmt.Init(), head, targets)
	case *ir.RangeStmt:
		if f := g.forward; f != nil && f.values != nil && f.values.rangeOwner != nil {
			if loop := g.cursorRange(f.values.rangeOwner, n); loop != nil {
				delete(f.stmt, p)
				return g.stmt(loop, next, targets)
			}
		}
		g.record(p, n.Key)
		g.record(p, n.Value)
		// The range expression is evaluated once. Its saved header
		// can read the borrowed backing array on every iteration.
		if g.forward != nil && n.Value != nil && (view(n.X.Type()) || pointerSlice(n.X.Type()) || stringList(n.X.Type())) {
			root, ok := n.X.(*ir.Name)
			if !ok {
				root = frameViewRoot(n.X)
			}
			if root != nil {
				g.record(p, root)
			}
		}
		g.edge(p, next)
		head := g.evaluation(p)
		if g.forward != nil && g.forward.headers != nil {
			g.forward.headers[head] = n
		}
		step := p
		if g.forward != nil && g.forward.values != nil {
			// Only a successful step writes the range variables. The
			// exit edge carries their previous values, including when
			// the loop executes zero times.
			step = new(flowPoint)
			delete(g.forward.stmt, p)
			g.forward.stmt[step] = n
			g.edge(p, step)
		}
		g.edge(step, g.list(n.Body, head, targets.enter(n.Label, next, head)))
		// The range expression runs only once, before the first test.
		init := new(flowPoint)
		g.record(init, n.X)
		// A saved range header is an implicit view. Its loan extends
		// along edges that reach another step, including continue,
		// but ends before an unconditional break or return.
		if g.forward != nil && g.forward.rangeInputs != nil && len(init.uses) != 0 &&
			(n.X.Type().IsString() || stringList(n.X.Type())) {
			g.forward.rangeInputs[head] = init
			for _, use := range init.uses {
				g.access(head, use)
			}
		}
		g.edge(init, head)
		p = init
	case *ir.SwitchStmt:
		g.dispatch(p, n, next, targets)
	case *ir.SelectStmt:
		targets = targets.enter(n.Label, next, nil)
		for _, cc := range n.Cases {
			g.record(p, cc.Comm)
			g.edge(p, g.list(cc.Body, next, targets))
		}
	case *ir.BranchStmt:
		if n.Label != nil {
			l := targets.named
			for l != nil && l.label != n.Label {
				l = l.outer
			}
			if l == nil || n.Op() == ir.OCONTINUE && l.cont == nil {
				g.valid = false
				return p
			}
			targets.brk, targets.cont = l.brk, l.cont
		}
		switch n.Op() {
		case ir.OBREAK:
			g.edge(p, targets.brk)
		case ir.OCONTINUE:
			g.edge(p, targets.cont)
		default:
			g.valid = false
		}
	default:
		if eval := g.mapUpdate(stmt, p, next); eval != nil {
			return eval
		}
		if as, ok := stmt.(*ir.AssignStmt); ok {
			// Retiring a promoted slot invalidates any borrow that is
			// still live here. It does not read the value and must not
			// itself turn the last source-level move into a borrow.
			if x := g.drops.slot(as); x != nil {
				if _, tracked := g.uses[x]; tracked {
					p.uses = append(p.uses, flowAccess{loan: whole(x)})
				}
				g.edge(p, next)
				return p
			}
			if g.forward == nil {
				if eval := g.elementStore(as, p, next); eval != nil {
					return eval
				}
			}
			if as.Def {
				p.def, _ = as.X.(*ir.Name)
			} else if as.Y != nil && as.Y.Op() == ir.OAPPEND {
				p.grow, _ = as.X.(*ir.Name)
			}
		}
		if value := logicalResult(n); value != nil {
			if as, ok := n.(*ir.AssignStmt); ok {
				g.record(p, as.X)
				g.edge(p, next)
			}
			entry := g.condition(new(flowPoint), value, p, p)
			return g.list(n.Init(), entry, targets)
		}
		// Includes the declaration and all expression initializers.
		if g.stores != nil {
			if store := g.stores[n]; store != nil {
				if store.point != nil {
					g.valid = false
				}
				store.point = p
			}
		}
		g.record(p, n)
		if g.sites != nil && len(p.uses) > 0 {
			g.sites[p] = stmt
		}
		if n.Op() != ir.ORETURN && n.Op() != ir.OPANIC {
			g.edge(p, next)
		}
		return g.evaluation(p)
	}
	return g.list(stmt.Init(), g.evaluation(p), targets)
}

// liveOut visits points with a path to a use of x before its next
// definition. Compute each name once. The mark in each point avoids a
// per-name allocation and terminates the walk on backedges.
func (g *flowGraph) liveOut(x *ir.Name, visit func(*flowPoint)) {
	var work []*flowPoint
	for _, p := range g.uses[x] {
		work = append(work, p.pred...)
	}
	walkLive(x, work, func(p *flowPoint) bool {
		visit(p)
		return true
	})
}

// liveTransfer finds a move with a path to another use of the same
// generation. Start before each use so the move itself is legal, but a
// second trip through it without an intervening acquisition is not.
// Zero declarations and tuple bindings need an explicit boundary since
// they do not set flowPoint.def.
func (g *flowGraph) liveTransfer(x *ir.Name, acquisition ir.Node, moves map[ir.Node]*ir.Name) ir.Node {
	// An audited move assignment consumes its source and initializes
	// its destination at the same point. Its verified operands never
	// read the old destination, even on a partially initialized path.
	// A plain assignment or a self-append cannot supply this proof.
	starts := func(stmt ir.Node) bool {
		if stmt == acquisition {
			return true
		}
		as, ok := stmt.(*ir.AssignStmt)
		return ok && as.X == x && moves[stmt] != nil && moves[stmt] != x
	}
	var conflict ir.Node
	g.liveGeneration(x, starts, func(stmt ir.Node) bool {
		if moves[stmt] == x {
			conflict = stmt
		}
		return conflict == nil
	})
	return conflict
}

// liveGeneration stops at every acquisition of a new value. A binding
// can itself appear in the use list (for example a tuple or range key).
// It neither reads the old value nor extends a later use past the binding.
func (g *flowGraph) liveGeneration(x *ir.Name, starts, follow func(ir.Node) bool) {
	var work []*flowPoint
	for _, p := range g.uses[x] {
		if !starts(g.forward.stmt[p]) {
			work = append(work, p.pred...)
		}
	}
	walkLive(x, work, func(p *flowPoint) bool {
		stmt := g.forward.stmt[p]
		return follow(stmt) && !starts(stmt)
	})
}

// walkLive consumes a work list, visiting each point and its predecessors
// up to a definition or a caller-supplied boundary. Include the use itself
// for live-in queries, and only its predecessors for live-out queries.
func walkLive(x *ir.Name, work []*flowPoint, follow func(*flowPoint) bool) {
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if p.seen == x {
			continue
		}
		p.seen = x
		if follow(p) && p.def != x {
			work = append(work, p.pred...)
		}
	}
}

// A view of the initial stack buffer remains valid even when a later append allocates.
// A view of a dynamically allocated buffer must end before the next
// append, which may resize or release that buffer.
func (g *flowGraph) invalidatesView(view, root *ir.Name) bool {
	var binding *flowPoint
	var grows bool
	g.liveOut(view, func(p *flowPoint) {
		if p.def == view {
			binding = p
		}
		if p.grow == root {
			grows = true
		}
	})
	if !grows {
		return false
	}
	if binding == nil {
		return true
	}
	// A factory result, including a clone, starts with owned storage.
	// Its first append can already revoke a loan of that storage.
	if def, ok := root.Defn.(*ir.AssignStmt); ok && def.Y != nil {
		if def.Y.Op() == ir.OCALLFUNC {
			return true
		}
		if m, ok := def.Y.(*ir.MakeExpr); ok && ownedMake(m) {
			return true
		}
	}
	// Look backwards for an earlier append, stopping at the source's
	// definition. Revisit the binding itself on a loop backedge.
	seen := make(map[*flowPoint]bool)
	work := append([]*flowPoint(nil), binding.pred...)
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] || p.def == root {
			continue
		}
		if p.grow == root {
			return true
		}
		seen[p] = true
		work = append(work, p.pred...)
	}
	return false
}

// directWrites visits names assigned by n itself. It does not follow
// pointers, descend into operands or count writes to fields and elements.
func directWrites(n ir.Node, visit func(*ir.Name)) {
	target := func(x ir.Node) {
		if name, ok := x.(*ir.Name); ok {
			visit(name)
		}
	}
	switch v := n.(type) {
	case *ir.AssignStmt:
		target(v.X)
	case *ir.AssignListStmt:
		for _, x := range v.Lhs {
			target(x)
		}
	case *ir.AssignOpStmt:
		target(v.X)
	case *ir.RangeStmt:
		target(v.Key)
		target(v.Value)
	}
}

// binds reports whether this point introduces a fresh local. A tuple
// commits all its new names together, after evaluating the operands.
// A reused destination in a short declaration keeps its old binding.
func (f *forwardFlow) binds(p *flowPoint, x *ir.Name) bool {
	if p.def == x {
		return true
	}
	as, ok := f.stmt[p].(*ir.AssignListStmt)
	return ok && as.Def && x.Defn == as && slices.Contains(as.Lhs, ir.Node(x))
}

// boundViews checks initialization separately from the lifetime of the
// backing storage. On every path to a read, the binding must have run
// since the latest acquisition of each owner. An acquisition in a loop
// reuses a name but starts a new generation. A parallel transfer
// likewise ends the generation in every destination slot.
//
// Walk backwards from all reads of one view together. Stop at the exact
// declaration, including a tuple assignment whose destinations share a
// flow point. Such a destination is recorded as an access at that point.
func (g *flowGraph) boundViews(entry *flowPoint, roots map[*ir.Name]*ir.Name, containers map[*ir.Name][]*ir.Name) bool {
	var at writePositions
	var work []*flowPoint
	seen := make(map[*flowPoint]int)
	id := 0
	check := func(x *ir.Name, init *flowPoint, uses []*flowPoint, backing []*ir.Name) bool {
		id++
		bound := func(p *flowPoint) bool {
			return p == init || x != nil && x.Defn != nil && g.forward.stmt[p] == x.Defn
		}
		work = append(work, uses...)
		for len(work) != 0 {
			p := work[len(work)-1]
			work = work[:len(work)-1]
			if seen[p] == id || bound(p) {
				continue
			}
			seen[p] = id
			if p == entry || p.def != nil && slices.Contains(backing, p.def) {
				return false
			}
			if as, ok := g.forward.stmt[p].(*ir.AssignListStmt); ok {
				for _, lhs := range as.Lhs {
					if dst, ok := lhs.(*ir.Name); ok && slices.Contains(backing, dst) {
						return false
					}
				}
			}
			// Many views may span the same straight-line code. Skip to
			// the most recent write to the view or one of its owners.
			if len(p.pred) == 1 && !bound(p.pred[0]) {
				if at == nil {
					at = g.forward.writePositions(entry, func(name *ir.Name) bool {
						_, tracked := g.uses[name]
						return tracked
					})
				}
				if before := at.before(p, x, backing...); before != p {
					work = append(work, before)
					continue
				}
			}
			work = append(work, p.pred...)
		}
		return true
	}
	for x, uses := range g.uses {
		root, backing := roots[x], containers[x]
		if root == x || root == nil && len(backing) == 0 {
			continue
		}
		if root != nil {
			backing = []*ir.Name{root}
		}
		if !check(x, nil, uses, backing) {
			return false
		}
	}
	for step, init := range g.forward.rangeInputs {
		var backing []*ir.Name
		for _, use := range init.uses {
			if root := roots[use.root]; root != nil {
				backing = append(backing, root)
			} else {
				backing = append(backing, containers[use.root]...)
			}
		}
		if len(backing) != 0 && !check(nil, init, []*flowPoint{step}, backing) {
			return false
		}
	}
	return true
}

// Detect changes to tracked headers, including a parallel transfer.
// Once a result has been saved for transfer, its slot is immutable.
// Select communications share the dispatch point in the forward graph,
// so check every possible receive destination there.
func overwritesHeader(stmt ir.Node, roots map[*ir.Name]*ir.Name, result *ir.Name) bool {
	changed := false
	check := func(x *ir.Name) {
		if x == result || roots[x] != nil && x.Defn != stmt {
			changed = true
		}
	}
	if sel, ok := stmt.(*ir.SelectStmt); ok {
		for _, c := range sel.Cases {
			directWrites(c.Comm, check)
		}
	} else {
		directWrites(stmt, check)
	}
	return changed
}

// checkFlowStates explores every reachable combination of a point and
// a finite incoming state. Each successor starts with the same independent
// copy of the outgoing state. A failed transition rejects the whole proof.
//
// A join may have several legal states (for example two origins of a
// borrowed view). Keep them distinct. For cleanup obligations that must
// agree at every join, use verifyObligations instead.
func checkFlowStates[S comparable](f *forwardFlow, entry *flowPoint, initial S, step func(*flowPoint, S) (S, bool)) bool {
	type path struct {
		at    *flowPoint
		state S
	}
	type item struct {
		path
		facts pathFacts
	}
	seen := make(pathTable[path], f.joins+1)
	work := []item{{path: path{entry, initial}}}
	for len(work) != 0 {
		in := work[len(work)-1]
		work = work[:len(work)-1]
		p := in.at
		if p == nil {
			continue
		}
		// Every reachable cycle passes through entry or a join.
		// Memoizing single-predecessor points between them would
		// retain a copy of each state for every ordinary statement.
		if p == entry || len(p.pred) != 1 {
			var changed bool
			in.facts, changed = seen.merge(in.path, in.facts)
			if !changed {
				continue
			}
		}
		out, ok := step(p, in.state)
		if !ok {
			return false
		}
		for _, next := range f.next[p] {
			if facts, ok := in.facts.edge(f, p, next); ok {
				work = append(work, item{path{next, out}, facts})
			}
		}
	}
	return true
}

// Each reachable point has one incoming set of cleanup obligations. A
// join, including a backedge, must agree exactly. No outstanding obligation
// may reach a return, panic or fallthrough. The zero value denotes empty.
func verifyObligations[S comparable](f *forwardFlow, entry *flowPoint, unfinished string, visit func(*flowPoint, *S) string) string {
	return verifyObligationsFunc(f, entry, unfinished, func(x, y S) bool { return x == y }, visit)
}

func verifyObligationsFunc[S any](f *forwardFlow, entry *flowPoint, unfinished string, equal func(S, S) bool, visit func(*flowPoint, *S) string) string {
	var zero S
	in := map[*flowPoint]S{entry: zero}
	work := []*flowPoint{entry}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		s := in[p]
		if problem := visit(p, &s); problem != "" {
			return problem
		}
		if len(f.next[p]) == 0 && !equal(s, zero) {
			return unfinished
		}
		for _, next := range f.next[p] {
			if old, seen := in[next]; seen {
				if !equal(old, s) {
					return "inconsistent obligations at join"
				}
				continue
			}
			in[next] = s
			work = append(work, next)
		}
	}
	return ""
}
