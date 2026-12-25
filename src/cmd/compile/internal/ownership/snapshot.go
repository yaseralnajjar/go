// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
	"math"
	"slices"
)

// A declaration introduces one snapshot or one or more aliases. Only
// the single binding that acquired storage can transfer or drop it.
type snapshotDefs map[*ir.Name]ir.Node

// An owned string is an immutable snapshot with one drop. Its header
// must never become an ordinary string that could outlive the snapshot.
// Classify uses before rewriting any statements or appending cleanup.
func (c *checker) localStrings() snapshotDefs {
	fn := c.fn
	// Follow immutable header copies from each snapshot. A fresh local
	// cannot enclose its source's scope. Only the original declaration
	// registers a drop, even for a view that starts at a nonzero offset.
	var roots []*ir.Name
	var borrowed map[*ir.Name]bool
	hasTextParam := false
	copies := make(map[*ir.Name][]*ir.Name)
	var splits map[*ir.CallExpr]*ir.AssignListStmt
	for _, f := range fn.Type().RecvParams() {
		if textRecord(f.Type) {
			hasTextParam = true
		}
		if p, ok := f.Nname.(*ir.Name); ok && p != nil && f.Type.IsString() {
			roots = append(roots, p)
		}
	}
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || p.Curfn != fn || p.IsClosureVar() || p.AutoTemp() || !p.Type().IsString() {
			continue
		}
		// A map key or list element is borrowed for the current
		// iteration. Track header copies just as for a string parameter.
		if r, ok := p.Defn.(*ir.RangeStmt); ok && (r.Key == p && r.X.Type().IsMap() || r.Value == p && stringList(r.X.Type()) && !c.tableLoans.view(r.X)) {
			roots = append(roots, p)
			continue
		}
		if as, ok := p.Defn.(*ir.AssignListStmt); ok {
			if slices.Contains(tupleTextOwners(as), p) {
				roots = append(roots, p)
				continue
			}
			if call := stringProjection(as, p); call != nil {
				if src := borrowedStringArg(call); src != nil {
					copies[src] = append(copies[src], p)
				}
			}
			continue
		}
		def, ok := p.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != p || def.Y == nil {
			continue
		}
		if x := textProjection(def.Y); x != nil && x.Class == ir.PPARAM && x.Curfn == fn {
			if borrowed == nil {
				borrowed = make(map[*ir.Name]bool)
			}
			borrowed[p] = true
			roots = append(roots, p)
			continue
		}
		switch def.Y.Op() {
		case ir.OADDSTR, ir.OBYTES2STR, ir.ORUNES2STR:
			roots = append(roots, p)
		case ir.OCALLFUNC:
			if ownsString(directTarget(def.Y)) {
				roots = append(roots, p)
				continue
			}
			fallthrough
		default:
			if src := stringSource(def.Y); src != nil {
				copies[src] = append(copies[src], p)
			}
		}
	}
	if len(roots) == 0 && !hasTextParam {
		return nil
	}
	// Apply the same lifetime rules to incoming borrows and our own
	// snapshots. An escaping formal may still accept a static string.
	source := make(map[*ir.Name]*ir.Name, len(roots))
	defs := make(snapshotDefs)
	for _, root := range roots {
		source[root] = root
	}
	for i := 0; i < len(roots); i++ {
		p := roots[i]
		root := source[p]
		if p.Addrtaken() {
			c.effects.stringUse(root, nil)
		}
		if p.Class == ir.PAUTO && p.Defn != nil && (p.Defn.Op() == ir.OAS || p.Defn.Op() == ir.OAS2) {
			defs[p] = p.Defn
		}
		for _, dst := range copies[p] {
			source[dst] = root
			roots = append(roots, dst)
		}
	}
	var visit func(ir.Node, ir.Node, ir.Node) bool
	visit = func(n, parent, grand ir.Node) bool {
		switch x := n.(type) {
		case *ir.AssignListStmt:
			// The call still borrows its source when all view results
			// are discarded. No destination needs a lifetime in that case.
			if call := splitSource(x); call != nil {
				if splits == nil {
					splits = make(map[*ir.CallExpr]*ir.AssignListStmt)
				}
				splits[call] = x
			}
			// An exchange of complete, unaliased headers moves each drop
			// obligation to another live slot. No header leaves the set.
			// The flow audit below checks for outstanding views.
			// A record can also have static headers. They may exchange
			// places only with one another, never with an owner.
			if ownerRotation(x, func(dst, src *ir.Name) bool {
				if !dst.Type().IsString() || dst.Addrtaken() || dst.IsClosureVar() {
					return false
				}
				if source[dst] == nil {
					return source[src] == nil
				}
				return source[dst] == dst && defs[dst] != nil && !borrowed[dst] && source[src] != nil
			}) {
				return false
			}
		case *ir.Name:
			if root := source[x]; root != nil && (borrowed[root] && parent.Op() == ir.ORETURN || !c.snapshotUse(defs, root, x, parent, grand)) {
				c.effects.stringUse(root, nil)
			}
			return false
		case *ir.SelectorExpr:
			if p := textProjection(x); p != nil && p.Class == ir.PPARAM && !textRead(x, parent, borrowed) {
				reject(x, "text field requires a length check or a fresh local borrow")
			}
		case *ir.CallExpr:
			// The ownership frontend preserves an unnormalized defer,
			// so GoDefer need not be set. A saved header (including a
			// view returned by a helper) could outlive its last read.
			// A saved scalar has no such lifetime dependency.
			if _, late := parent.(*ir.GoDeferStmt); late && (x.Op() == ir.OPRINT || x.Op() == ir.OPRINTLN) {
				for _, arg := range x.Args {
					if arg.Type().IsString() {
						if root := source[stringSource(arg)]; root != nil {
							c.effects.stringUse(root, nil)
						}
					}
				}
			}
			if x.Op() == ir.OCALLFUNC {
				c.stringArgs(source, defs, x, parent, splits[x])
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if root := source[v.Canonical()]; root != nil {
					c.effects.stringUse(root, nil)
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
	}
	for _, stmt := range fn.Body {
		visit(stmt, nil, nil)
	}
	// Only locally owned strings need declaration and drop lowering.
	for p := range defs {
		if borrowed[source[p]] || defs[source[p]] == nil {
			delete(defs, p)
		}
	}
	c.stringRoots = source
	return defs
}

// Passing a string to another checked function is safe only if that
// argument is borrowed for the duration of the call. Every occurrence
// of the same IR name must qualify, including repeated arguments.
func (c *checker) stringArgs(source map[*ir.Name]*ir.Name, defs snapshotDefs, call *ir.CallExpr, parent ir.Node, split *ir.AssignListStmt) {
	var fn *ir.Func
	switch target := call.Fun.(type) {
	case *ir.Name:
		if target.Class == ir.PFUNC {
			fn = target.Func
		}
	case *ir.SelectorExpr:
		if target.Op() == ir.OMETHEXPR {
			if name := ir.MethodExprName(target); name != nil {
				fn = name.Func
			}
		}
	}
	_, delayed := parent.(*ir.GoDeferStmt)
	for i, a := range call.Args {
		x, _ := a.(*ir.Name)
		// Substrings and conversions between string types preserve
		// the original backing allocation. Check every argument against
		// the actual parameter, including a method receiver.
		if a.Op() == ir.OSLICESTR || a.Op() == ir.OCONVNOP && a.Type().IsString() {
			x = stringSource(a)
		}
		root := source[x]
		if root == nil {
			continue
		}
		if delayed || fn == nil || len(call.Args) != len(fn.Type().RecvParams()) || !fn.Type().RecvParams()[i].Type.IsString() {
			c.effects.stringUse(root, nil)
			continue
		}
		if i == 0 && a == x && returnsList(fn) {
			if as, ok := parent.(*ir.AssignStmt); ok && listBinding(as, call) {
				continue
			}
		}
		fact := typecheck.Target.OwnershipSummaries[fn]
		origin := firstDataParam(fn)
		if fact.Result == stringViewResult {
			origin = fact.View.Source
		}
		if i == origin && a == x && borrowedStringArg(call) == x && (relayBorrowUse(defs, call, parent) || stringViewReturn(x, call, parent) || split != nil && resultCallInit(split.Rhs[0]) == parent) {
			continue
		}
		// A result outside the tracked uses above can outlive its
		// source, including for calls within this package.
		if i == origin && (fact.Result == stringViewResult || returnsList(fn)) {
			c.effects.stringUse(root, nil)
			continue
		}
		if !c.functions[fn] {
			if !readsParam(typecheck.Target.OwnershipSummaries[fn].ReadOnly, i) {
				c.effects.stringUse(root, nil)
			}
			continue
		}
		p, _ := fn.Type().RecvParams()[i].Nname.(*ir.Name)
		if p != nil && (p.Curfn != fn || p.Class != ir.PPARAM || ir.IsBlank(p)) {
			p = nil
		}
		c.effects.stringUse(root, p)
	}
}

// A returned borrow can be consumed immediately or copied to a new
// local in the same or a nested scope. The normal use walk checks every
// subsequent use of that local against the original owner.
func relayBorrowUse(defs snapshotDefs, call *ir.CallExpr, parent ir.Node) bool {
	switch n := parent.(type) {
	case *ir.AssignStmt:
		dst, _ := n.X.(*ir.Name)
		return n.Y == call && defs[dst] == n
	case *ir.CallExpr:
		return !n.GoDefer && (n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN)
	case *ir.UnaryExpr:
		return n.Op() == ir.OLEN
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			return true
		}
	}
	return false
}

// nil means the header may escape. Propagate that effect through the
// same call graph as pointer writes, independently of declaration order.
func (e *effects) stringUse(root, param *ir.Name) {
	e.callers[param] = append(e.callers[param], root)
}

// stringSource recognizes operations that preserve the source's storage.
func stringSource(v ir.Node) *ir.Name {
	switch n := v.(type) {
	case *ir.CallExpr:
		return borrowedStringArg(n)
	case *ir.SliceExpr:
		if n.Op() != ir.OSLICESTR {
			return nil
		}
		v = n.X
	case *ir.ConvExpr:
		if n.Op() != ir.OCONVNOP {
			return nil
		}
		v = n.X
	}
	x, _ := v.(*ir.Name)
	return x
}

// A string header passed to a direct call also needs the proof from
// stringArgs. An immediate print consumes the header synchronously.
func immediateStringArgument(parent, arg ir.Node) bool {
	call, ok := parent.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC && call.Op() != ir.OPRINT && call.Op() != ir.OPRINTLN {
		return false
	}
	return !call.GoDefer && call.DeferAt == nil && call.RType == nil &&
		len(call.KeepAlive) == 0 && len(call.Init()) == 0 && slices.Contains(call.Args, arg)
}

// Reslicing a private copy of an incoming string changes only the
// local header. Its backing store remains with the caller. This says
// nothing about the indices, loop progress or the length after the
// assignment. The ordinary operand walk still checks every other use.
func resliceInput(root, x *ir.Name, parent, grand ir.Node) bool {
	if root.Class != ir.PPARAM || x.Class != ir.PAUTO || x.Curfn != root.Curfn || x.Addrtaken() || x.IsClosureVar() {
		return false
	}
	as, ok := parent.(*ir.AssignStmt)
	if !ok {
		as, ok = grand.(*ir.AssignStmt)
		if !ok || as.Y != parent {
			return false
		}
	}
	if as.Def || as.X != x || len(as.Init()) != 0 {
		return false
	}
	cut, ok := as.Y.(*ir.SliceExpr)
	return ok && cut.Op() == ir.OSLICESTR && cut.X == x && len(cut.Init()) == 0
}

func (c *checker) snapshotUse(owners snapshotDefs, root, x *ir.Name, parent, grand ir.Node) bool {
	if resliceInput(root, x, parent, grand) {
		return true
	}
	copyToLocal := func(n ir.Node, rhs ir.Node) bool {
		a, ok := n.(*ir.AssignStmt)
		if !ok || a.Y != rhs {
			return false
		}
		dst, _ := a.X.(*ir.Name)
		return owners[dst] == a && stringSource(rhs) == x
	}
	switch n := parent.(type) {
	case *ir.StructKeyExpr:
		return c.textInputs[n] && n.Value == x
	case *ir.CompLitExpr:
		if n.Op() != ir.OSLICELIT || !stringList(n.Type()) || !slices.Contains(n.List, ir.Node(x)) {
			return false
		}
		// No arbitrary storage of a borrowed header. bindList and
		// listArgument check the literal and every use of its backing.
		switch dst := grand.(type) {
		case *ir.AssignStmt:
			return dst.Def && dst.Y == n && stringList(dst.X.Type())
		case *ir.CallExpr:
			return directTarget(dst) != nil && !dst.GoDefer && slices.Contains(dst.Args, ir.Node(n))
		}
		return false
	case *ir.SwitchStmt:
		return n.Tag == x
	case *ir.CaseClause:
		return slices.Contains(n.List, ir.Node(x))
	case *ir.RangeStmt:
		// The iterator borrows the bytes until the loop exits. A rune
		// or a byte offset cannot carry that borrow out of the loop.
		return n.X == x || n == x.Defn && (n.Key == x && n.X.Type().IsMap() || n.Value == x && stringList(n.X.Type()))
	case *ir.ReturnStmt:
		text := ownedText(x.Curfn)
		for i, v := range n.Results {
			if text.owns(i) && v == x && owners[x] != nil {
				return true
			}
		}
		return stringViewReturn(x, x, n)
	case *ir.Decl:
		return n.X == x
	case *ir.AssignListStmt:
		return owners[x] == n && slices.Contains(n.Lhs, ir.Node(x))
	case *ir.AssignStmt:
		if dst, ok := n.X.(*ir.Name); ok && c.cursors[dst] && (x == dst || x == n.Y) && stringRebind(n, dst) {
			return true
		}
		return n == owners[x] && n.X == x || listStore(n, x) || copyToLocal(n, x) || c.cursors[x] && advanceStep(n, x) != 0
	case *ir.SliceExpr:
		if n.Op() == ir.OSLICESTR && n.X == x && grand != nil {
			if k, ok := grand.(*ir.StructKeyExpr); ok && k.Value == n && c.textInputs[k] {
				return true
			}
			if as, ok := grand.(*ir.AssignStmt); ok && as.Y == n && listStore(as, x) {
				return true
			}
			if stringViewReturn(x, n, grand) {
				return true
			}
			if as, ok := grand.(*ir.AssignStmt); ok && as.Y == n && c.cursors[x] && advanceStep(as, x) != 0 {
				return true
			}
			if immediateStringArgument(grand, n) {
				return true
			}
			if spreadSource(grand, n) {
				return true
			}
			switch grand.Op() {
			case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OLEN, ir.ORANGE, ir.OCOPY:
				return true
			}
		}
		return copyToLocal(grand, parent)
	case *ir.ConvExpr:
		if n.Op() == ir.OSTR2BYTES && n.X == x {
			if loop, ok := grand.(*ir.RangeStmt); ok {
				return loop.X == n && byteConversion(n) && byteSource(c.fn, n)
			}
			call, ok := grand.(*ir.CallExpr)
			return ok && len(call.Args) == 1 && call.Args[0] == n && byteViewCall(call)
		}
		if n.Op() == ir.OCONVNOP && n.Type().IsString() && n.X == x && len(n.Init()) == 0 && immediateStringArgument(grand, n) {
			return true
		}
		return copyToLocal(grand, parent)
	case *ir.UnaryExpr:
		return n.Op() == ir.OLEN
	case *ir.IndexExpr:
		return n.Op() == ir.OINDEX && n.X == x || n.Op() == ir.OINDEXMAP && n.Index == x
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.OCOPY:
			return n.Y == x
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			return true
		}
	case *ir.AddStringExpr:
		// The destination must have its own copy and drop.
		def, ok := grand.(*ir.AssignStmt)
		if !ok || def.Y != n {
			return false
		}
		dst, _ := def.X.(*ir.Name)
		return owners[dst] == def
	case *ir.CallExpr:
		_, delayed := grand.(*ir.GoDeferStmt)
		if delayed || n.GoDefer || n.DeferAt != nil || len(n.KeepAlive) != 0 || len(n.Init()) != 0 {
			return false
		}
		if as, ok := grand.(*ir.AssignStmt); ok && as.Y == n && stringList(n.Type()) && n.Op() == ir.OAPPEND {
			dst, ok := as.X.(*ir.Name)
			return ok && selfAppend(as, dst) && !n.IsDDD && slices.Contains(n.Args[1:], ir.Node(x))
		}
		if spreadSource(n, x) {
			return true
		}
		if n.Op() == ir.ODELETE {
			return len(n.Args) == 2 && n.Args[1] == x
		}
		if n.RType != nil {
			return false
		}
		// Direct arguments were checked together by stringArgs.
		return n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN || n.Op() == ir.OCALLFUNC
	}
	return false
}

// A window of a frame allocation needs an ordinary view binding so
// that the final audit can reconstruct its owner. Split a declaration
// s := string(b[i:j]) into v := b[i:j] and s := string(v). Evaluate
// both bounds once, in the same block, before the copy. No initializer
// with effects may move across the new declaration.
func bindSnapshotWindows(fn *ir.Func, owners frameDefs) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def {
			return nil
		}
		dst, ok := as.X.(*ir.Name)
		if !ok || dst.Curfn != fn || dst.Defn != as || !recordDecl(as, dst) {
			return nil
		}
		conv, ok := as.Y.(*ir.ConvExpr)
		if !ok || !ir.StringSnapshotSource(conv) || len(conv.Init()) != 0 {
			return nil
		}
		window, ok := conv.X.(*ir.SliceExpr)
		if !ok || window.Op() != ir.OSLICE || len(window.Init()) != 0 {
			return nil
		}
		src, ok := window.X.(*ir.Name)
		if !ok || owners[src] == nil {
			return nil
		}
		def := ir.NewAssignStmt(window.Pos(), nil, window)
		conv.X = bindOwnerSlot(fn, def, window.Type())
		return ir.Nodes{typecheck.Stmt(def), as}
	})
}

func (c *checker) bindString(p *ir.Name, n *ir.AssignStmt) {
	if len(n.Y.Init()) != 0 || c.live[p] != 0 {
		reject(n, "invalid string initializer")
		return
	}
	if source := stringSource(n.Y); source != nil {
		c.value(n.Y)
		length := c.extents[source].length
		if view, ok := n.Y.(*ir.SliceExpr); ok {
			length = c.viewExtent(view).length
		} else if call, ok := n.Y.(*ir.CallExpr); ok && stringViewInput(call) != nil {
			length = 0
		}
		// A substring cannot be extended back into the original string.
		c.setExtent(p, extent{length, length})
		c.declare(p)
		return
	}
	switch src := n.Y.(type) {
	case *ir.CallExpr:
		if !ownsString(directTarget(src)) || src.GoDefer {
			reject(src, "unverified owned string result")
			return
		}
		c.checkedCall(src, false)
	case *ir.ConvExpr:
		t := src.X.Type()
		if !ir.StringSnapshotSource(src) {
			reject(n, "string snapshot requires a live byte or rune slice")
			return
		}
		b, ok := src.X.(*ir.Name)
		row := c.rowRead(src.X)
		if ok && !row {
			c.borrow(b)
		} else {
			// A row or window lends its elements only to this copy. Check
			// its bounds once and give walk the same header after ordering.
			var window *ir.SliceExpr
			if !row {
				v, ok := src.X.(*ir.SliceExpr)
				if !ok || v.X.Op() != ir.ONAME && arrayViewRoot(v) == nil {
					reject(n, "string snapshot requires a live byte or rune slice")
					return
				}
				c.borrow(v)
				if !v.Bounded() {
					reject(v, "string snapshot needs proven slice bounds")
					return
				}
				window = v
			}
			// Declare the header where the conversion executes. Without
			// ODCL escape analysis gives it function scope and forces a
			// backing array created in the loop to outlive the iteration.
			pos := src.X.Pos()
			b = typecheck.TempAt(pos, c.fn, t)
			def := ir.NewAssignStmt(pos, b, src.X)
			def.PtrInit().Append(typecheck.Stmt(ir.NewDecl(pos, ir.ODCL, b)))
			if window != nil {
				if root := arrayViewRoot(window); root != nil {
					def.Def = true
					b.Defn = def
					c.recordArrayView(b, root, def, window)
				}
			}
			n.PtrInit().Append(typecheck.Stmt(def))
			src.X = b
		}
		// A rune can take one to four UTF-8 bytes. Only a byte
		// snapshot preserves the input length exactly.
		if src.Op() == ir.OBYTES2STR && c.stableString(p) {
			size := c.extents[b].length
			c.setExtent(p, extent{size, size})
		}
		// Keep the conversion through escape analysis so that the source
		// remains a borrow. A synthetic call here would leak it to the heap.
		if typecheck.Target.OwnershipStringSnapshots == nil {
			typecheck.Target.OwnershipStringSnapshots = make(map[*ir.ConvExpr]ir.OwnershipStringSnapshot)
		}
		typecheck.Target.OwnershipStringSnapshots[src] = ir.OwnershipStringSnapshot{Source: b, Storage: c.growing[b]}
	case *ir.AddStringExpr:
		if len(src.List) < 2 || src.Prealloc != nil || int64(len(src.List)) > ir.MaxImplicitStackVarSize/types.Types[types.TSTRING].Size() {
			reject(n, "invalid owned string operand list")
			return
		}
		// Concatenation preserves every byte. Literal lengths supply
		// a lower bound even when all dynamic operands are empty.
		var minimum int64
		for _, v := range src.List {
			c.value(v)
			if ir.IsConst(v, constant.String) {
				size := int64(len(ir.StringVal(v)))
				if size <= math.MaxInt64-minimum {
					minimum += size
				}
			}
		}
		if minimum != 0 && c.stableString(p) {
			c.setExtent(p, extent{minimum, minimum})
		}
		if typecheck.Target.OwnershipConcats == nil {
			typecheck.Target.OwnershipConcats = make(map[*ir.AddStringExpr]int)
		}
		typecheck.Target.OwnershipConcats[src] = len(src.List)
	default:
		reject(n, "unsupported string snapshot")
		return
	}
	c.declare(p)
	c.heap = append(c.heap, p)
}
