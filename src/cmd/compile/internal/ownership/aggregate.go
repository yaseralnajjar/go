// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"iter"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Each direct field and constant array index has its own move path.
// A nil field denotes an array element. No table is sized by the source
// array length: only projections that occur in the IR need storage.
type recordKey struct {
	field *types.Field
	index int64
}

// A nonescaping record whose identity is never observed can be split
// into locals. A child record has its own field table even for recursive
// source types. The regular move, borrow and cleanup passes check leaves.
type localRecord struct {
	choice   *recordChoice // unresolved link at a branch join
	parent   *localRecord
	birth    *ir.BlockStmt
	fields   map[recordKey]*ir.Name
	children map[recordKey]*localRecord
}

func newRecord(parent *localRecord, birth *ir.BlockStmt) *localRecord {
	return &localRecord{
		parent:   parent,
		birth:    birth,
		fields:   make(map[recordKey]*ir.Name),
		children: make(map[recordKey]*localRecord),
	}
}

func recordType(t *types.Type) bool {
	if t == nil || !(t.IsStruct() || t.IsArray()) || !t.HasPointers() || t.IsShape() || !validOwnedBytes(t.Size()) {
		return false
	}
	// Leave arrays of other reference types to their own checkers.
	for t.IsArray() {
		t = t.Elem()
	}
	// A pointer shape can stand for unrelated pointer types. Split
	// only aggregates with explicit field types and scalar shape leaves.
	if t.IsShape() {
		return false
	}
	if t.HasShape() {
		if t.IsStruct() {
			for _, f := range t.Fields() {
				if !recordShape(f.Type) {
					return false
				}
			}
		} else if !recordShape(t) {
			return false
		}
	}
	return t.IsStruct() || t.IsPtr() || t == types.ErrorType || templateParameter(t) || t.Kind() == types.TFUNC
}

func recordShape(t *types.Type) bool {
	// Follow at most one pointer. A defined pointer type can point
	// to itself, and deeper records are checked when projected.
	for t.IsArray() && !t.IsShape() {
		t = t.Elem()
	}
	if t.IsPtr() && !t.IsShape() {
		t = t.Elem()
	}
	return !t.IsShape() || scalar(t)
}

// A generic new(R[T]) carries the runtime type in a dictionary.
// Splitting the record removes the allocation, so only the shape is
// needed. Discard the load only for a pure, in-bounds lookup through
// this function's hidden dictionary parameter.
func recordDescriptor(fn *ir.Func, t ir.Node, elem *types.Type) bool {
	if t.Op() == ir.OTYPE {
		return true
	}
	d, ok := t.(*ir.DynamicType)
	if !ok || d.ITab != nil || !elem.HasShape() || d.Type() != elem || ir.Any(d, func(n ir.Node) bool { return len(n.Init()) != 0 }) {
		return false
	}
	conv, ok := d.RType.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVNOP {
		return false
	}
	idx, ok := conv.X.(*ir.IndexExpr)
	if !ok || !ir.IsSmallIntConst(idx.Index) || fn == nil {
		return false
	}
	return (&checker{fn: fn}).dictionaryBase(idx, ir.Int64Val(idx.Index)) != nil
}

func recordAllocation(fn *ir.Func, x ir.Node) bool {
	if x == nil || len(x.Init()) != 0 || x.Type() == nil || !x.Type().IsPtr() || !recordType(x.Type().Elem()) {
		return false
	}
	switch x.Op() {
	case ir.ONEW:
		return recordDescriptor(fn, x.(*ir.UnaryExpr).X, x.Type().Elem())
	case ir.OPTRLIT:
		_, ok := x.(*ir.AddrExpr).X.(*ir.CompLitExpr)
		return ok
	}
	return false
}

type localRecords map[*ir.Name]*localRecord

// Materialize implicit zero values at the record's birth. The slot
// must dominate every store, including conditional first writes. A
// pointer reservation registers cleanup without granting read access.
func (r *localRecord) zeroField(fn *ir.Func, key recordKey, t *types.Type, promoted promotedSlices) *ir.Name {
	if x := r.fields[key]; x != nil {
		return x
	}
	pos := r.birth.Pos()
	zero := ir.NewAssignStmt(pos, nil, nil)
	if scalar(t) {
		// A scalar field is a mutable source variable. Its assignments
		// and guards must participate in the same flow proofs as those
		// of the sibling slice header.
		zero.Y = ir.NewZero(pos, t)
		promoted.bind(fn, zero, t)
	} else if t.IsString() {
		zero.X = typecheck.TempAt(pos, fn, t)
	} else if fixedSlice(t) {
		x := emptySliceSlot(fn, zero, t)
		promoted[x] = recordFieldSlice
	} else {
		if !pointer(t) {
			zero.Y = ir.NewNilExpr(pos, t)
		}
		promoted.bind(fn, zero, t)
	}
	x := zero.X.(*ir.Name)
	r.fields[key] = x
	r.birth.List.Append(typecheck.Stmt(zero))
	return x
}

func (records localRecords) receiver(x ir.Node) *localRecord {
	return recordProjection{roots: records}.receiver(x)
}

func (v recordProjection) receiver(x ir.Node) *localRecord {
	if len(x.Init()) != 0 {
		return nil
	}
	if star, ok := x.(*ir.StarExpr); ok && star.Op() == ir.ODEREF {
		x = star.X
		if len(x.Init()) != 0 {
			return nil
		}
	}
	if n, ok := x.(*ir.Name); ok {
		return v.link(recordPlace{root: n})
	}
	if p, key := v.parent(x); p != nil {
		// An inline aggregate is born with its parent. A pointer
		// edge instead requires an explicit, dominating allocation.
		// A present nil entry marks a moved path. Never recreate it
		// on demand, even for a read of an omitted scalar field.
		if _, known := p.children[key]; !known && recordType(x.Type()) {
			p.children[key] = newRecord(p, p.birth)
		}
		return v.link(recordPlace{parent: p, key: key})
	}
	return nil
}

func (records localRecords) parent(x ir.Node) (*localRecord, recordKey) {
	return recordProjection{roots: records}.parent(x)
}

func (v recordProjection) parent(x ir.Node) (*localRecord, recordKey) {
	base, key := recordStep(x)
	if base == nil {
		return nil, recordKey{}
	}
	return v.receiver(base), key
}

// recordStep recognizes one pure projection. The key identifies a
// distinct field or array element even before slots are assigned.
func recordStep(x ir.Node) (ir.Node, recordKey) {
	if len(x.Init()) == 0 {
		switch n := x.(type) {
		case *ir.SelectorExpr:
			if (n.Op() == ir.ODOT || n.Op() == ir.ODOTPTR) && n.Selection != nil && n.Prealloc == nil {
				return n.X, recordKey{field: n.Selection}
			}
		case *ir.IndexExpr:
			if n.Op() == ir.OINDEX && n.X.Type().IsArray() && n.RType == nil && n.Index.Op() == ir.OLITERAL && len(n.Index.Init()) == 0 {
				if i := bound(n.Index, -1); i >= 0 && i < n.X.Type().NumElem() {
					return n.X, recordKey{index: i}
				}
			}
		}
	}
	return nil, recordKey{}
}

func recordLocal(fn *ir.Func, as *ir.AssignStmt) *ir.Name {
	x, ok := as.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
		return nil
	}
	return x
}

func recordDecl(as ir.Stmt, x *ir.Name) bool {
	if len(as.Init()) != 1 {
		return false
	}
	d, ok := as.Init()[0].(*ir.Decl)
	return ok && d.X == x && len(d.Init()) == 0
}

// Split only the requested roots, preserving any record whose address
// must remain stable across calls. The zero value admits all roots.
type recordSelection struct {
	only, keep ir.NameSet
}

func (sel recordSelection) allows(x *ir.Name) bool {
	return (sel.only == nil || sel.only.Has(x)) && !sel.keep.Has(x)
}

func (sel recordSelection) definition(fn *ir.Func, as *ir.AssignStmt) *ir.Name {
	x := recordLocal(fn, as)
	if x == nil || !sel.allows(x) {
		return nil
	}
	if as.Def && x.Defn == as && recordAllocation(fn, as.Y) {
		return x
	}
	if !recordType(x.Type()) || !recordDecl(as, x) {
		return nil
	}
	if as.Y == nil || as.Def && x.Defn == as && recordLiteralValue(as.Y) {
		return x
	}
	return nil
}

// leaves visits only materialized fields. A nil child is a detached
// path, and a recursive source type may have an arbitrarily deep tree.
func (r *localRecord) leaves(yield func(*ir.Name) bool) {
	if r == nil {
		return
	}
	work := []*localRecord{r}
	for len(work) != 0 {
		n := work[len(work)-1]
		work = work[:len(work)-1]
		for _, x := range n.fields {
			if !yield(x) {
				return
			}
		}
		for _, child := range n.children {
			if child != nil {
				work = append(work, child)
			}
		}
	}
}

// A value assignment copies the inline fields in Go. Reusing a slot at
// the destination is valid only when an outstanding address cannot tell
// the two locations apart. Check both the moved and displaced records.
func (r *localRecord) addressed() bool {
	for x := range r.leaves {
		if x.Addrtaken() {
			return true
		}
	}
	return false
}

func recordLiteralValue(v ir.Node) bool {
	return v != nil && (v.Op() == ir.OSTRUCTLIT || v.Op() == ir.OARRAYLIT) && recordType(v.Type())
}

// A recordPlace is either a local or one direct edge in the record
// tree. It remains valid across changes to siblings of that edge.
type recordPlace struct {
	root   *ir.Name
	parent *localRecord
	key    recordKey
}

func (records localRecords) place(x ir.Node) recordPlace {
	return recordProjection{roots: records}.place(x)
}

func (v recordProjection) place(x ir.Node) recordPlace {
	if n, ok := x.(*ir.Name); ok {
		return recordPlace{root: n}
	}
	p, key := v.parent(x)
	return recordPlace{parent: p, key: key}
}

func (records localRecords) get(p recordPlace) *localRecord {
	if p.parent != nil {
		return p.parent.children[p.key]
	}
	return records[p.root]
}

func (records localRecords) put(p recordPlace, child *localRecord) {
	if child != nil {
		child.parent = p.parent
	}
	if p.parent != nil {
		p.parent.children[p.key] = child
	} else {
		records[p.root] = child
	}
}

func recordOperand(t *types.Type) bool {
	return recordType(t) || t != nil && t.IsPtr() && recordType(t.Elem())
}

// Read only direct places. In particular, copying *p into a value is
// not a move of p. Omitted inline fields have their parent's lifetime.
func (records localRecords) source(x ir.Node) (recordPlace, *localRecord) {
	if x == nil || len(x.Init()) != 0 || !recordOperand(x.Type()) {
		return recordPlace{}, nil
	}
	p := records.place(x)
	if !x.Type().IsPtr() && p.parent != nil {
		return p, records.receiver(x)
	}
	return p, records.get(p)
}

// move reattaches a complete subtree without copying its leaves. The
// existing local slots keep their loan identities and cleanup obligations.
// Only unconditional assignments in the same block may change the tree.
func (records localRecords) move(fn *ir.Func, as *ir.AssignStmt, body *ir.Nodes, plan *ownerSlotPlan) bool {
	from, child := records.source(as.Y)
	if child == nil || !types.Identical(as.X.Type(), as.Y.Type()) {
		return false
	}
	to := records.place(as.X)
	switch {
	case to.root != nil:
		dst := recordLocal(fn, as)
		if dst == nil {
			return false
		}
		if as.Def {
			if dst.Defn != as || !recordDecl(as, dst) {
				return false
			}
		} else if _, known := records[dst]; !known || len(as.Init()) != 0 {
			return false
		}
	case to.parent != nil:
		if as.Def || len(as.Init()) != 0 {
			return false
		}
		for p := to.parent; p != nil; p = p.parent {
			if p == child {
				reject(as, "cannot move a record into itself")
				return true
			}
		}
	default:
		return false
	}
	old := records.get(to)
	if old == child {
		return true
	}
	if !as.Y.Type().IsPtr() && (child.addressed() || old.addressed()) {
		reject(as, "cannot relocate an addressed record field")
		return true
	}
	// Detach the source first. It may be a descendant of old.
	records.put(from, nil)
	old.retire(fn, body, plan, as)
	records.put(to, child)
	return true
}

// Retire only the leaves still attached to the displaced subtree. A
// child moved into its parent's place has already been detached. Walk
// the sparse graph iteratively, then emit releases in reverse declaration
// order, independent of map traversal and field selection order.
func (r *localRecord) retire(fn *ir.Func, body *ir.Nodes, plan *ownerSlotPlan, at ir.Node) {
	if r == nil {
		return
	}
	var slots map[*ir.Name]bool
	for p := range r.leaves {
		switch {
		case pointer(p.Type()), view(p.Type()), templateParameter(p.Type()):
			// A stored pointer can carry either a loan or an owner. Leave
			// that distinction to the ordinary checker after dispatch has
			// resolved the concrete slot. Value receivers have no drop.
			if p.Type().IsInterface() {
				t := make(receiverOrigins).lookup(p)
				if t == nil {
					reject(at, "cannot determine stored interface receiver")
					return
				}
				if !t.IsPtr() {
					continue
				}
			}
			if slots == nil {
				slots = make(map[*ir.Name]bool)
			}
			slots[p] = true
		case !copyValue(p.Type()) && p.Type() != types.ErrorType:
			reject(at, "cannot determine record leaf storage")
			return
		}
	}
	if len(slots) == 0 {
		return
	}
	for _, p := range slices.Backward(fn.Dcl) {
		if slots[p] {
			plan.retire(body, p, at)
			delete(slots, p)
			if len(slots) == 0 {
				return
			}
		}
	}
	reject(at, "missing local record storage")
}

// Preserve the source append policy when promoting a field to a local.
// A local stack buffer can change the capacity visible to the program.
type promotedSlices map[*ir.Name]sliceOrigin

type sliceOrigin uint8

const (
	localSlice sliceOrigin = iota
	recordFieldSlice
	// The initial backing array belongs to the enclosing message.
	packetFieldSlice
)

func (s promotedSlices) bind(fn *ir.Func, as *ir.AssignStmt, t *types.Type) *ir.Name {
	x := bindOwnerSlot(fn, as, t)
	if t.IsSlice() {
		s[x] = recordFieldSlice
	}
	return x
}

// Initializer variables belong to the whole control statement. Give
// the record splitter the same lexical block as stmt would create
// later, so declarations dominate the condition and all exit edges.
func (sel recordSelection) recordInit(fn *ir.Func, n ir.Node) ir.Node {
	switch n.Op() {
	case ir.OIF, ir.OSWITCH, ir.OFOR:
		for _, v := range n.Init() {
			if sel.collect(fn, v, nil) != nil {
				body := append(ir.TakeInit(n), n)
				return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
			}
		}
	}
	return n
}

func (sel recordSelection) lowerLocalRecords(fn *ir.Func, promoted promotedSlices, plan *ownerSlotPlan) {
	if fn.IsClosure() && (sel.only == nil || !concreteCaller(fn)) || fn.Wrapper() || fn.Dupok() && !fn.Type().HasShape() {
		return
	}
	// Split inner scopes first. Each table describes just the records
	// declared in that scope. A move can reattach subtrees within one
	// table, never out of a conditional arm or across a loop backedge.
	// A later pass over the outer scope still sees all projections of
	// its own records, including the operands of inner initializers.
	type scope struct {
		list  *ir.Nodes
		roots localRecords
	}
	var scopes []scope
	// A jump may bypass a definition or re-enter an earlier store.
	linear := true
	ir.Visit(fn, func(n ir.Node) {
		if n.Op() == ir.OGOTO {
			linear = false
		}
		statementLists(n, func(list *ir.Nodes) {
			var roots localRecords
			for i, stmt := range *list {
				(*list)[i] = sel.recordInit(fn, stmt)
				roots = sel.collect(fn, stmt, roots)
			}
			if roots != nil {
				scopes = append(scopes, scope{list, roots})
			}
		})
	})
	for _, s := range slices.Backward(scopes) {
		sel.lowerRecordScope(fn, s.list, s.roots, promoted, plan, linear)
	}
}

// Keep a reserved but uninitialized root distinct from a name that
// belongs to another scope or must retain its identity.
func (sel recordSelection) collect(fn *ir.Func, stmt ir.Node, roots localRecords) localRecords {
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		if x := sel.definition(fn, as); x != nil {
			if roots == nil {
				roots = make(localRecords)
			}
			roots[x] = newRecord(nil, ir.NewBlockStmt(as.Pos(), nil))
		}
	case *ir.AssignListStmt:
		for x := range sel.recordDecls(fn, as) {
			if roots == nil {
				roots = make(localRecords)
			}
			roots[x] = nil
		}
	}
	return roots
}

func (sel recordSelection) lowerRecordScope(fn *ir.Func, list *ir.Nodes, roots localRecords, promoted promotedSlices, plan *ownerSlotPlan, linear bool) {
	// A pointer receiver needs one addressable record across calls.
	// Keep those roots intact and let the scalar-field checker verify
	// their initializers and method bodies instead of splitting fields.
	ir.VisitList(*list, func(n ir.Node) {
		call, ok := n.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC || len(call.Args) == 0 {
			return
		}
		for _, a := range call.Args {
			x, _ := a.(*ir.Name)
			if _, ok := roots[x]; ok && borrowedRecord(x.Type()) {
				delete(roots, x)
			}
		}
		if call.Fun.Op() != ir.OMETHEXPR && typecheck.Target.OwnershipMethodOrigins[directTarget(call)] == nil {
			return
		}
		if x, ok := call.Args[0].(*ir.Name); ok {
			delete(roots, x)
		}
	})
	if len(roots) == 0 {
		return
	}
	// A conditional or simultaneous first store needs a slot outside
	// both arms. Its zero value is a drop flag, never a readable owner.
	reserve := func(x ir.Node) {
		if x.Type() == nil || !pointer(x.Type()) {
			return
		}
		p, key := roots.parent(x)
		if p != nil {
			p.zeroField(fn, key, x.Type(), promoted)
		}
	}
	var joins recordJoins
	var edit func(ir.Node) ir.Node
	store := func(stmt ir.Node, lhs, rhs ir.Nodes) *ir.BlockStmt {
		s := roots.store(stmt, lhs, rhs)
		if s == nil {
			return nil
		}
		s.stage(fn, rhs, edit, promoted)
		joins = append(joins, s)
		return s.block
	}
	edit = func(node ir.Node) ir.Node {
		switch n := node.(type) {
		case *ir.AssignStmt:
			if !n.Def && len(n.Init()) == 0 {
				if b := store(n, ir.Nodes{n.X}, ir.Nodes{n.Y}); b != nil {
					return b
				}
				reserve(n.X)
			}
		case *ir.AssignListStmt:
			if !n.Def && len(n.Init()) == 0 && n.Op() == ir.OAS2 {
				if b := store(n, n.Lhs, n.Rhs); b != nil {
					return b
				}
				if pointerAssignment(n) {
					for _, x := range n.Lhs {
						reserve(x)
					}
				}
			}
		case *ir.Decl:
			if roots[n.X] != nil && len(n.Init()) == 0 {
				return ir.NewBlockStmt(n.Pos(), nil)
			}
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				if _, ok := roots[v.Canonical()]; ok {
					reject(n, "a local record cannot be captured")
				}
			}
		case *ir.Name:
			if r, ok := roots[n]; ok && r == nil {
				reject(n, "use of moved record")
			} else if ok {
				reject(n, "a local record requires direct field access")
			}
			return n
		case *ir.SelectorExpr, *ir.IndexExpr:
			if p, f := roots.parent(n); p != nil {
				if copyValue(n.Type()) || view(n.Type()) || n.Type() == types.ErrorType || n.Type().Kind() == types.TFUNC {
					return p.zeroField(fn, f, n.Type(), promoted)
				}
				if slot := p.fields[f]; slot != nil {
					return slot
				}
				// A pending transfer may supply this leaf. Reserving a slot
				// grants no read until the flow analysis proves it initialized.
				if len(joins) != 0 && pointer(n.Type()) {
					return p.zeroField(fn, f, n.Type(), promoted)
				}
				reject(n, "record field requires a dominating owner initialization")
				return n
			}
		}
		ir.EditChildrenWithHidden(node, edit)
		// A selector underneath & may now be a local variable. Reapply
		// the address-taken rule from ir.NewAddrExpr to the new slot.
		if addr, ok := node.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR {
			if x, ok := ir.OuterValue(addr.X).(*ir.Name); ok && x.Curfn == fn && x.Class == ir.PAUTO {
				x.SetAddrtaken(true)
			}
		}
		return node
	}
	// Keep literal elements in the surrounding block, in source order.
	// A failure in a later expression must release precisely the owners
	// already acquired by earlier elements.
	births := make(map[*ir.BlockStmt]bool)
	var body ir.Nodes
	initialize := func(r *localRecord, y ir.Node) *localRecord {
		births[r.birth] = true
		body.Append(r.birth)
		r.initialize(fn, y, &body, edit, promoted)
		return r
	}
	for _, stmt := range *list {
		if branch, ok := stmt.(*ir.IfStmt); ok && linear {
			if store := roots.initialStore(branch); store != nil {
				stmt = store
			}
		}
		if as, ok := stmt.(*ir.AssignListStmt); ok && roots.parallel(fn, as) {
			fresh := stageRecords(fn, as, initialize)
			if displaced, ok := roots.assignRecords(as, fresh); ok {
				for _, old := range displaced {
					old.retire(fn, &body, plan, as)
				}
				continue
			}
			if as.Def || fresh != nil {
				reject(as, "record assignment requires independent moves into direct local paths")
				continue
			}
		}
		if as, ok := stmt.(*ir.AssignListStmt); ok && as.Def {
			// Leave the entire unsplit group to the other assignment checks.
			for _, lhs := range as.Lhs {
				if x, ok := lhs.(*ir.Name); ok && x.Defn == as {
					delete(roots, x)
				}
			}
		}
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x := sel.definition(fn, as); roots[x] != nil {
				for _, init := range as.Init() {
					if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
						reject(init, "unsupported record initializer")
					}
				}
				initialize(roots[x], as.Y)
				continue
			}
			if roots.move(fn, as, &body, plan) {
				continue
			}
			// Publish a new subtree only after all literal operands
			// have observed the pre-assignment state.
			if !as.Def && len(as.Init()) == 0 && (recordAllocation(fn, as.Y) || recordLiteralValue(as.Y)) {
				if x := recordLocal(fn, as); x != nil {
					if old, known := roots[x]; known {
						if recordLiteralValue(as.Y) && old.addressed() {
							reject(as, "cannot replace an addressed record field")
							continue
						}
						roots[x] = initialize(newRecord(nil, ir.NewBlockStmt(as.Pos(), nil)), as.Y)
						old.retire(fn, &body, plan, as)
						continue
					}
				} else if p, key := roots.parent(as.X); p != nil {
					old := p.children[key]
					if recordLiteralValue(as.Y) && old.addressed() {
						reject(as, "cannot replace an addressed record field")
						continue
					}
					p.children[key] = initialize(newRecord(p, ir.NewBlockStmt(as.Pos(), nil)), as.Y)
					old.retire(fn, &body, plan, as)
					continue
				}
			}
			if p, key := roots.parent(as.X); p != nil && len(as.Init()) == 0 && !as.Def {
				// A new concrete receiver can occupy a distinct slot when
				// every subsequent read sees this definition. The previous
				// receiver stays live through evaluation of the new value.
				if old := p.fields[key]; linear && old != nil && !old.Addrtaken() && interfaceParameterType(old.Type()) && as.Y != nil {
					t := make(receiverOrigins).lookup(old)
					if t != nil && t.IsPtr() {
						as.Y = edit(as.Y)
						p.fields[key] = promoted.bind(fn, as, old.Type())
						body.Append(as)
						if pointer(t) {
							plan.retire(&body, old, as)
						}
						continue
					}
				}
				// Resolve reads before publishing a field. A slice self-read
				// (including append) materializes its original nil header.
				// Otherwise the first store is a declaration, so the usual
				// loan analysis can distinguish a view from a fresh owner.
				if p.fields[key] == nil && (view(as.X.Type()) || templateParameter(as.X.Type())) && as.Y != nil {
					as.Y = edit(as.Y)
					if slot := p.fields[key]; slot != nil {
						as.X = slot
					} else {
						p.fields[key] = promoted.bind(fn, as, as.X.Type())
					}
					body.Append(as)
					continue
				}
				if p.fields[key] == nil && pointer(as.X.Type()) {
					p.fields[key] = promoted.bind(fn, as, as.X.Type())
				}
				// An initialized new needs a local destination. The
				// earlier pass could not see through this projection.
				if slot := p.fields[key]; slot != nil && pointer(slot.Type()) {
					as.X = slot
					if init := initializedNew(fn, as); len(init) != 0 {
						for _, n := range init {
							body.Append(edit(n))
						}
						continue
					}
				}
			}
		}
		body.Append(edit(stmt))
		joins.lower(fn, promoted)
		joins = joins[:0]
	}
	// Declarations created on demand have the lifetime of the record.
	// Only flatten our own birth blocks, never a source lexical scope.
	*list = nil
	for _, stmt := range body {
		if b, ok := stmt.(*ir.BlockStmt); ok && births[b] {
			list.Append(b.List...)
		} else {
			list.Append(stmt)
		}
	}
	if linear {
		promoted.pruneRecordGuards(fn, list)
	}
}

// literalElement supplies the same key for speculative type selection
// and for checked moves. Count unkeyed entries from the last explicit
// index, never from the position in the literal.
func literalElement(lit *ir.CompLitExpr, elt ir.Node, next int64) (recordKey, ir.Node) {
	switch lit.Op() {
	case ir.OSTRUCTLIT:
		if f, ok := elt.(*ir.StructKeyExpr); ok {
			return recordKey{field: f.Field}, f.Value
		}
	case ir.OARRAYLIT:
		if pair, ok := elt.(*ir.KeyExpr); ok {
			if pair.Key.Op() != ir.OLITERAL || len(pair.Key.Init()) != 0 {
				return recordKey{}, nil
			}
			next, elt = bound(pair.Key, -1), pair.Value
		}
		if next >= 0 && next < lit.Type().NumElem() {
			return recordKey{index: next}, elt
		}
	}
	return recordKey{}, nil
}

// Walk explicit record fields in evaluation order. Both private moves
// and shared projections must use the same paths, including the implicit
// index following a keyed array element.
func recordElements(fn *ir.Func, v ir.Node) iter.Seq2[recordKey, ir.Node] {
	return func(yield func(recordKey, ir.Node) bool) {
		if v == nil || v.Op() == ir.ONEW {
			return
		}
		if v.Op() == ir.OPTRLIT {
			v = v.(*ir.AddrExpr).X
		}
		lit, ok := v.(*ir.CompLitExpr)
		if !ok || len(lit.Init()) != 0 || lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT {
			reject(v, "unsupported record literal")
			return
		}
		var next int64
		for _, elt := range lit.List {
			if len(elt.Init()) != 0 && newInitializer(fn, elt) == nil {
				reject(elt, "unsupported record element initializer")
				return
			}
			key, value := literalElement(lit, elt, next)
			if value == nil {
				reject(elt, "expected a field or a constant in-bounds array index")
				return
			}
			next = key.index + 1
			elt = value
			if elt.Type() == nil || len(elt.Init()) != 0 && newInitializer(fn, elt) == nil {
				reject(elt, "unsupported record element")
				return
			}
			if !yield(key, elt) {
				return
			}
		}
	}
}

// Give each initialized string its own declaration, like other
// potentially owning leaves. The ordinary string analysis distinguishes
// static headers, borrows and snapshots and follows copies through the
// same declaration, even if the enclosing record moves.
func (p *localRecord) initialize(fn *ir.Func, v ir.Node, body *ir.Nodes, edit func(ir.Node) ir.Node, promoted promotedSlices) {
	for key, elt := range recordElements(fn, v) {
		switch {
		case recordType(elt.Type()) || recordAllocation(fn, elt):
			child := newRecord(p, p.birth)
			p.children[key] = child
			child.initialize(fn, elt, body, edit, promoted)
		case elt.Type() == types.ErrorType:
			slot := p.zeroField(fn, key, elt.Type(), promoted)
			body.Append(edit(typecheck.Stmt(ir.NewAssignStmt(elt.Pos(), slot, elt))))
		case pointer(elt.Type()), view(elt.Type()), copyValue(elt.Type()), contextType(elt.Type()), templateParameter(elt.Type()), elt.Type().Kind() == types.TFUNC:
			as := ir.NewAssignStmt(elt.Pos(), nil, elt)
			t := elt.Type()
			if t.Kind() == types.TFUNC {
				// A function literal and its destination can have identical
				// signatures with distinct result tuples. Calls still refer
				// to the declared tuple until their target is proved.
				if key.field != nil {
					t = key.field.Type
				} else {
					t = v.Type()
					if t.IsPtr() {
						t = t.Elem()
					}
					t = t.Elem()
				}
			}
			p.fields[key] = promoted.bind(fn, as, t)
			// Only now does a nested new(value) have a standalone
			// destination. Evaluate it before the next field, just
			// like a declaration in the enclosing block.
			typecheck.Stmt(as)
			if init := initializedNew(fn, as); len(init) != 0 {
				for _, n := range init {
					body.Append(edit(n))
				}
			} else {
				body.Append(edit(as))
			}
		default:
			reject(elt, "unsupported record element")
		}
	}
}

// A pointer-free composite literal has no independent drop obligation.
// Check its value expressions in source order, including keyed and nested
// fields. Array keys are compile-time indices, never runtime expressions.
func (c *checker) plainLiteral(n ir.Node) bool {
	lit, ok := n.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || !plain(lit.Type()) {
		return false
	}
	c.literalElements(lit)
	return true
}

// Keys select storage slots. The expressions computing those slots' values
// still run in source order, even for a sparse or reordered literal.
func (c *checker) literalElements(lit *ir.CompLitExpr) {
	for _, v := range lit.List {
		v, reason := literalOperand(v)
		if reason != "" {
			reject(v, reason)
			continue
		}
		// A field can copy an entire array or record, including the
		// result of a call. Apply the same checks as an assignment.
		c.copyOperand(v)
	}
}

// Peel an initializer key without skipping any executable operand.
// Both ordinary value checking and the lock audit use this order.
func literalOperand(v ir.Node) (ir.Node, string) {
	switch kv := v.(type) {
	case *ir.KeyExpr:
		if len(kv.Init()) != 0 || kv.Key.Op() != ir.OLITERAL || len(kv.Key.Init()) != 0 {
			return kv, "expected a constant array index"
		}
		return kv.Value, ""
	case *ir.StructKeyExpr:
		if len(kv.Init()) != 0 {
			return kv, "unsupported field initializer"
		}
		return kv.Value, ""
	}
	return v, ""
}
