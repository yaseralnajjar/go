// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
	"math"
	"slices"
)

// Both values are lower bounds. Only an advancing borrowed header can reduce capacity. A slice may
// shorten only by direct assignment to its own header. Calls cannot
// change the caller's header.
type extent struct{ length, capacity int64 }

func (e extent) common(other extent) extent {
	return extent{min(e.length, other.length), min(e.capacity, other.capacity)}
}

func (c *checker) setExtent(p *ir.Name, e extent) {
	if c.extents == nil {
		c.extents = make(map[*ir.Name]extent)
	}
	c.extents[p] = e
}

// An append dominates the rest of its block. If the declaration is
// outside that block, discard the improvement on exit: a sibling or
// the next iteration may have skipped the append. A later prefix
// can weaken even the incoming fact. See restoreBounds.
func (c *checker) extend(p *ir.Name, count int64) {
	e := c.extents[p]
	if count <= 0 || e.length > math.MaxInt64-count {
		return
	}
	if c.live[p] == c.depth {
		c.requireLength(p, e.length+count)
	} else if c.live[p] > 0 && c.live[p] < c.depth && view(p.Type()) {
		c.scopedLength(p, e.length+count)
	}
}

// A successful slice operation establishes facts about the new header
// even when the ordinary dynamic bounds check has to stay in place.
// The upper limit for a two-index slice is cap, not len.
func (c *checker) viewExtent(n *ir.SliceExpr) extent {
	x, _ := n.X.(*ir.Name)
	t := n.X.Type()
	var e extent
	switch {
	case t.IsArray():
		e = extent{t.NumElem(), t.NumElem()}
	case t.IsPtr() && t.Elem().IsArray():
		e = extent{t.Elem().NumElem(), t.Elem().NumElem()}
	case x != nil && (view(t) || stringList(t) || t.IsString()):
		if c.boundedWindow(n, x) {
			n.SetBounded(true)
			return extent{}
		}
		e = c.extents[x]
	default:
		return extent{}
	}
	lo := bound(n.Low, 0)
	if x != nil && lo < 0 {
		if e, ok := c.tables.suffix(n, x); ok {
			return e
		}
	}
	hi := bound(n.High, e.length)
	limit := bound(n.Max, e.capacity)
	if currentLength(n.High, x) && (n.Max == nil || currentLength(n.Max, x)) {
		hi = e.length
	}
	if currentLength(n.Max, x) {
		limit = e.length
	}
	// A stable endpoint with both an upper and a lower bound can
	// select a prefix even when the length is not a constant. Keep
	// only the minimum guaranteed length of the resulting view.
	if key, ok := n.High.(*ir.Name); ok && n.Max == nil {
		minimum, maximum := c.integerBounds(key)
		if lo >= 0 && lo <= minimum && minimum <= maximum && maximum <= e.capacity {
			n.SetBounded(true)
			return extent{minimum - lo, e.capacity - lo}
		}
		// A comparison between immutable endpoints can order the
		// interval even if the lower endpoint has no constant ceiling.
		if start, ok := n.Low.(*ir.Name); ok && maximum <= e.capacity {
			lower, _ := c.integerBounds(start)
			if lower >= 0 && (start == key || slices.Contains(c.limits, sliceLimit{low: start, high: key})) {
				n.SetBounded(true)
				return extent{}
			}
		}
	}
	// A range loop often publishes the prefix through the element
	// just written. Require a non-wrapping sum within the known
	// capacity. No constant result length follows from this proof.
	if n.Max == nil && lo >= 0 && lo <= e.capacity && n.High != nil && n.High.Op() == ir.OADD &&
		c.provesRange(n.High, &ir.OwnershipRange{Low: lo, High: e.capacity}) {
		n.SetBounded(true)
		return extent{capacity: e.capacity - lo}
	}
	if window, ok := c.offsetWindow(n, e.capacity); ok {
		n.SetBounded(true)
		return window
	}
	if lo < 0 || hi < lo || limit < hi {
		return extent{}
	}
	if limit <= e.capacity && (n.Max == nil || n.High != nil) {
		n.SetBounded(true)
	}
	return extent{hi - lo, limit - lo}
}

type savedExtent struct {
	x   *ir.Name
	old extent
}

func (c *checker) scopedLength(x *ir.Name, limit int64) {
	if old := c.extents[x]; limit > old.length {
		c.extentStack = append(c.extentStack, savedExtent{x, old})
		c.requireLength(x, limit)
	}
}

type boundsMark struct{ lengths, order, indices, windows, limits, integers int }

func (c *checker) markBounds() boundsMark {
	return boundsMark{len(c.extentStack), len(c.lengthOrder), len(c.indices), len(c.windows), len(c.limits), len(c.intLimits)}
}

// Keep only bounds valid both before and after the block. A prefix
// can shorten a header even after a dominating append. Unwinding in
// reverse order preserves that loss through any later improvements.
func (c *checker) restoreBounds(mark boundsMark) {
	for i := len(c.extentStack) - 1; i >= mark.lengths; i-- {
		s := c.extentStack[i]
		c.setExtent(s.x, s.old.common(c.extents[s.x]))
	}
	c.extentStack = c.extentStack[:mark.lengths]
	c.lengthOrder = c.lengthOrder[:mark.order]
	c.indices = c.indices[:mark.indices]
	c.windows = c.windows[:mark.windows]
	c.limits = c.limits[:mark.limits]
	c.intLimits = c.intLimits[:mark.integers]
}

// logical checks a chain of && or || in evaluation order. Reaching the
// next operand requires all the preceding operands to be true for &&,
// or false for ||. A mixed operator starts its own scope. No checked
// expression can change a caller's slice or string header.
func (c *checker) logical(n *ir.LogicalExpr) {
	mark := c.markBounds()
	var prefix func(ir.Node)
	prefix = func(v ir.Node) {
		if m, ok := v.(*ir.LogicalExpr); ok && m.Op() == n.Op() && len(m.Init()) == 0 {
			prefix(m.X)
			prefix(m.Y)
			return
		}
		c.value(v)
		c.edgeLengths(v, n.Op() == ir.OANDAND, c.scopedLength)
	}
	prefix(n.X)
	c.value(n.Y)
	c.restoreBounds(mark)
	// Analyze user expressions first. InitExpr then keeps a guard behind
	// the same branch as the checked operand, including nested && and ||.
	if n == c.guardedLogic {
		for _, term := range c.termGuards {
			*term.operand = ir.InitExpr(ir.Nodes{c.faultGuard(term.sites)}, *term.operand)
		}
		c.guardedLogic, c.termGuards = nil, nil
	}
}

// limitOperands puts the constant on the right without changing
// evaluation order in the program. A negative limit gives no fact.
func limitOperands(cmp *ir.BinaryExpr) (ir.Node, ir.Op, int64) {
	if k := bound(cmp.X, -1); k >= 0 {
		op := cmp.Op()
		switch op {
		case ir.OLT:
			op = ir.OGT
		case ir.OLE:
			op = ir.OGE
		case ir.OGT:
			op = ir.OLT
		case ir.OGE:
			op = ir.OLE
		}
		return cmp.Y, op, k
	}
	return cmp.X, cmp.Op(), bound(cmp.Y, -1)
}

// lengthBounds returns lower bounds on the true and false edges of a
// length comparison. The caller must account for every change to the
// header between this test and a use of the bound.
func lengthBounds(n ir.Node) (x *ir.Name, yes, no int64) {
	cond, ok := n.(*ir.BinaryExpr)
	if !ok {
		return nil, 0, 0
	}
	v, op, k := limitOperands(cond)
	length, ok := v.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN {
		return nil, 0, 0
	}
	x, ok = length.X.(*ir.Name)
	if !ok || !view(x.Type()) && !pointerSlice(x.Type()) && !stringList(x.Type()) && !textTable(x) && !(x.Type().IsString() && !x.IsClosureVar()) {
		return nil, 0, 0
	}
	return lengthLimit(x, op, k)
}

func lengthLimit(header *ir.Name, op ir.Op, limit int64) (x *ir.Name, yes, no int64) {
	if limit < 0 {
		return nil, 0, 0
	}
	x = header
	switch op {
	case ir.OGT:
		if limit < math.MaxInt64 {
			yes = limit + 1
		}
	case ir.OGE:
		yes = limit
	case ir.OLT:
		no = limit
	case ir.OLE:
		if limit < math.MaxInt64 {
			no = limit + 1
		}
	case ir.OEQ:
		yes = limit
		if limit == 0 {
			no = 1
		}
	case ir.ONE:
		no = limit
		if limit == 0 {
			yes = 1
		}
	}
	return x, yes, no
}

func (c *checker) requireLength(x *ir.Name, limit int64) {
	if e := c.extents[x]; limit > e.length {
		c.setExtent(x, extent{limit, max(limit, e.capacity)})
	}
}

// rate*len(short) <= len(long). All rates are positive, so a
// larger rate implies every smaller one on the same two headers.
type lengthPair struct {
	short, long *ir.Name
	rate        int64
}

func (c *checker) covers(short, long *ir.Name, rate int64) bool {
	for _, p := range c.lengthOrder {
		if p.short == short && p.long == long && p.rate >= rate {
			return true
		}
	}
	return false
}

// An index fact proves either 0 <= i (nil header) or i < len(header).
// A bounds check needs both facts in scope at the use.
type indexFact struct{ index, header *ir.Name }

func (c *checker) stableIndex(v ir.Node) *ir.Name {
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != c.fn || x.IsClosureVar() || !x.Type().IsKind(types.TINT) || c.rangeBounds[x] == nil && !slices.Contains(c.indices, indexFact{x, nil}) && ir.Reassigned(x) {
		return nil
	}
	return x
}

// A single immutable copy of a bound can carry the same proof as
// its defining expression. The caller must still establish that every
// operand contributing to the bound is unchanged at this use.
func (c *checker) boundExpr(v ir.Node, op ir.Op) ir.Node {
	if n, ok := v.(*ir.Name); ok && n.Curfn == c.fn && n.Class == ir.PAUTO && !n.IsClosureVar() && n.Type().IsKind(types.TINT) {
		if def, ok := n.Defn.(*ir.AssignStmt); ok && def.X == n && def.Def && def.Y != nil && def.Y.Op() == op && !ir.Reassigned(n) {
			return def.Y
		}
	}
	return v
}

func (c *checker) stableString(x *ir.Name) bool {
	_, changed := c.cursors[x]
	return !changed && !x.IsClosureVar() && !ir.Reassigned(x)
}

func (c *checker) stableHeader(v ir.Node) *ir.Name {
	v = c.boundExpr(v, ir.OLEN)
	length, ok := v.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return nil
	}
	x, ok := length.X.(*ir.Name)
	if !ok {
		return nil
	}
	// A package string table may still be zero during initialization.
	// Reuse only a fact about the observed header. Never infer its
	// current length from the number of entries in the initializer.
	if c.tables.global(x) || textTable(x) {
		return x
	}
	if x.Type().IsString() {
		if x.Curfn == c.fn && c.stableString(x) {
			return x
		}
		return nil
	}
	if x.Curfn != c.fn || x.IsClosureVar() || !view(x.Type()) && !stringList(x.Type()) || ir.Reassigned(x) {
		return nil
	}
	return x
}

// Normalize the taken edge to left < right or left <= right. Equality
// supplies both non-strict inequalities. Only stable names can carry
// these facts to a subsequent use.
func (c *checker) compareBounds(n *ir.BinaryExpr, truth bool) {
	x, y := n.X, n.Y
	switch n.Op() {
	case ir.OEQ, ir.ONE:
		if truth == (n.Op() == ir.OEQ) {
			c.ordered(x, y, false)
			c.ordered(y, x, false)
		} else if integerLiteral(x, 0) {
			c.excludeZero(y)
		} else if integerLiteral(y, 0) {
			c.excludeZero(x)
		}
	case ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		if truth != (n.Op() == ir.OLT || n.Op() == ir.OLE) {
			x, y = y, x
		}
		strict := truth == (n.Op() == ir.OLT || n.Op() == ir.OGT)
		c.ordered(x, y, strict)
	}
}

func (c *checker) ordered(left, right ir.Node, strict bool) {
	if k := bound(left, -1); k >= 0 {
		c.intLimit(right, k, true, strict)
		if i := c.stableIndex(right); i != nil {
			c.indices = append(c.indices, indexFact{i, nil})
		}
		return
	}
	if k := bound(right, -1); k >= 0 {
		c.intLimit(left, k, false, strict)
	}
	if end := c.rangeEnd(right); end.key != nil {
		if w := c.stableHeader(left); w != nil {
			c.windows = append(c.windows, windowBound{end, w})
		}
	}
	y := c.stableHeader(right)
	if i := c.stableIndex(left); i != nil {
		if y != nil {
			c.limits = append(c.limits, sliceLimit{low: i, header: y})
			if strict {
				c.indices = append(c.indices, indexFact{i, y})
			}
		} else if strict {
			// A local slice updated only by self-append cannot shrink.
			// Keep i < len(b) across growth, without assuming equality
			// or recording the old length as an upper bound.
			if n, ok := right.(*ir.UnaryExpr); ok && n.Op() == ir.OLEN && len(n.Init()) == 0 {
				if b, ok := n.X.(*ir.Name); ok && c.growing[b] != nil && !b.Addrtaken() && !c.resliced[b] {
					c.indices = append(c.indices, indexFact{i, b})
				}
			}
		}
		if j := c.stableIndex(right); j != nil {
			c.limits = append(c.limits, sliceLimit{low: i, high: j})
		}
	}
	x := c.stableHeader(left)
	rate := int64(1)
	switch {
	case x != nil && y == nil:
		y, rate = c.scaledLength(right, ir.ODIV)
	case x == nil && y != nil:
		x, rate = c.scaledLength(left, ir.OMUL)
	}
	if x != nil && y != nil && x != y {
		c.lengthOrder = append(c.lengthOrder, lengthPair{x, y, rate})
	}
}

// edgeComparisons visits the comparisons guaranteed by taking
// one edge of cond. A true conjunction and a false disjunction require
// both operands. On the opposite edges either operand can decide the
// result, so neither is sufficient proof.
func edgeComparisons(cond ir.Node, truth bool, visit func(*ir.BinaryExpr, bool)) {
	switch n := cond.(type) {
	case *ir.LogicalExpr:
		if truth && n.Op() == ir.OANDAND || !truth && n.Op() == ir.OOROR {
			edgeComparisons(n.X, truth, visit)
			edgeComparisons(n.Y, truth, visit)
		}
	case *ir.UnaryExpr:
		if n.Op() == ir.ONOT {
			edgeComparisons(n.X, !truth, visit)
		}
	case *ir.BinaryExpr:
		visit(n, truth)
	}
}

func (c *checker) edgeLengths(cond ir.Node, truth bool, use func(*ir.Name, int64)) {
	edgeComparisons(cond, truth, func(n *ir.BinaryExpr, truth bool) {
		c.compareBounds(n, truth)
		x, yes, no := lengthBounds(n)
		if x != nil && x.Type().IsString() && !c.cursors[x] && !c.stableString(x) {
			return
		}
		if x == nil {
			v, op, k := limitOperands(n)
			if buf := c.readGuards[n]; buf != nil {
				x, yes, no = lengthLimit(buf, op, k)
			} else if header := c.stableHeader(v); header != nil {
				x, yes, no = lengthLimit(header, op, k)
			} else if name, ok := n.X.(*ir.Name); ok && name.Curfn == c.fn && name.Type().IsString() && ir.IsConst(n.Y, constant.String) && ir.StringVal(n.Y) == "" && c.stableString(name) {
				x, yes, no = lengthLimit(name, n.Op(), 0)
			}
		}
		if !truth {
			yes = no
		}
		if yes > 0 {
			use(x, yes)
		}
	})
}

// Comparisons dominate only their own arm. A nested truncation
// invalidates even an incoming bound, including repeated tests of x.
func (c *checker) guardedBlock(list ir.Nodes, cond ir.Node, truth bool) ir.Nodes {
	mark := c.markBounds()
	c.edgeLengths(cond, truth, c.scopedLength)
	body := c.block(list)
	c.restoreBounds(mark)
	return body
}

func indexFits(index ir.Node, length int64) bool {
	return indexIntervals(nil).fits(index, length)
}

func (facts indexIntervals) fits(index ir.Node, length int64) bool {
	if length <= 0 {
		return false
	}
	_, high := facts.span(index)
	if high < uint64(length) {
		return true
	}
	// A conversion of a masked index preserves its range only if
	// every possible value fits in the destination integer type.
	if c, ok := index.(*ir.ConvExpr); ok && (c.Op() == ir.OCONV || c.Op() == ir.OCONVNOP) &&
		c.Type().IsInteger() && c.X.Type().IsInteger() {
		_, high = facts.span(c.X)
		return high < uint64(length) && high <= indexTypeMax(c.Type())
	}
	return false
}

func indexTypeMax(t *types.Type) uint64 {
	width := t.Size() * 8
	if !t.IsUnsigned() {
		width--
	}
	return uint64(math.MaxUint64) >> (64 - width)
}

// indexSpan bounds every possible value of an integer subscript,
// independently of the length of the object being indexed. Use an
// inclusive upper bound so MaxUint64 can represent an unknown index.
// Offset a bounded interval only if the addition cannot wrap in the
// expression's own type.
func indexSpan(index ir.Node) (low, high uint64) {
	return indexIntervals(nil).span(index)
}

// Offset a bounded operand in either direction. For k-i the largest
// input yields the smallest index. The subtraction must stay nonnegative.
func (facts indexIntervals) span(index ir.Node) (low, high uint64) {
	if x, ok := index.(*ir.Name); ok {
		if span, ok := facts[x]; ok {
			return span.lo, span.hi
		}
	}
	if i := bound(index, -1); i >= 0 {
		return uint64(i), uint64(i)
	}
	if n, ok := index.(*ir.BinaryExpr); ok {
		switch n.Op() {
		case ir.OADD:
			value, offset := n.X, bound(n.Y, -1)
			if offset < 0 {
				value, offset = n.Y, bound(n.X, -1)
			}
			if offset >= 0 {
				limit := indexTypeMax(index.Type())
				hi := facts.maximum(value)
				if hi <= limit && uint64(offset) <= limit-hi {
					return uint64(offset), hi + uint64(offset)
				}
			}
		case ir.OSUB:
			if end := bound(n.X, -1); end >= 0 {
				hi := facts.maximum(n.Y)
				if hi <= uint64(end) && uint64(end) <= indexTypeMax(index.Type()) {
					return uint64(end) - hi, uint64(end)
				}
			}
		}
	}
	return 0, facts.maximum(index)
}

// A nonnegative mask clears the sign bit. A right shift of such a
// value or of an unsigned integer further reduces its maximum.
func (facts indexIntervals) maximum(index ir.Node) uint64 {
	var shift int64
	value := index
	if n, ok := index.(*ir.BinaryExpr); ok && n.Op() == ir.ORSH {
		shift = max(0, bound(n.Y, 0))
		value = n.X
	}
	// Range keys are known at loop entry. Other named intervals are
	// collected at individual subscripts. Using them inside arithmetic
	// would make the result depend on which subscript we visited first.
	if x, ok := value.(*ir.Name); ok {
		if r, ok := x.Defn.(*ir.RangeStmt); ok && r.Key == x {
			if span, ok := facts[x]; ok {
				return span.hi >> shift
			}
		}
	}
	if n, ok := value.(*ir.BinaryExpr); ok && n.Op() == ir.OAND {
		for _, x := range []ir.Node{n.X, n.Y} {
			if mask := bound(x, -1); mask >= 0 {
				return uint64(mask) >> shift
			}
		}
	}
	t := index.Type()
	if !t.IsUnsigned() {
		return math.MaxUint64
	}
	return indexTypeMax(t) >> shift
}

// In Go a remainder has the sign of its dividend. A positive
// constant divisor alone cannot justify removing a bounds check.
// Use the existing range-key proof, which excludes all reassignments.
func (c *checker) remainderFits(index ir.Node, length int64) bool {
	mod, ok := index.(*ir.BinaryExpr)
	if !ok || mod.Op() != ir.OMOD || len(mod.Init()) != 0 || len(mod.Y.Init()) != 0 {
		return false
	}
	d := bound(mod.Y, -1)
	if d <= 0 || d > length {
		return false
	}
	if mod.X.Type().IsUnsigned() {
		return true
	}
	key, ok := mod.X.(*ir.Name)
	return ok && c.rangeBounds[key] != nil
}

func (c *checker) proveIndex(n *ir.IndexExpr) {
	var facts indexIntervals
	x, _ := n.X.(*ir.Name)
	var length int64
	switch {
	case n.X.Type().IsArray():
		length = n.X.Type().NumElem()
		// Ordering a store can introduce a temporary after the first
		// bounds pass. Recheck the saved subscript against this array,
		// independently of whether its loan overlaps another access.
		facts = c.arrayIndices
	case ir.IsConst(n.X, constant.String):
		length = int64(len(constant.StringVal(n.X.Val())))
	case c.tables.global(n.X):
		length = rowCount(c.tables[x][0])
	case x != nil:
		length = c.extents[x].length
		if i := bound(n.Index, -1); i >= length {
			length = max(length, c.impliedLength(x))
		}
	}
	// The range proof checks sums against the remaining length
	// before addition, including in unoptimized compilations.
	if (n.X.Type().IsArray() || n.X.Type().IsSlice()) && length > 0 && c.provesRange(n.Index, &ir.OwnershipRange{High: length - 1}) {
		n.SetBounded(true)
		return
	}
	if facts.fits(n.Index, length) || c.remainderFits(n.Index, length) {
		n.SetBounded(true)
		return
	}
	if x == nil {
		return
	}
	if c.strideBounded(x, n.Index) || c.reverseIndex(n.Index, x) {
		n.SetBounded(true)
		return
	}
	if sub, ok := n.Index.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB {
		// A preceding element exists for 0 < i <= len(x). A strict
		// upper bound also works for a header that only grows. A
		// non-strict bound requires the same stable length as x[:i].
		if i, ok := sub.X.(*ir.Name); ok && len(sub.Init()) == 0 && integerLiteral(sub.Y, 1) {
			if low, _ := c.integerBounds(i); low > 0 &&
				(slices.Contains(c.indices, indexFact{i, x}) || slices.Contains(c.limits, sliceLimit{low: i, header: x})) {
				n.SetBounded(true)
				return
			}
		}
		if end := c.rangeEnd(sub.X); !end.next && c.windowStart(sub, x, end) {
			n.SetBounded(true)
			return
		}
	}
	i := bound(n.Index, -1)
	if i >= 0 && i < length || fromEnd(n.Index, x, length) {
		n.SetBounded(true)
		return
	}
	// The frontend rewrites an index-only range over a fixed array
	// to a range over its constant length. A numeric bound applies
	// to any array or view with enough proven elements.
	if key, ok := n.Index.(*ir.Name); ok {
		source := c.rangeBounds[key]
		if slices.Contains(c.indices, indexFact{key, x}) && (source != nil || slices.Contains(c.indices, indexFact{key, nil})) {
			n.SetBounded(true)
			return
		}
		if source != nil && source.Type().IsInteger() && length > 0 && c.provesRange(key, &ir.OwnershipRange{High: length - 1}) {
			n.SetBounded(true)
		} else if source == x {
			n.SetBounded(true)
		} else if y, ok := source.(*ir.Name); ok && c.covers(y, x, 1) {
			n.SetBounded(true)
		}
	}
}

// A range declaration scopes the index to the body. Go's reassignment
// oracle checks writes including those in closures, multi-assignments
// and nested ranges. Keep the exact header, not just its backing owner:
// another view can be shorter. A range snapshots the original length,
// so an index does not by itself prove a bound on a resliced header.
func (c *checker) indexFacts(fn *ir.Func) {
	oracle := indexOracle(fn)
	// Snapshot mutable string headers before taking apart if and
	// loop initializers. A header assignment can temporarily be absent
	// from fn.Body while we check a later condition.
	for _, x := range fn.Dcl {
		if x.IsClosureVar() || !x.Type().IsString() {
			continue
		}
		if oracle().Reassigned(x) {
			if c.cursors == nil {
				c.cursors = make(map[*ir.Name]bool)
			}
			c.cursors[x] = stringCursor(x)
		}
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		if at, ok := n.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && at.X.Type().IsArray() && !at.X.Type().HasPointers() {
			if x, ok := at.Index.(*ir.Name); ok && x.Class == ir.PAUTO && x.Curfn == fn && !x.AutoTemp() && !x.IsClosureVar() {
				c.recordArrayIndex(x, oracle())
			}
		}
		if x := prefixTarget(n); x != nil {
			if c.resliced == nil {
				c.resliced = make(map[*ir.Name]bool)
			}
			c.resliced[x] = true
			return
		}
		r, ok := n.(*ir.RangeStmt)
		if !ok || !r.Def {
			return
		}
		key := c.arrayIndices.recordRange(fn, r, oracle())
		if key == nil {
			return
		}
		source := r.X
		if length, ok := source.(*ir.UnaryExpr); ok && length.Op() == ir.OLEN {
			source = length.X
		}
		x, ok := source.(*ir.Name)
		if bound(source, -1) <= 0 && (!ok || !x.Type().IsInteger() && !view(x.Type()) && !pointerSlice(x.Type()) && !stringList(x.Type()) && !textTable(x) && !x.Type().IsArray() && !x.Type().IsString()) {
			return
		}
		if c.rangeBounds == nil {
			c.rangeBounds = make(map[*ir.Name]ir.Node)
		}
		if x != nil && (x.Type().IsString() || x.Type().IsInteger()) &&
			(x.Addrtaken() || x.Curfn != fn || x.IsClosureVar() || oracle().Reassigned(x)) {
			return
		}
		c.rangeBounds[key] = source
	})
	// Only a truncation inside the range can invalidate the snapshot
	// while its freshly declared key is in scope.
	for key, source := range c.rangeBounds {
		if x, ok := source.(*ir.Name); ok && c.resliced[x] &&
			ir.Any(key.Defn, func(n ir.Node) bool { return prefixTarget(n) == x }) {
			delete(c.rangeBounds, key)
		}
	}
}

// Entering a range body witnesses at least one element. The index
// facts already exclude headers that can shorten during the loop.
// A second header proved at least as long is also nonempty.
func (c *checker) rangeLengths(loop *ir.RangeStmt) {
	key, ok := loop.Key.(*ir.Name)
	if !ok || key.Defn != loop {
		return
	}
	x, ok := c.rangeBounds[key].(*ir.Name)
	if !ok || x.Type().IsArray() {
		return
	}
	if x.Type().IsInteger() {
		// range snapshots its operand before the first iteration.
		// Only use the incoming upper bound, as a later comparison
		// inside the loop need not hold for the original count.
		if _, high := c.integerBounds(x); high > 0 && high < math.MaxInt64 {
			c.intLimits = append(c.intLimits, intLimit{x: key, low: 0, high: high - 1})
		}
		return
	}
	if c.tables.global(x) {
		// The immutable header keeps the literal length, including
		// holes in a keyed initializer. As for an integer range, the
		// bound is valid only while the loop key is in scope.
		if n := rowCount(c.tables[x][0]); n > 0 {
			c.intLimits = append(c.intLimits, intLimit{x: key, low: 0, high: n - 1})
		}
	} else if x.Type().IsSlice() && !c.resliced[x] {
		// Equal capacities say nothing about the number of iterations.
		// Only a fixed length on an unchanged header can bound a
		// second buffer indexed by this key.
		if n := exactSliceLength(x); n > 0 {
			c.intLimits = append(c.intLimits, intLimit{x: key, low: 0, high: n - 1})
		}
	}
	c.scopedLength(x, 1)
	for _, pair := range c.lengthOrder {
		if pair.short == x {
			c.scopedLength(pair.long, 1)
		}
	}
}

// fromEnd proves len(x)-k is an index in x. The subtraction must be
// in int, with no conversion that could wrap the length.
func fromEnd(n ir.Node, x *ir.Name, length int64) bool {
	sub, ok := n.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || len(sub.Init()) != 0 || len(sub.Y.Init()) != 0 {
		return false
	}
	size, ok := sub.X.(*ir.UnaryExpr)
	if !ok || size.Op() != ir.OLEN || size.X != x || len(size.Init()) != 0 {
		return false
	}
	k := bound(sub.Y, -1)
	return k > 0 && k <= length
}

// prefixTarget recognizes the only assignment that may shorten an
// existing slice. sliceAssign separately checks the bounds and owner.
func prefixTarget(n ir.Node) *ir.Name {
	a, ok := n.(*ir.AssignStmt)
	if !ok {
		return nil
	}
	x, ok := a.X.(*ir.Name)
	if v, slice := a.Y.(*ir.SliceExpr); slice && ok && v.X == x && (view(x.Type()) || pointerSlice(x.Type()) || x.Type().IsString()) {
		return x
	}
	return nil
}

// A backedge can reach the loop test with a shorter slice. Keep the
// capacity bound and relearn a length from the test on each iteration.
// Never kill a fact for a different header, even one sharing storage.
func (c *checker) loopLengths(loop ir.Node) {
	if len(c.resliced) == 0 {
		return
	}
	ir.Visit(loop, func(n ir.Node) {
		if x := prefixTarget(n); x != nil {
			if e := c.extents[x]; x.Class == ir.PPARAM {
				c.setExtent(x, extent{})
			} else if e.length > 0 {
				e.length = 0
				c.setExtent(x, e)
			}
		}
	})
}

// An early exit on the other arm leaves this arm's entry condition
// true at the join unless a statement on this path shortened the slice.
func (c *checker) survivingLength(x *ir.Name, length int64, arm ir.Nodes) {
	if length == 0 {
		return
	}
	if c.resliced[x] {
		for _, n := range arm {
			if ir.Any(n, func(v ir.Node) bool { return prefixTarget(v) == x }) {
				return
			}
		}
	}
	if c.depth > 1 {
		c.scopedLength(x, length)
		return
	}
	c.requireLength(x, length)
}
