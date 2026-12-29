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

// Both values are lower bounds. Replacing an allocation or advancing
// a borrowed header can reduce capacity. Calls cannot change the
// caller's header.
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

func projectionHeader(site ir.Node) *ir.Name {
	var base ir.Node
	switch n := site.(type) {
	case *ir.IndexExpr:
		base = n.X
	case *ir.SliceExpr:
		base = n.X
	}
	x, _ := base.(*ir.Name)
	return x
}

// A guard on the selector and a bound on its unique reaching source
// both describe this header. Never publish the stronger bound under
// the selector's name, since another occurrence may have other sources.
func (c *checker) projectionExtent(x *ir.Name, site ir.Node) extent {
	e := c.extents[x]
	if plan := c.joined[x]; plan != nil {
		if root := plan.origins[site]; root != nil {
			r := c.extents[root]
			e.length = max(e.length, r.length)
			e.capacity = max(e.capacity, r.capacity)
		}
	}
	return e
}

// endpointBounds combines branch guards with the same arithmetic
// intervals used for element accesses. Neither proof may narrow a
// negative or overflowing endpoint by converting it to a machine int.
func (c *checker) endpointBounds(n ir.Node, omitted int64) (int64, int64) {
	if n == nil {
		return omitted, omitted
	}
	low, high := c.expressionBounds(n)
	if lo, hi := c.arrayIndices.span(n); hi <= math.MaxInt64 {
		low = max(low, int64(lo))
		high = min(high, int64(hi))
	}
	return low, high
}

// A successful slice operation establishes facts about the new header
// even when the ordinary dynamic bounds check has to stay in place.
// The upper limit for a two-index slice is cap, not len.
func (c *checker) viewExtent(n *ir.SliceExpr) extent {
	e := c.checkWindow(n)
	if n.High == nil {
		return e
	}
	// Success implies 0 <= low <= high <= cap. In particular a nonzero
	// high endpoint must be positive, even for a signed read count. Use
	// this only for the resulting header, never to elide the check.
	high, _ := c.endpointBounds(n.High, -1)
	if high <= 0 && c.knownNonzero(n.High) {
		high = 1
	}
	if high > e.length {
		if low, last := c.endpointBounds(n.Low, 0); low >= 0 && low <= last && last < high {
			e.length = max(e.length, high-last)
			e.capacity = max(e.capacity, e.length)
		}
	}
	return e
}

func (c *checker) checkWindow(n *ir.SliceExpr) extent {
	x, _ := n.X.(*ir.Name)
	t := n.X.Type()
	var e extent
	switch {
	case ir.IsConst(n.X, constant.String):
		// Both endpoints of a string slice are limited by its byte length.
		size := int64(len(ir.StringVal(n.X)))
		e = extent{size, size}
	case t.IsArray():
		e = extent{t.NumElem(), t.NumElem()}
	case t.IsPtr() && t.Elem().IsArray():
		e = extent{t.Elem().NumElem(), t.Elem().NumElem()}
	case x != nil && (view(t) || stringList(t) || t.IsString()):
		if proof, ok := c.intervals[n]; ok {
			n.SetBounded(true)
			if proof.Visible && c.lengthWindows != nil {
				c.lengthWindows[n] = x
			}
			return extent{}
		}
		if c.boundedWindow(n, x) || c.stringWindow(n, x) {
			if c.lengthWindows != nil && t.IsSlice() {
				c.lengthWindows[n] = x
			}
			n.SetBounded(true)
			return extent{}
		}
		e = c.projectionExtent(x, n)
	default:
		return extent{}
	}
	if x != nil && (t.IsString() || t.IsSlice()) {
		// The same stable header supplies both the upper index and
		// the capacity checked by slicing. This proves the operation
		// is in bounds even without SSA. It does not prove the view
		// stays within len or authorize observing a private capacity.
		if t.IsSlice() && !x.Addrtaken() && !x.IsClosureVar() && len(n.Init()) == 0 &&
			sliceCapacity(n.High, x) && (n.Max == nil || sliceCapacity(n.Max, x)) {
			if n.Low == nil || integerLiteral(n.Low, 0) {
				n.SetBounded(true)
				return extent{e.capacity, e.capacity}
			}
			if currentLength(n.Low, x) || sliceCapacity(n.Low, x) {
				n.SetBounded(true)
				return extent{}
			}
		}
		if window, ok := endWindow(n, x, e); ok {
			n.SetBounded(true)
			return window
		}
	}
	low, last := c.endpointBounds(n.Low, 0)
	if x != nil && low < 0 {
		if e, ok := c.tables.suffix(n, x); ok {
			return e
		}
	}
	high, end := c.endpointBounds(n.High, e.length)
	limit, ceiling := c.endpointBounds(n.Max, e.capacity)
	// The actual length can exceed its known minimum. Use that
	// minimum for an explicit len only if the next endpoint is
	// necessarily at least as large.
	if currentLength(n.High, x) && (n.Max == nil || currentLength(n.Max, x)) {
		high, end = e.length, e.length
	}
	if currentLength(n.Max, x) {
		limit, ceiling = e.length, e.length
	}
	// Prove every possible endpoint fits before removing a check.
	// A visible-length proof is stronger than a capacity proof.
	upper := high >= 0 && high <= end && end <= limit && limit <= ceiling
	if upper && c.lengthWindows != nil && x != nil && t.IsSlice() && end <= e.length &&
		(n.Max == nil || ceiling <= e.length) {
		c.lengthWindows[n] = x
	}
	if upper && low >= 0 && low <= last && last <= high {
		if ceiling <= e.capacity && (n.Max == nil || n.High != nil) {
			n.SetBounded(true)
		}
		// Even when a check remains, a successful slice has at
		// least this many elements after the largest possible start.
		return extent{high - last, limit - last}
	}
	// A comparison can order two immutable endpoints even when
	// their individual intervals overlap.
	if start, ok := n.Low.(*ir.Name); ok && n.Max == nil && low >= 0 && end <= e.capacity {
		if key, ok := n.High.(*ir.Name); ok && (start == key || slices.Contains(c.limits, sliceLimit{low: start, high: key})) {
			n.SetBounded(true)
			return extent{}
		}
	}
	if window, ok := c.offsetWindow(n, e.capacity); ok {
		n.SetBounded(true)
		return window
	}
	return extent{}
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
	var present []*ir.Name
	if n == c.guardedLogic {
		for _, term := range c.termGuards {
			c.recordDerefs(term.sites)
		}
	}
	var prefix func(ir.Node)
	prefix = func(v ir.Node) {
		if m, ok := v.(*ir.LogicalExpr); ok && m.Op() == n.Op() && len(m.Init()) == 0 {
			prefix(m.X)
			prefix(m.Y)
			return
		}
		c.value(v)
		c.presentOn(v, n.Op() == ir.OANDAND, func(p *ir.Name) {
			present = append(present, p)
			c.live[p] = c.slotDepth[p]
		})
		c.edgeLengths(v, n.Op() == ir.OANDAND, c.scopedLength)
	}
	prefix(n.X)
	c.value(n.Y)
	for _, p := range present {
		delete(c.live, p)
	}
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

// A limit must be exact. For example, a test against an interval
// containing zero cannot imply a nonempty header on the unequal edge.
// The interval arithmetic accounts for the width of each operation.
func (facts indexIntervals) exactLimit(n ir.Node) int64 {
	if len(facts) == 0 || n.Type() != types.Types[types.TINT] || len(n.Init()) != 0 {
		return bound(n, -1)
	}
	if lo, hi := facts.span(n); lo == hi && hi <= math.MaxInt64 {
		return int64(lo)
	}
	return -1
}

func limitOperands(cmp *ir.BinaryExpr) (ir.Node, ir.Op, int64) {
	return indexIntervals(nil).limitOperands(cmp)
}

// limitOperands puts the constant on the right without changing
// evaluation order in the program. A negative limit gives no fact.
func (facts indexIntervals) limitOperands(cmp *ir.BinaryExpr) (ir.Node, ir.Op, int64) {
	if k := facts.exactLimit(cmp.X); k >= 0 {
		return cmp.Y, commuteComparison(cmp.Op()), k
	}
	return cmp.X, cmp.Op(), facts.exactLimit(cmp.Y)
}

// commuteComparison returns the comparison with its operands exchanged.
func commuteComparison(op ir.Op) ir.Op {
	switch op {
	case ir.OLT:
		return ir.OGT
	case ir.OLE:
		return ir.OGE
	case ir.OGT:
		return ir.OLT
	case ir.OGE:
		return ir.OLE
	}
	return op
}

// lengthBounds returns lower bounds on the true and false edges of a
// length comparison. The caller must account for every change to the
// header between this test and a use of the bound.
func lengthBounds(n ir.Node) (x *ir.Name, yes, no int64) {
	cond, ok := n.(*ir.BinaryExpr)
	if !ok {
		return nil, 0, 0
	}
	// Equality with a string literal gives its byte length on the
	// matching edge. Only a mismatch with "" proves nonemptiness.
	if (cond.Op() == ir.OEQ || cond.Op() == ir.ONE) && len(cond.Init()) == 0 {
		value, lit := cond.X, cond.Y
		if ir.IsConst(value, constant.String) {
			value, lit = lit, value
		}
		if s, ok := value.(*ir.Name); ok && s.Type().IsString() && (s.Class == ir.PPARAM || s.Class == ir.PAUTO) &&
			!s.IsClosureVar() && !s.Addrtaken() && ir.IsConst(lit, constant.String) && len(lit.Init()) == 0 {
			return lengthLimit(s, cond.Op(), int64(len(ir.StringVal(lit))))
		}
	}
	v, op, k := limitOperands(cond)
	length, ok := v.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN {
		return nil, 0, 0
	}
	x, ok = length.X.(*ir.Name)
	if !ok || !view(x.Type()) && !ownsElements(x.Type()) && !stringList(x.Type()) && !immutableTable(x) && !(x.Type().IsString() && !x.IsClosureVar()) {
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

// rate*len(short) + extra <= len(long). Rates are positive and
// offsets are nonnegative. Compare coefficients separately to avoid
// evaluating either the product or the sum in machine arithmetic.
type lengthPair struct {
	short, long *ir.Name
	rate, extra int64
}

func (c *checker) covers(short, long *ir.Name, rate int64) bool {
	return c.coversOffset(short, long, rate, 0)
}

func (c *checker) coversOffset(short, long *ir.Name, rate, extra int64) bool {
	known := func(dst *ir.Name) bool {
		for _, p := range c.lengthOrder {
			if p.short == short && p.long == dst && p.rate >= rate && p.extra >= extra {
				return true
			}
		}
		return false
	}
	if known(long) {
		return true
	}
	// A direct selection copies a whole header. A saved window can
	// be shorter, even when it has the same set of backing owners.
	plan := c.joined[long]
	if plan == nil || !plan.fixedHeaders || plan.parent != nil || len(plan.roots) == 0 {
		return false
	}
	for root := range plan.roots {
		if !known(root) {
			return false
		}
	}
	return true
}

// An index fact proves either 0 <= i (nil header) or i < len(header).
// A bounds check needs both facts in scope at the use.
type indexFact struct{ index, header *ir.Name }

func (c *checker) stableIndex(v ir.Node) *ir.Name {
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != c.fn || x.IsClosureVar() || !x.Type().IsKind(types.TINT) || c.rangeBounds[x] == nil && !slices.Contains(c.indices, indexFact{x, nil}) && !c.boundInputs.unchanged(x) {
		return nil
	}
	return x
}

// A single immutable copy of a bound can carry the same proof as
// its defining expression. The caller must still establish that every
// operand contributing to the bound is unchanged at this use.
func (c *checker) boundExpr(v ir.Node, op ir.Op) ir.Node {
	if n, ok := v.(*ir.Name); ok && n.Curfn == c.fn && n.Class == ir.PAUTO && !n.IsClosureVar() && n.Type().IsKind(types.TINT) {
		if def, ok := n.Defn.(*ir.AssignStmt); ok && def.X == n && def.Def && def.Y != nil && def.Y.Op() == op && c.boundInputs.unchanged(n) {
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
	// Use only the observed header here. collectTables separately
	// establishes literal lengths if all initialization is static.
	if c.tables.global(x) || immutableTable(x) {
		return x
	}
	if x.Type().IsString() {
		if x.Curfn == c.fn && c.stableString(x) {
			return x
		}
		return nil
	}
	if x.Curfn != c.fn || x.IsClosureVar() || !view(x.Type()) && !stringList(x.Type()) || c.resliced[x] || ir.Reassigned(x) {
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
		c.lengthOrder = append(c.lengthOrder, lengthPair{short: x, long: y, rate: rate})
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
			v, op, k := c.arrayIndices.limitOperands(n)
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
	x, _ := n.X.(*ir.Name)
	var length int64
	switch {
	case n.X.Type().IsArray():
		length = n.X.Type().NumElem()
	case ir.IsConst(n.X, constant.String):
		length = int64(len(constant.StringVal(n.X.Val())))
	case c.tables.global(n.X):
		length = rowCount(c.tables[x][0])
	case x != nil:
		length = max(c.projectionExtent(x, n).length, c.tableLengths[x])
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
	// The offset proof is independent of the header. Recheck the
	// original or saved index against the length known on this edge.
	if c.arrayIndices.fits(n.Index, length) || c.remainderFits(n.Index, length) {
		n.SetBounded(true)
		return
	}
	if x == nil {
		return
	}
	if c.strideBounded(x, n.Index) || c.reverseIndex(n.Index, x) || c.maskedIndex(x, n.Index) {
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
	if i >= 0 && i < length || c.indexFromEnd(n.Index, x, length) {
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
	var events map[ir.Node]*flowPoint
	calls := indexCalls{remaining: len(fn.Body) + len(fn.Dcl)}
	ir.VisitList(fn.Body, func(n ir.Node) {
		c.arrayIndices.recordValue(fn, n, oracle, &calls)
		if at, ok := n.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && at.RType == nil && len(at.Init()) == 0 {
			if t := at.X.Type(); t.IsArray() && !t.HasPointers() && t.NumElem() > 0 && stableOffset(at.Index) && !c.arrayIndices.fits(at.Index, t.NumElem()) {
				if events == nil {
					events = make(map[ir.Node]*flowPoint)
				}
				events[at] = nil
			}
		}
		if x := shorterHeader(n); x != nil {
			if c.resliced == nil {
				c.resliced = make(map[*ir.Name]bool)
			}
			c.resliced[x] = true
			if c.savedLengths == nil && savedLength(fn, n.(*ir.AssignStmt)) != nil {
				c.savedLengths = savedPrefixes(fn)
			}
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
		if bound(source, -1) <= 0 && (!ok || !x.Type().IsInteger() && !view(x.Type()) && !ownsElements(x.Type()) && !stringList(x.Type()) && !immutableTable(x) && !x.Type().IsArray() && !x.Type().IsString()) {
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
	// Lowering may have changed the graph since the original bounds
	// check. Re-derive regions from the current body before lending.
	if len(events) != 0 {
		if r := new(valueFlow).graph(fn, events); r != nil {
			c.arrayIndices.sites = r.selectionRanges(events, arraySelection)
		}
	}
	// Only a truncation inside the range can invalidate the snapshot
	// while its freshly declared key is in scope.
	for key, source := range c.rangeBounds {
		if x, ok := source.(*ir.Name); ok && c.resliced[x] &&
			ir.Any(key.Defn, func(n ir.Node) bool { return shorterHeader(n) == x }) {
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

// indexFromEnd proves that the distance subtracted from the current
// length is in [1, minimum]. Charge each nonnegative term against the
// remaining length so neither the index nor the proof can overflow.
func (c *checker) indexFromEnd(n ir.Node, x *ir.Name, minimum int64) bool {
	positive := false
	for !currentLength(n, x) {
		sub, ok := n.(*ir.BinaryExpr)
		if !ok || sub.Op() != ir.OSUB || sub.Type() != types.Types[types.TINT] || len(sub.Init()) != 0 || len(sub.Y.Init()) != 0 {
			return false
		}
		low, high := c.expressionBounds(sub.Y)
		if low < 0 || low > high || high > minimum {
			return false
		}
		positive = positive || low > 0
		minimum -= high
		n = sub.X
	}
	return positive
}

// fromEnd proves len(x)-k is an index in x. The subtraction must be
// in int, with no conversion that could wrap the length.
func fromEnd(n ir.Node, x *ir.Name, length int64) bool {
	k := endOffset(n, x)
	return k > 0 && k <= length
}

// endOffset returns k for len(x)-k, or a negative value otherwise.
// Treat len(x) itself as offset zero, a valid endpoint but never an index.
func endOffset(n ir.Node, x *ir.Name) int64 {
	if currentLength(n, x) {
		return 0
	}
	sub, ok := n.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || len(sub.Init()) != 0 || len(sub.Y.Init()) != 0 || !currentLength(sub.X, x) {
		return -1
	}
	return bound(sub.Y, -1)
}

// A prefix can shorten the slice. Replacing its allocation can also
// reduce capacity. Recognize both before and after rewriting a move.
func shorterHeader(n ir.Node) *ir.Name {
	if as, ok := n.(*ir.AssignStmt); ok && !as.Def {
		x, _ := as.X.(*ir.Name)
		// Direct header replacements include borrowed and named slices
		// even when no allocation record moves.
		_, direct := as.Y.(*ir.Name)
		_, window := as.Y.(*ir.SliceExpr)
		if (direct || window) && x != nil && x.Type() != nil && view(x.Type()) ||
			sliceStoreSource(as) != nil || sliceMoveCall(as) != nil {
			return x
		}
	}
	return prefixTarget(n)
}

// prefixTarget recognizes a slice of the same header.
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
// capacity bound only for a prefix of the same local allocation.
// Never kill a fact for a different header, even one sharing storage.
func (c *checker) loopLengths(loop ir.Node) {
	if len(c.resliced) == 0 {
		return
	}
	ir.Visit(loop, func(n ir.Node) {
		if x := shorterHeader(n); x != nil {
			if plan := c.joined[x]; plan != nil {
				c.setExtent(x, plan.minimum)
			} else if c.reborrows[x].root != nil {
				// A suffix can reduce both length and capacity on a backedge.
				c.setExtent(x, extent{})
			} else if e := c.extents[x]; x.Class == ir.PPARAM || prefixTarget(n) == nil {
				c.setExtent(x, c.moveLengths.extent(x))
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
			if ir.Any(n, func(v ir.Node) bool { return shorterHeader(v) == x }) {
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

// headerOrder knows the invariant 0 <= len(s) <= cap(s) for a single
// slice. Require two pure reads of the very same header. A comparison
// of two calls, even calls of the same function, has no such guarantee.
func headerOrder(cond ir.Node) (bool, bool) {
	n, ok := cond.(*ir.BinaryExpr)
	if !ok || len(n.Init()) != 0 {
		return false, false
	}
	a, ok := n.X.(*ir.UnaryExpr)
	if !ok || len(a.Init()) != 0 || a.Op() != ir.OLEN && a.Op() != ir.OCAP {
		return false, false
	}
	b, ok := n.Y.(*ir.UnaryExpr)
	if !ok || len(b.Init()) != 0 || b.Op() != ir.OLEN && b.Op() != ir.OCAP || a.X != b.X {
		return false, false
	}
	x, ok := a.X.(*ir.Name)
	if !ok || !x.Type().IsSlice() || len(x.Init()) != 0 {
		return false, false
	}
	switch n.Op() {
	case ir.OGT, ir.OLE:
		return n.Op() == ir.OLE, a.Op() == ir.OLEN || b.Op() == ir.OCAP
	case ir.OLT, ir.OGE:
		return n.Op() == ir.OGE, a.Op() == ir.OCAP || b.Op() == ir.OLEN
	case ir.OEQ, ir.ONE:
		return n.Op() == ir.OEQ, a.Op() == b.Op()
	}
	return false, false
}

// Clearing bits of a nonnegative index can only decrease it. Setting
// or toggling bits also stays within the table if those bits select
// within a power-of-two group and the final group is complete. A lower
// bound on the length is insufficient for this alignment test.
func (c *checker) maskedIndex(x *ir.Name, index ir.Node) bool {
	op, ok := index.(*ir.BinaryExpr)
	if !ok || len(op.Init()) != 0 || op.Op() != ir.OANDNOT && op.Op() != ir.OOR && op.Op() != ir.OXOR {
		return false
	}
	i, ok := op.X.(*ir.Name)
	if !ok || !slices.Contains(c.indices, indexFact{i, nil}) || !slices.Contains(c.indices, indexFact{i, x}) {
		return false
	}
	if op.Op() == ir.OANDNOT {
		return true
	}
	mask := bound(op.Y, -1)
	if mask < 0 || !c.tables.global(x) {
		return false
	}
	length := rowCount(c.tables[x][0])
	return mask < length&-length
}

// loopAppends is called only for loops that execute at least once.
// A direct append before the first possible jump establishes a minimum
// length on every exit. The header must remain private and can only grow,
// including on subsequent iterations and in the post statement.
func (c *checker) loopAppends(loop ir.Node) {
	var body ir.Nodes
	switch l := loop.(type) {
	case *ir.ForStmt:
		body = l.Body
	case *ir.RangeStmt:
		body = l.Body
	}
	var grown ir.NameSet
	for _, stmt := range body {
		if ir.Any(stmt, func(n ir.Node) bool {
			return n.Op() == ir.OBREAK || n.Op() == ir.OCONTINUE || n.Op() == ir.OGOTO
		}) {
			break
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || c.live[x] != c.depth || c.growing[x] == nil || !selfAppend(as, x) {
			continue
		}
		app := as.Y.(*ir.CallExpr)
		if !app.IsDDD && len(app.Args) > 1 && typecheck.Target.OwnershipAppends[app] == c.growing[x] {
			grown.Add(x)
		}
	}
	if len(grown) == 0 {
		return
	}
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		x, ok := n.(*ir.Name)
		if !ok {
			return w.children(n)
		}
		if !grown.Has(x) {
			return false
		}
		switch p := w.parent.(type) {
		case *ir.AssignStmt:
			if selfAppend(p, x) {
				return false
			}
		case *ir.CallExpr:
			if as, ok := w.grand.(*ir.AssignStmt); ok && as.Y == p && selfAppend(as, x) {
				return false
			}
		case *ir.UnaryExpr:
			if p.Op() == ir.OLEN || p.Op() == ir.OCAP {
				return false
			}
		}
		delete(grown, x)
		return len(grown) == 0
	}
	w.children(loop)
	for x := range grown {
		c.requireLength(x, 1)
	}
}
