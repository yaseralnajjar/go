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
	return t.IsStruct() || t.IsPtr()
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

func recordAllocation(x ir.Node) bool {
	if x == nil || len(x.Init()) != 0 || x.Type() == nil || !x.Type().IsPtr() || !recordType(x.Type().Elem()) {
		return false
	}
	switch x.Op() {
	case ir.ONEW:
		return x.(*ir.UnaryExpr).X.Op() == ir.OTYPE
	case ir.OPTRLIT:
		_, ok := x.(*ir.AddrExpr).X.(*ir.CompLitExpr)
		return ok
	}
	return false
}

type localRecords map[*ir.Name]*localRecord

func (records localRecords) receiver(x ir.Node) *localRecord {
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
		return records[n]
	}
	if p, key := records.parent(x); p != nil {
		// An inline aggregate is born with its parent. A pointer
		// edge instead requires an explicit, dominating allocation.
		if p.children[key] == nil && recordType(x.Type()) {
			p.children[key] = newRecord(p, p.birth)
		}
		return p.children[key]
	}
	return nil
}

func (records localRecords) parent(x ir.Node) (*localRecord, recordKey) {
	if len(x.Init()) == 0 {
		switch n := x.(type) {
		case *ir.SelectorExpr:
			if (n.Op() == ir.ODOT || n.Op() == ir.ODOTPTR) && n.Selection != nil && n.Prealloc == nil {
				return records.receiver(n.X), recordKey{field: n.Selection}
			}
		case *ir.IndexExpr:
			if n.Op() == ir.OINDEX && n.X.Type().IsArray() && n.RType == nil && n.Index.Op() == ir.OLITERAL && len(n.Index.Init()) == 0 {
				if i := bound(n.Index, -1); i >= 0 && i < n.X.Type().NumElem() {
					return records.receiver(n.X), recordKey{index: i}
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

func recordDecl(as *ir.AssignStmt, x *ir.Name) bool {
	if len(as.Init()) != 1 {
		return false
	}
	d, ok := as.Init()[0].(*ir.Decl)
	return ok && d.X == x && len(d.Init()) == 0
}

func recordDefinition(fn *ir.Func, as *ir.AssignStmt) *ir.Name {
	x := recordLocal(fn, as)
	if x == nil {
		return nil
	}
	if as.Def && x.Defn == as && recordAllocation(as.Y) {
		return x
	}
	if !recordType(x.Type()) || !recordDecl(as, x) {
		return nil
	}
	if as.Y == nil || as.Def && x.Defn == as && (as.Y.Op() == ir.OSTRUCTLIT || as.Y.Op() == ir.OARRAYLIT) {
		return x
	}
	return nil
}

// move reattaches a complete subtree without copying its leaves. The
// existing local slots keep their loan identities and cleanup obligations.
// Only unconditional assignments in the function body may change the tree.
func (records localRecords) move(fn *ir.Func, as *ir.AssignStmt, body *ir.Nodes, plan *ownerSlotPlan) bool {
	if as.Y == nil || as.Y.Type() == nil || !as.Y.Type().IsPtr() || !recordType(as.Y.Type().Elem()) ||
		len(as.Y.Init()) != 0 || !types.Identical(as.X.Type(), as.Y.Type()) {
		return false
	}
	src, _ := as.Y.(*ir.Name)
	from, key := records.parent(as.Y)
	child := records[src]
	if from != nil {
		child = from.children[key]
	}
	if child == nil {
		return false
	}

	dst := recordLocal(fn, as)
	to, field := records.parent(as.X)
	switch {
	case dst != nil:
		if as.Def {
			if dst.Defn != as || !recordDecl(as, dst) {
				return false
			}
		} else if _, known := records[dst]; !known || len(as.Init()) != 0 {
			return false
		}
	case to != nil:
		if as.Def || len(as.Init()) != 0 {
			return false
		}
		for p := to; p != nil; p = p.parent {
			if p == child {
				reject(as, "cannot move a record into itself")
				return true
			}
		}
	default:
		return false
	}

	if from != nil {
		delete(from.children, key)
	} else {
		// Keep a tombstone so even hidden uses of the old name fail.
		records[src] = nil
	}
	child.parent = to
	if to != nil {
		to.children[field].retire(fn, body, plan, as)
		to.children[field] = child
	} else {
		records[dst].retire(fn, body, plan, as)
		records[dst] = child
	}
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
	work := []*localRecord{r}
	for len(work) > 0 {
		last := len(work) - 1
		n := work[last]
		work = work[:last]
		for _, p := range n.fields {
			switch {
			case pointer(p.Type()), view(p.Type()):
				if slots == nil {
					slots = make(map[*ir.Name]bool)
				}
				slots[p] = true
			case !scalar(p.Type()):
				reject(at, "cannot determine record leaf storage")
				return
			}
		}
		for _, child := range n.children {
			work = append(work, child)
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
type promotedSlices map[*ir.Name]bool

func (s promotedSlices) bind(fn *ir.Func, as *ir.AssignStmt, t *types.Type) *ir.Name {
	x := bindOwnerSlot(fn, as, t)
	if t.IsSlice() {
		s[x] = true
	}
	return x
}

// Initializer variables belong to the whole control statement. Give
// the record splitter the same lexical block as stmt would create
// later, so declarations dominate the condition and all exit edges.
func recordInit(fn *ir.Func, n ir.Node) ir.Node {
	switch n.Op() {
	case ir.OIF, ir.OSWITCH, ir.OFOR:
		for _, v := range n.Init() {
			if as, ok := v.(*ir.AssignStmt); ok && recordDefinition(fn, as) != nil {
				body := append(ir.TakeInit(n), n)
				return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
			}
		}
	}
	return n
}

func lowerLocalRecords(fn *ir.Func, promoted promotedSlices, plan *ownerSlotPlan) {
	if fn.IsClosure() || fn.Wrapper() || fn.Dupok() && !fn.Type().HasShape() {
		return
	}
	// Split inner scopes first. Each table describes just the records
	// declared in that scope. A move can reattach subtrees within one
	// table, never out of a conditional arm or across a loop backedge.
	// A later pass over the outer scope still sees all projections of
	// its own records, including the operands of inner initializers.
	var scopes []*ir.Nodes
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			containsRecord := false
			for i, stmt := range *list {
				(*list)[i] = recordInit(fn, stmt)
				if as, ok := stmt.(*ir.AssignStmt); ok && recordDefinition(fn, as) != nil {
					containsRecord = true
				}
			}
			if containsRecord {
				scopes = append(scopes, list)
			}
		})
	})
	for _, list := range slices.Backward(scopes) {
		lowerRecordScope(fn, list, promoted, plan)
	}
}

func lowerRecordScope(fn *ir.Func, list *ir.Nodes, promoted promotedSlices, plan *ownerSlotPlan) {
	var roots localRecords
	for _, stmt := range *list {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		if x := recordDefinition(fn, as); x != nil {
			if roots == nil {
				roots = make(localRecords)
			}
			roots[x] = newRecord(nil, ir.NewBlockStmt(as.Pos(), nil))
		}
	}
	if len(roots) == 0 {
		return
	}
	// A pointer receiver needs one addressable record across calls.
	// Keep those roots intact and let the scalar-field checker verify
	// their initializers and method bodies instead of splitting fields.
	ir.VisitList(*list, func(n ir.Node) {
		call, ok := n.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC || call.Fun.Op() != ir.OMETHEXPR || len(call.Args) == 0 {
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
		if p == nil || p.fields[key] != nil {
			return
		}
		zero := ir.NewAssignStmt(p.birth.Pos(), nil, nil)
		p.fields[key] = promoted.bind(fn, zero, x.Type())
		p.birth.List.Append(typecheck.Stmt(zero))
	}
	var edit func(ir.Node) ir.Node
	edit = func(node ir.Node) ir.Node {
		switch n := node.(type) {
		case *ir.AssignStmt:
			if !n.Def && len(n.Init()) == 0 {
				reserve(n.X)
			}
		case *ir.AssignListStmt:
			if !n.Def && len(n.Init()) == 0 && pointerAssignment(n) {
				for _, x := range n.Lhs {
					reserve(x)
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
				if p.fields[f] == nil && scalar(n.Type()) {
					slot := typecheck.TempAt(n.Pos(), fn, n.Type())
					p.birth.List.Append(typecheck.Stmt(ir.NewAssignStmt(n.Pos(), slot, nil)))
					p.fields[f] = slot
				}
				// An omitted slice field starts nil, including when
				// the first operation is append in a nested block.
				if p.fields[f] == nil && view(n.Type()) {
					pos := p.birth.Pos()
					zero := ir.NewAssignStmt(pos, nil, ir.NewNilExpr(pos, n.Type()))
					p.fields[f] = promoted.bind(fn, zero, n.Type())
					p.birth.List.Append(typecheck.Stmt(zero))
				}
				if slot := p.fields[f]; slot != nil {
					return slot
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
	initialize := func(r *localRecord, as *ir.AssignStmt) *localRecord {
		births[r.birth] = true
		body.Append(r.birth)
		r.initialize(fn, as.Y, &body, edit, promoted)
		return r
	}
	for _, stmt := range *list {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x := recordDefinition(fn, as); roots[x] != nil {
				for _, init := range as.Init() {
					if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
						reject(init, "unsupported record initializer")
					}
				}
				initialize(roots[x], as)
				continue
			}
			if roots.move(fn, as, &body, plan) {
				continue
			}
			// Publish a new subtree only after all literal operands
			// have observed the pre-assignment state.
			if !as.Def && len(as.Init()) == 0 && recordAllocation(as.Y) {
				if x := recordLocal(fn, as); x != nil {
					if old, known := roots[x]; known {
						roots[x] = initialize(newRecord(nil, ir.NewBlockStmt(as.Pos(), nil)), as)
						old.retire(fn, &body, plan, as)
						continue
					}
				} else if p, key := roots.parent(as.X); p != nil {
					old := p.children[key]
					p.children[key] = initialize(newRecord(p, ir.NewBlockStmt(as.Pos(), nil)), as)
					old.retire(fn, &body, plan, as)
					continue
				}
			}
			if p, key := roots.parent(as.X); p != nil && len(as.Init()) == 0 && !as.Def {
				// Keep a fresh allocation at the original statement.
				// A self-append needs the original zero header instead.
				fresh := view(as.X.Type()) && as.Y != nil && (as.Y.Op() == ir.OMAKESLICE || as.Y.Op() == ir.OSLICELIT || as.Y.Op() == ir.OCALLFUNC)
				if p.fields[key] == nil && (pointer(as.X.Type()) || fresh) {
					p.fields[key] = promoted.bind(fn, as, as.X.Type())
				}
			}
		}
		body.Append(edit(stmt))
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
}

func (p *localRecord) initialize(fn *ir.Func, v ir.Node, body *ir.Nodes, edit func(ir.Node) ir.Node, promoted promotedSlices) {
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
		if len(elt.Init()) != 0 {
			reject(elt, "unsupported record element initializer")
			return
		}
		var key recordKey
		if lit.Op() == ir.OSTRUCTLIT {
			f, ok := elt.(*ir.StructKeyExpr)
			if !ok {
				reject(elt, "expected a field initializer")
				return
			}
			key.field, elt = f.Field, f.Value
		} else {
			if pair, ok := elt.(*ir.KeyExpr); ok {
				if pair.Key.Op() != ir.OLITERAL || len(pair.Key.Init()) != 0 {
					reject(pair, "expected constant array index")
					return
				}
				next, elt = bound(pair.Key, -1), pair.Value
			}
			if next < 0 || next >= lit.Type().NumElem() {
				reject(elt, "array element outside its bounds")
				return
			}
			key.index = next
			next++
		}
		if elt.Type() == nil || len(elt.Init()) != 0 {
			reject(elt, "unsupported record element")
			return
		}
		switch {
		case recordType(elt.Type()) || recordAllocation(elt):
			child := newRecord(p, p.birth)
			p.children[key] = child
			child.initialize(fn, elt, body, edit, promoted)
		case pointer(elt.Type()), view(elt.Type()), scalar(elt.Type()):
			as := ir.NewAssignStmt(elt.Pos(), nil, elt)
			if pointer(elt.Type()) || view(elt.Type()) {
				p.fields[key] = promoted.bind(fn, as, elt.Type())
			} else {
				as.X = typecheck.TempAt(elt.Pos(), fn, elt.Type())
				p.fields[key] = as.X.(*ir.Name)
			}
			body.Append(edit(typecheck.Stmt(as)))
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
		switch kv := v.(type) {
		case *ir.KeyExpr:
			if len(kv.Init()) != 0 || kv.Key.Op() != ir.OLITERAL || len(kv.Key.Init()) != 0 {
				reject(kv, "expected a constant array index")
				continue
			}
			v = kv.Value
		case *ir.StructKeyExpr:
			if len(kv.Init()) != 0 {
				reject(kv, "unsupported field initializer")
				continue
			}
			v = kv.Value
		}
		if !c.plainLiteral(v) {
			c.value(v)
		}
	}
}
