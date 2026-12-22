// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"go/constant"
)

// Only slices with a self-append need a record. Discover them before
// visiting declarations so every control-flow exit sees the same cleanup.
func growingSlices(fn *ir.Func) map[*ir.Name]*ir.Name {
	var result map[*ir.Name]*ir.Name
	ir.VisitList(fn.Body, func(node ir.Node) {
		as, ok := node.(*ir.AssignStmt)
		if !ok {
			return
		}
		p, ok := as.X.(*ir.Name)
		call, appendCall := as.Y.(*ir.CallExpr)
		if ok && p.Class == ir.PAUTO && !p.IsClosureVar() && p.Curfn == fn && appendCall &&
			call.Op() == ir.OAPPEND && len(call.Args) > 0 && call.Args[0] == p {
			if result == nil {
				result = make(map[*ir.Name]*ir.Name)
			}
			result[p] = nil
		}
	})
	return result
}

func (c *checker) sliceAssign(n *ir.AssignStmt, allowOwner bool) ir.Node {
	p, ok := n.X.(*ir.Name)
	if ok && p.Curfn == c.fn && c.live[p] == -1 && clampCapacity(n, p) {
		c.recordAdvance(n, 0)
		n.Y.(*ir.SliceExpr).SetBounded(true)
		length := c.extents[p].length
		c.setExtent(p, extent{length, length})
		return n
	}
	if ok && (p.Class == ir.PPARAM || c.borrowRoots[p] != nil) && c.advance(n, p) {
		return n
	}
	if !allowOwner || !ok || p.Class != ir.PAUTO || p.IsClosureVar() || p.Curfn != c.fn {
		reject(n, "slice assignment requires a local owner")
		return n
	}
	if src := sliceStoreSource(n); src != nil && c.frame[p] != nil {
		return c.moveSlice(n, p, src)
	}
	if receiver := c.buffers.fields[n]; receiver != nil {
		if c.live[receiver] != -1 || c.live[p] != 0 || bufferProjection(n.Y) != receiver {
			reject(n, "buffer projection requires an exclusive receiver")
			return n
		}
		c.effects.pass(receiver, nil)
		c.live[p] = -1
		c.bindings = append(c.bindings, p)
		return n
	}
	if rows := c.tables[p]; len(rows) > 0 && p.Defn == n && c.tables.field(n.Y) != nil {
		length := rowCount(rows[0])
		for _, row := range rows[1:] {
			length = min(length, rowCount(row))
		}
		c.setExtent(p, extent{length, length})
		c.live[p] = c.depth
		c.bindings = append(c.bindings, p)
		return n
	}
	if source, ok := c.reborrows[p]; ok && p.Defn == n {
		// Extents are relative to the immediately preceding header.
		// Access intervals are always relative to the original owner.
		_, parent := frameViewBinding(n)
		e := c.extents[parent]
		var l loan
		if call, ok := n.Y.(*ir.CallExpr); ok && parent != nil && viewSource(call) == parent {
			bounds := c.bindView(call, ir.OwnershipViewCall{Def: n, Source: parent, Destination: p})
			l = c.borrow(parent)
			if l.root == nil {
				return n
			}
			l, e = projectView(l, e, bounds)
		} else {
			l = c.borrow(n.Y)
			if slice, ok := n.Y.(*ir.SliceExpr); ok {
				e = c.viewExtent(slice)
			}
		}
		l.ranged = l.ranged || c.resliced[p]
		if l != source || !l.root.Type().IsArray() && c.live[l.root] == 0 {
			reject(n, "slice view requires a live backing owner")
			return n
		}
		// Keep the capacity interval, not just the length. Calls through
		// this view must conflict with overlapping calls through its root.
		c.setExtent(p, e)
		c.reborrows[p] = l
		c.borrowRoots[p] = l.root
		c.bindings = append(c.bindings, p)
		return n
	}
	// A prefix keeps both the allocation base and the original capacity.
	// Do not change the drop record, even when the new length is zero.
	// stmt has checked the initializer and may have appended a fault
	// guard. The guard stays attached until the frame exposes its exits.
	if prefixStore(n, p) && c.live[p] > 0 && c.borrowRoots[p] == nil {
		v := n.Y.(*ir.SliceExpr)
		e := c.extents[p]
		hi := bound(v.High, -1)
		// A guarded endpoint can shorten a live owner. It must fit the
		// current length even when the backing array has spare capacity.
		low, high := c.endpointBounds(v.High, -1)
		within := low >= 0 && low <= high && high <= e.length || fromEnd(v.High, p, e.length)
		if within && c.lengthWindows != nil {
			c.lengthWindows[v] = p
		}
		if within || c.savedLengths[n] || v.Bounded() && (c.lengthWindows[v] == p || c.frame == nil && c.handlesFault()) {
			// The guard checks a dynamic upper bound before updating the
			// header. The resulting length need not be known statically.
			c.value(v.High)
			v.SetBounded(true)
			// Nested statements can be skipped. Never publish a stronger
			// length bound to a sibling or to a later iteration.
			e.length = 0
			if c.depth == 1 && hi > 0 {
				e.length = hi
			}
			c.setExtent(p, e)
			return n
		}
		reject(n, "slice truncation requires a proven prefix of the current length")
		return n
	}
	if _, root := frameViewBinding(n); root != nil && c.frame[root] != nil {
		reject(n, "cannot prove the slice view ends before growth or release of "+root.Sym().Name)
		return n
	}
	if m, ok := n.Y.(*ir.MakeExpr); ok && frameMake(m, c.resultSlices.Has(p)) {
		n.Y = lowerSizedSlice(m)
	}
	if call, ok := n.Y.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC {
		c.adoptFixed(n, p, call, allowOwner)
		return n
	}
	if call, ok := n.Y.(*ir.CallExpr); ok && call.Op() == ir.OAPPEND {
		record := c.growing[p]
		if record == nil || c.live[p] <= 0 || call.Args[0] != p || call.IsDDD && len(call.Args) != 2 ||
			!appendElement(p.Type().Elem()) || len(call.Init()) != 0 {
			reject(n, "append requires a local owner and scalar elements or supported pointer-free aggregates")
			return n
		}
		if c.pinned[p] {
			reject(n, "cannot grow a slice borrowed by defer")
			return n
		}
		for _, loop := range c.loops {
			if loop.rangeRoot == p {
				reject(n, "cannot grow a slice borrowed by range")
				return n
			}
		}
		if call.IsDDD {
			src := call.Args[1]
			if m, ok := src.(*ir.MakeExpr); ok {
				c.extendZeros(n, p, m)
			} else {
				c.bulkSource(src)
				c.extend(p, c.minimumLength(src))
			}
		} else {
			for _, arg := range call.Args[1:] {
				if scalar(arg.Type()) {
					c.value(arg)
				} else if !c.plainLiteral(arg) {
					c.place(arg)
				}
			}
			c.extend(p, int64(len(call.Args)-1))
		}
		recordSliceStorage(call, record)
		// A write through either header can reveal whether this
		// append crossed the original capacity, even without cap.
		if c.retainedSlices[p] && c.privateCaps[p] {
			reject(call, "cannot retain a view across growth with a capacity affected by slice lowering")
			return n
		}
		if c.retainedSlices[p] && !call.IsDDD {
			pkg := typecheck.Target
			if pkg.OwnershipRetainedAppends == nil {
				pkg.OwnershipRetainedAppends = make(map[*ir.CallExpr]bool)
			}
			pkg.OwnershipRetainedAppends[call] = true
		}
		// A transferred array must outlive this frame, including when
		// the first append grows an empty (but non-nil) slice.
		if c.promoted[p] != localSlice || c.resultSlices.Has(p) {
			pkg := typecheck.Target
			if pkg.OwnershipHeapGrowth == nil {
				pkg.OwnershipHeapGrowth = make(map[*ir.CallExpr]bool)
			}
			pkg.OwnershipHeapGrowth[call] = true
		}
		return n
	}
	// var s []T has an implicit zero assignment with no RHS.
	fresh := n.Y == nil && p.Defn == nil
	if n.Y != nil && p.Defn == n && len(n.Y.Init()) == 0 {
		switch rhs := n.Y.(type) {
		case *ir.MakeExpr:
			var size extent
			size, fresh = constantMake(rhs)
			if fresh {
				c.setExtent(p, size)
			}
		case *ir.SliceExpr:
			// The received record owns this array until scope cleanup.
			// Only subsequent growth can give the slice a separate drop.
			v, packet := c.packetSlices[n]
			if packet && v.borrowed() {
				// A verified borrow takes the bindJoined path instead.
				reject(n, "cannot prove slice borrow ends before transfer")
				return n
			}
			if packet && c.packetReady(v) && v.valid(rhs) && c.borrow(rhs).root == v.owner {
				delete(c.packetSlices, n)
				fresh, c.promoted[p] = true, packetFieldSlice
				c.setExtent(p, c.viewExtent(rhs))
			}
		case *ir.CompLitExpr:
			// Walk builds a private stack array, rejecting a heap escape.
			// Append only owns storage acquired after outgrowing this array.
			fresh = rhs.Op() == ir.OSLICELIT && rhs.Prealloc == nil && view(rhs.Type())
			if fresh {
				size := rhs.Type().Elem().Size()
				if rhs.Len < 0 || size > 0 && rhs.Len > ir.MaxImplicitStackVarSize/size {
					reject(rhs, "slice literal exceeds the implicit stack allocation limit")
					return n
				}
				c.literalElements(rhs)
				c.setExtent(p, extent{rhs.Len, rhs.Len})
			}
		default:
			fresh = nilSlice(rhs)
		}
	}
	if !fresh || c.live[p] != 0 {
		reject(n, "local slice requires a fresh constant-size make or nil declaration or a slice literal")
		return n
	}
	c.declare(p)
	if _, grows := c.growing[p]; !grows && c.frame[p] != n {
		return n
	}

	pos := n.Pos()
	record := c.sliceRecord(p)
	c.heap = append(c.heap, p)
	if c.frame != nil {
		// Keep the zeroing attached to the declaration on every loop entry.
		n.SetInit(append(n.Init(), typecheck.Stmt(ir.NewAssignStmt(pos, record, nil))))
		return n
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{n, ir.NewAssignStmt(pos, record, nil)}))
}

// Associate the exact allocation record with each acquisition or
// growth site. Walk and SSA both use this binding for the runtime call.
func recordSliceStorage(call *ir.CallExpr, record *ir.Name) {
	pkg := typecheck.Target
	if pkg.OwnershipAppends == nil {
		pkg.OwnershipAppends = make(map[*ir.CallExpr]*ir.Name)
	}
	pkg.OwnershipAppends[call] = record
}

// Layout shared with runtime.ownershipSliceStorage. A nil base means
// that the compiler supplied the initial backing array, if any.
func (c *checker) sliceRecord(p *ir.Name) *ir.Name {
	if c.growing == nil {
		c.growing = make(map[*ir.Name]*ir.Name)
	}
	pos := p.Pos()
	t := types.NewStruct([]*types.Field{
		types.NewField(pos, typecheck.Lookup(".base"), types.NewPtr(types.Types[types.TUINT8])),
		types.NewField(pos, typecheck.Lookup(".bytes"), types.Types[types.TUINTPTR]),
	})
	record := typecheck.TempAt(pos, c.fn, t)
	record.SetAddrtaken(true)
	record.SetNonMergeable(true)
	c.growing[p] = record
	// An exit before the view declaration can run after a previous
	// iteration saved storage. Register its cleanup with the owner,
	// before checking any loop body, condition or post statement.
	if _, ok := c.loopViews[p]; ok {
		c.loopViews[p] = c.newSliceSave(p, record)
	}
	return record
}

// Keep the identity of each compiler-generated read. A cap in the
// program can observe the stack buffer policy even if it reads the
// same slice on the same line.
func storageCap(p *ir.Name) *ir.UnaryExpr {
	read := ir.NewUnaryExpr(p.Pos(), ir.OCAP, p)
	pkg := typecheck.Target
	if pkg.OwnershipStorageCaps == nil {
		pkg.OwnershipStorageCaps = make(map[*ir.UnaryExpr]*ir.Name)
	}
	pkg.OwnershipStorageCaps[read] = p
	return read
}

// Seed the same record used by subsequent growth with the full allocation
// obtained from the factory. The slice length may be zero.
func adoptStorage(p, record *ir.Name, bytes int64) ir.Node {
	pos := p.Pos()
	base := typecheck.DotField(pos, record, 0)
	size := typecheck.DotField(pos, record, 1)
	addr := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OSPTR, p))
	var count ir.Node = ir.NewUintptr(pos, bytes)
	if bytes == 0 {
		capacity := typecheck.Expr(storageCap(p))
		count = ir.NewBinaryExpr(pos, ir.OMUL, typecheck.Conv(capacity, size.Type()), ir.NewUintptr(pos, p.Type().Elem().Size()))
	}
	save := typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{base, size},
		ir.Nodes{typecheck.ConvNop(addr, base.Type()), count}))
	if bytes == 0 {
		test := ir.NewBinaryExpr(pos, ir.ONE, storageCap(p), ir.NewInt(pos, 0))
		return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{save}, nil))
	}
	return save
}

func dropSlice(pos src.XPos, record *ir.Name) ir.Node {
	base := typecheck.DotField(pos, record, 0)
	size := typecheck.DotField(pos, record, 1)
	live := ir.NewBinaryExpr(pos, ir.ONE, base, ir.NewNilExpr(pos, base.Type()))
	free := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFree", base.Type().Elem()), []ir.Node{base, size}, false)
	return typecheck.Stmt(ir.NewIfStmt(pos, live, ir.Nodes{free}, nil))
}

// An explicit []T(nil) retains a no-op conversion in typed IR.
// Any other slice conversion may still alias live storage.
func nilSlice(x ir.Node) bool {
	if len(x.Init()) != 0 {
		return false
	}
	if n, ok := x.(*ir.ConvExpr); ok {
		return n.Op() == ir.OCONVNOP && ir.IsNil(n.X) && len(n.X.Init()) == 0 &&
			n.TypeWord == nil && n.SrcRType == nil && n.ElemRType == nil && n.ElemElemRType == nil
	}
	return ir.IsNil(x)
}

// bulkSlice checks a temporary slice operand. The source may overlap
// the destination within one operation. A write through a parameter
// still requires exclusive access from the caller.
func (c *checker) bulkSlice(x ir.Node, write bool) {
	if !view(x.Type()) {
		reject(x, "bulk operation requires pointer-free slice elements")
		return
	}
	if nilSlice(x) {
		return
	}
	if c.temporarySlice(x, false) {
		return
	}
	l := c.borrow(x)
	if write {
		c.effects.pass(l.root, nil)
	}
}

func (c *checker) copySlice(n *ir.BinaryExpr) {
	c.bulkSlice(n.X, true)
	c.bulkSource(n.Y)
}

func (c *checker) bulkSource(x ir.Node) {
	if x.Type().IsString() {
		c.value(x)
	} else {
		c.bulkSlice(x, false)
	}
}

// minimumLength is a lower bound on a successfully evaluated view or
// value. For append, check it before updating the destination header,
// which can also be the source.
func (c *checker) minimumLength(src ir.Node) int64 {
	switch x := src.(type) {
	case *ir.Name:
		return c.extents[x].length
	case *ir.SliceExpr:
		return c.viewExtent(x).length
	case *ir.CompLitExpr:
		return x.Len
	case *ir.BasicLit:
		if ir.IsConst(x, constant.String) {
			return int64(len(ir.StringVal(x)))
		}
	}
	return 0
}

func spreadSource(n, x ir.Node) bool {
	call, ok := n.(*ir.CallExpr)
	return ok && call.Op() == ir.OAPPEND && call.IsDDD && len(call.Args) == 2 && call.Args[1] == x
}

const maxSliceElementSize = 128

// Limit the size of a copied payload so that multiplying a checked
// capacity by the element width cannot wrap in the growth helper.
func appendElement(t *types.Type) bool {
	return plain(t) && t.Size() > 0 && t.Size() <= maxSliceElementSize
}
