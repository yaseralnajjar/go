// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"go/constant"
	"math"
	"slices"
)

// Only these binary arithmetic operations are total for every
// pair of integers. A divisor or a shift count needs a separate proof.
func nonTrappingArithmetic(op ir.Op) bool {
	switch op {
	case ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OANDNOT, ir.OOR, ir.OXOR:
		return true
	}
	return false
}

func arithmetic(op ir.Op) bool {
	switch op {
	case ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		return true
	}
	return false
}

func (c *checker) value(v ir.Node) {
	if len(v.Init()) != 0 && resultCallInit(v) != nil {
		reject(v, "multiple results must be assigned before use")
		return
	}
	if len(v.Init()) != 0 || v.Type() == nil || !copyValue(v.Type()) {
		reject(v, "expected a scalar value")
		return
	}
	if cpuFeature(v) {
		return
	}
	if field, ok := v.(*ir.SelectorExpr); ok && c.readRowField(field) {
		return
	}
	if v.Type().IsString() {
		c.stringValue(v)
		return
	}
	if n, ok := v.(*ir.IndexExpr); ok && n.Op() == ir.OINDEX && n.X.Type().IsString() {
		c.value(n.X)
		c.value(n.Index)
		c.proveIndex(n)
		return
	}
	switch v.Op() {
	case ir.OLITERAL:
	case ir.ONAME, ir.ODEREF, ir.ODOT, ir.ODOTPTR, ir.OINDEX:
		if !c.readTable(v) && c.tables.field(v) == nil {
			c.place(v)
		}
	case ir.OINDEXMAP:
		c.mapIndex(v.(*ir.IndexExpr))
	case ir.OCALLFUNC:
		c.call(v.(*ir.CallExpr), false)
	case ir.OMIN, ir.OMAX:
		// Unlike && and ||, min and max evaluate every operand. A
		// string result can carry a loan and is checked separately.
		for _, arg := range v.(*ir.CallExpr).Args {
			c.value(arg)
		}
	case ir.OCOPY:
		c.copySlice(v.(*ir.BinaryExpr))
	case ir.OLEN, ir.OCAP:
		x := v.(*ir.UnaryExpr).X
		if x.Type().IsString() && v.Op() == ir.OLEN {
			c.value(x)
		} else if immutableTable(x) {
			return
		} else if stringList(x.Type()) {
			c.owner(x)
		} else if x.Type().IsChan() {
			c.channelQuery(v, x)
		} else if v.Op() == ir.OLEN && x.Type().IsMap() {
			c.localMap(x)
		} else if c.tables.global(x) || c.pointerSliceOwner(x) != nil || c.rowOwner(x) != nil || v.Op() == ir.OLEN && c.rowRead(x) {
			return
		} else if view(x.Type()) {
			c.borrow(x)
		} else {
			reject(v, "unsupported length operand")
		}
	case ir.OCONV, ir.OCONVNOP:
		c.value(v.(*ir.ConvExpr).X)
	case ir.ONEG, ir.ONOT, ir.OBITNOT, ir.OPLUS:
		c.value(v.(*ir.UnaryExpr).X)
	case ir.OANDAND, ir.OOROR:
		c.logical(v.(*ir.LogicalExpr))
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE,
		ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		n := v.(*ir.BinaryExpr)
		if n.Op().IsCmp() && c.compareAddresses(n) {
			return
		}
		if (n.X.Op() == ir.OBYTES2STR || n.Y.Op() == ir.OBYTES2STR) && byteViewComparison(n) {
			for i, arg := range []ir.Node{n.X, n.Y} {
				if arg.Op() == ir.OBYTES2STR {
					c.byteView(n, i, arg.(*ir.ConvExpr))
				} else {
					c.value(arg)
				}
			}
			return
		}
		if n.Op() == ir.OEQ || n.Op() == ir.ONE {
			if c.testLookup(n) || c.errorProjection(n) || c.recordIdentity(n.X, n.Y) || c.recordIdentity(n.Y, n.X) {
				return
			}
			if p := nilTest(n); p != nil {
				if !c.nullable.Has(p) {
					reject(n, "nil test requires a local pointer with no transfers or aliases")
				}
				return
			}
			if smallAggregate(n.X.Type()) && smallAggregate(n.Y.Type()) {
				c.copyOperand(n.X)
				c.copyOperand(n.Y)
				return
			}
			if ir.IsNil(n.Y) && len(n.Y.Init()) == 0 && BorrowableMapType(n.X.Type()) {
				c.localMap(n.X)
				return
			}
			if ir.IsNil(n.X) && len(n.X.Init()) == 0 && BorrowableMapType(n.Y.Type()) {
				c.localMap(n.Y)
				return
			}
			if ir.IsNil(n.Y) && stringList(n.X.Type()) {
				c.owner(n.X)
				return
			}
			if ir.IsNil(n.X) && stringList(n.Y.Type()) {
				c.owner(n.Y)
				return
			}
			if ir.IsNil(n.Y) && view(n.X.Type()) {
				c.borrow(n.X)
				return
			}
			if ir.IsNil(n.X) && view(n.Y.Type()) {
				c.borrow(n.Y)
				return
			}
		}
		c.value(n.X)
		c.value(n.Y)
		if len(c.tables) != 0 {
			c.tables.checkColumn(n)
		}
		if n.Op() == ir.ODIV || n.Op() == ir.OMOD {
			if c.knownNonzero(n.Y) {
				n.SetBounded(true)
			} else if x, ok := divisorSource(n.Y).(*ir.Name); ok && x.Type().IsInteger() && x.Curfn == c.fn && (x.Class == ir.PPARAM || x.Class == ir.PAUTO) && !x.IsClosureVar() && !x.Addrtaken() {
				c.divisors = append(c.divisors, presenceRead{site: n, name: x})
			}
		}
		n.Y = c.shiftCount(n.Op(), n.Y)
	default:
		reject(v, "unsupported expression "+v.Op().String())
	}
}

func (c *checker) owner(v ir.Node) loan { return c.ownerAt(v, v) }

func (c *checker) ownerAt(v, at ir.Node) loan {
	if p, ok := v.(*ir.Name); ok {
		if c.live[p] != 0 || staticRecord(p) {
			return whole(p)
		}
		if c.nullable.Has(p) {
			reject(at, "pointer binding may be nil; test the pointer before dereferencing it")
			return loan{}
		}
		if conflict, failed := c.conflicts[p]; failed && conflict.at == nil {
			return loan{} // the binding already diagnosed the conflicting access
		}
	}
	reject(at, "expected a live owner or borrowed parameter")
	return loan{}
}

// A loan covers bytes within [lo, hi) of one root. When a projection cannot be
// resolved statically, hi is negative and the loan covers the entire root.
type loan struct {
	root     *ir.Name
	lo, hi   int64
	ranged   bool // the base may be any of several elements in this interval
	viaRelay bool // the pointer supplying this range was returned by a call
	ir.OwnershipPattern
}

func whole(p *ir.Name) loan {
	t := p.Type()
	if t.IsPtr() {
		t = t.Elem()
	}
	l := loan{root: p.Canonical()}
	if t.IsSlice() {
		// Coordinates are relative to the beginning of this slice. Its
		// actual capacity is checked by the usual Go bounds checks.
		l.hi = math.MaxInt64
	} else {
		l.hi = t.Size()
		if l.hi == 0 {
			return l.unknown()
		}
	}
	return l
}

func (l loan) unknown() loan {
	l.lo, l.hi = 0, -1
	l.OwnershipPattern = ir.OwnershipPattern{}
	return l
}

// elements narrows a loan to [first, limit) elements. Check the bounds
// before multiplying so even an oversized constant cannot wrap an offset.
func (l loan) elements(first, limit, width int64) loan {
	if l.ranged {
		return l
	}
	if l.hi < 0 || width <= 0 || first < 0 || first > limit || limit > (l.hi-l.lo)/width {
		return l.unknown()
	}
	l.lo, l.hi = l.lo+first*width, l.lo+limit*width
	return l
}

// An index may select any element of the interval. Keep that entire
// set on further projections instead of treating its first element as
// a stable base. An index proof never implies an in-bounds access.
func (l loan) indexed(index ir.Node, width int64) loan {
	lo, hi := indexSpan(index)
	return l.indexedRange(lo, hi, width)
}

func (l loan) indexedRange(lo, hi uint64, width int64) loan {
	if lo > hi || hi >= math.MaxInt64 {
		return l.unknown()
	}
	l = l.elements(int64(lo), int64(hi)+1, width)
	l.ranged = l.ranged || lo != hi
	return l
}

func (l loan) field(n *ir.SelectorExpr) loan {
	size := n.Type().Size()
	if l.ranged {
		// Project the same field in every possible record. An
		// earlier unknown projection may have widened the loan.
		if n.Op() != ir.ODOT || size <= 0 {
			return l
		}
		return l.project(n.X.Type().Size(), n.Offset(), n.Offset()+size, size, 0)
	}
	if l.hi < 0 || size == 0 {
		return l.unknown()
	}
	start := l.lo + n.Offset()
	l.lo, l.hi = start, start+size
	return l
}

// Read the feature value directly. No location or pointer can be
// borrowed from these tables, including during initialization.
func cpuStorage(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Sym().Pkg != nil && x.Sym().Pkg.Path == "internal/cpu"
}

func cpuFeature(n ir.Node) bool {
	switch x := n.(type) {
	case *ir.Name:
		return cpuStorage(x) && !x.Addrtaken() && x.Sym().Name == "CacheLineSize" && x.Type().IsUintptr()
	case *ir.SelectorExpr:
		v, ok := x.X.(*ir.Name)
		return x.Op() == ir.ODOT && ok && cpuStorage(v) && !v.Addrtaken() && objabi.OwnershipCPURecord(v.Sym().Name) &&
			!v.Type().HasPointers() && x.Type() == types.Types[types.TBOOL]
	}
	return false
}

// Package state can cross a call boundary by value. An address would
// conceal aliases from the callee, including through another package.
// Workers require a separate synchronization proof in UsesPackageState.
func packageStorage(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && !x.Addrtaken() && x.Sym().Linkname == "" &&
		(x.Sym().Pkg == types.LocalPkg || types.IsExported(x.Sym().Name))
}

func packageValue(x *ir.Name) bool {
	return packageStorage(x) && (scalar(x.Type()) || packageAggregate(x))
}

// Joined worker storage is mutable, unlike a private package table.
// Only a compiler-generated publication can establish this identity.
func sharedStorage(x *ir.Name) bool {
	pkg := typecheck.Target
	return pkg != nil && pkg.PackageOwnership != nil && pkg.OwnershipSharedStorage.Has(x)
}

// Exported arrays and records need a link-time check for importer writes.
func packageAggregate(x *ir.Name) bool {
	t := x.Type()
	if sharedStorage(x) {
		return sharedField(t)
	}
	return (t.IsStruct() || t.IsArray() && types.IsExported(x.Sym().Name)) && packageField(t)
}

// Require scalar leaves throughout, excluding nested synchronization
// cells and zero-size fields such as noCopy.
func packageField(t *types.Type) bool {
	if scalar(t) {
		return true
	}
	return smallAggregate(t) && sharedField(t)
}

// A joined value is copied between the entry frame and one guarded
// cell. It never traverses a call ABI. Limit its size like an explicit
// local and leave aggregate frame accounting to escape and the linker.
func sharedField(t *types.Type) bool {
	if scalar(t) {
		return true
	}
	if !t.IsArray() && !t.IsStruct() || t.HasPointers() || t.Size() <= 0 || t.Size() > ir.MaxStackVarSize {
		return false
	}
	if t.IsArray() {
		return sharedField(t.Elem())
	}
	if syncLeaf(t) {
		return false
	}
	for _, f := range t.Fields() {
		if !sharedField(f.Type) {
			return false
		}
	}
	return true
}

// place checks an addressable expression. The linker rejects any remaining
// bounds-panic calls after SSA optimization.
func (c *checker) place(v ir.Node) loan {
	l := c.projection(v)
	// Intermediate projections may traverse embedded aggregates, but
	// only scalar fields may be exposed from a record with zero links.
	if l.root != nil && (stackRecord(l.root.Type()) || recordReceiver(l.root.Type())) && !scalar(v.Type()) {
		reject(v, "record access requires a scalar projection")
		return loan{}
	}
	return l
}

func (c *checker) projection(v ir.Node) loan {
	if len(v.Init()) != 0 {
		reject(v, "unsupported location initializer")
		return loan{}
	}
	switch n := v.(type) {
	case *ir.Name:
		if ir.IsBlank(n) {
			return loan{}
		}
		if cpuStorage(n) {
			reject(v, "CPU feature storage is read-only")
			return loan{}
		}
		if stackRecord(n.Type()) && c.live[n] > 0 || packageValue(n) || n.IsClosureVar() && ValueCapture(n.Type()) ||
			(n.Class == ir.PAUTO || n.Class == ir.PPARAM || n.Class == ir.PPARAMOUT) && plain(n.Type()) {
			return whole(n)
		}
	case *ir.CallExpr:
		// Fields and elements of a returned aggregate are copies.
		// Go does not allow taking their address or writing through them.
		if n.Op() == ir.OCALLFUNC && smallAggregate(n.Type()) {
			c.call(n, false)
			return loan{}
		}
	case *ir.StarExpr:
		if p := c.checkedDeref[n]; p != nil && n.X == p {
			delete(c.checkedDeref, n)
			return whole(p)
		}
		return c.borrow(n.X)
	case *ir.SelectorExpr:
		switch n.Op() {
		case ir.ODOT:
			return c.projection(n.X).field(n)
		case ir.ODOTPTR:
			return c.borrow(n.X).field(n)
		}
	case *ir.IndexExpr:
		// A map read produces a copy. Go permits further field and
		// element reads but no writes or addresses through this value.
		if n.Op() == ir.OINDEXMAP && aggregateWord(n.Type()) {
			c.mapIndex(n)
			return loan{}
		}
		c.value(n.Index)
		var l loan
		if n.X.Type().IsArray() {
			l = c.projection(n.X)
		} else if view(n.X.Type()) {
			l = c.borrow(n.X)
		} else {
			break
		}
		c.proveIndex(n)
		if n.X.Type().IsArray() {
			return c.arrayIndices.access(l, n)
		}
		return l.indexed(n.Index, n.Type().Size())
	}
	reject(v, "unsupported storage location "+v.Op().String())
	return loan{}
}

// A positional literal and a pack built by typecheck.MakeDotArgs both
// provide a private backing array for a call, append or range. Scalar
// elements carry no aliases, and no operand can retain a slice header.
func (c *checker) temporarySlice(a ir.Node, deferred bool) bool {
	if !view(a.Type()) || !scalar(a.Type().Elem()) {
		return false
	}
	if a.Op() == ir.ONIL && len(a.Init()) == 0 {
		return true // zero arguments and nil... have the same Go semantics
	}
	lit, ok := a.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSLICELIT {
		return false
	}
	if deferred || len(lit.Init()) != 0 || lit.Len != int64(len(lit.List)) {
		reject(lit, "temporary slice requires an immediate call, append or range with positional scalar values")
		return true
	}
	elem := lit.Type().Elem()
	if lit.Len > int64(objabi.StackNosplit(false))/elem.Size() {
		reject(lit, "slice argument pack exceeds the nosplit stack budget")
		return true
	}
	for _, v := range lit.List {
		if v.Op() == ir.OKEY {
			reject(v, "temporary slice requires positional scalar values")
			return true
		}
		c.value(v)
	}
	return true
}

func (c *checker) call(n *ir.CallExpr, deferred bool) loan {
	if !deferred {
		switch name := borrowRuntimeCall(n); name {
		case "ownershipDeadline", "ownershipLocalCause":
			if clockCall(n, name) {
				for _, arg := range n.Args {
					c.value(arg)
				}
				return loan{}
			}
		case "ownershipSignalLink":
			if p, q := signalLink(c.fn, n); p != nil && c.shared[p] && c.shared[q] {
				return loan{}
			}
		case "ownershipTimerClaim", "ownershipTimerWait", "ownershipSignalDeadline", "ownershipSignalCause", "ownershipChildCause":
			if ch := callbackChannel(c.fn, n, name); ch != nil && c.shared[ch] {
				if name == "ownershipSignalDeadline" || name == "ownershipChildCause" {
					c.value(n.Args[1])
					c.value(n.Args[2])
				}
				return loan{}
			}
		}
		if slot := c.changeTimer(n); slot != nil {
			if c.timers.changes == nil {
				c.timers.changes = make(map[*ir.CallExpr]*ir.Name)
			}
			c.timers.changes[n] = slot
			return loan{}
		}
	}
	if ownsString(directTarget(n)) {
		reject(n, "an owned string result requires a defining local assignment")
		return loan{}
	}
	if n.Type() != nil && n.Type().IsSlice() {
		reject(n, "a returned slice needs a defining local assignment")
		return loan{}
	}
	if n.Type() != nil && n.Type().IsFuncArgStruct() {
		reject(n, "multiple results must be assigned to scalar variables")
		return loan{}
	}
	return c.checkedCall(n, deferred)
}

func (c *checker) checkedCall(n *ir.CallExpr, deferred bool) (result loan) {
	if n.Op() != ir.OCALLFUNC {
		reject(n, "calls must target a checked function directly")
		return
	}
	seen := make(map[*ir.Name][]argument)
	var fn *ir.Func
	var stored *ir.OwnershipClosure
	target := n.Fun
	if name, ok := target.(*ir.Name); ok {
		if p := c.stored[name]; p != nil {
			if deferred {
				reject(n, "stored local closure cannot be deferred")
				return
			}
			target = p.Literal
			stored = p
		}
	}
	// A direct method expression includes its receiver at argument zero.
	// Resolve it before the common loan and overlap checks. Borrowing methods
	// carry their read-only facts in the receiver type extension.
	method := false
	switch f := target.(type) {
	case *ir.SelectorExpr:
		if f.Op() == ir.OMETHEXPR {
			fn = c.methodTarget(n, f, deferred)
			if fn == nil {
				return
			}
			method = true
		}
	case *ir.ClosureExpr:
		fn = f.Func
		for _, captured := range fn.ClosureVars {
			root := captured.Outer
			if pointer(root.Type()) || view(root.Type()) {
				c.ownerAt(root, n)
			}
			l := whole(root)
			if stored != nil && stored.Captures != nil && pointer(root.Type()) {
				seen[l.root] = append(seen[l.root], argument{loan: l, at: f, readOnly: true})
				continue
			}
			seen[l.root] = append(seen[l.root], argument{loan: l, at: f})
			c.effects.pass(l.root, nil)
		}
	case *ir.Name:
		if f.Class == ir.PFUNC && (c.functions[f.Func] || f.Sym().Pkg.Direct || transitiveTemplateTarget(c.fn, f.Func) || replayedTemplateCall(typecheck.Target, n, f.Func) || c.effects.encoders.valid(n, f.Func)) {
			fn = f.Func
		}
	}
	if fn == nil {
		reject(n, "calls must target a checked function directly")
		return
	}
	c.descriptorBounds(n, fn)
	summary, certified := typecheck.Target.OwnershipSummaries[fn]
	if summary.Result == fieldResult {
		reject(n, "a returned field requires a borrow of a live owner")
		return
	}
	if guardedLookup(fn) && c.effects.lookups[n].stmt == nil {
		reject(n, "frozen table lookup requires a guarded direct call")
		return
	}
	if summary.ErrorResult {
		valid := loweredErrorCall(fn.Type())
		tuple := n.Type() == n.Fun.Type().ResultsTuple()
		if summary.Unwinds || typecheck.Target.OwnershipCancel[fn] {
			if summary.Unwinds && staticErrorSignal(fn, summary) {
				// The value guard appends its failure slot only after
				// checking all arguments and result temporaries.
				valid = failureBit(fn.Type())
				tuple = pendingSignalTuple(n, fn.Type())
			} else {
				valid = sliceSignal(fn) && failureBit(fn.Type())
			}
		}
		if !valid || !tuple || !slices.Equal(n.Fun.Type().Results(), fn.Type().Results()) {
			reject(n, "missing error result conversion for "+fn.Sym().Name)
			return
		}
	}
	if summary.Unwinds && c.signals[fn] == nil {
		reject(n, "missing failure propagation plan for "+fn.Sym().Name)
		return
	}
	if summary.Stride != 0 {
		c.checkStride(n, fn, summary.Stride, deferred)
	}
	if summary.MinLength != 0 {
		c.checkPrefix(n, fn, summary.MinLength, deferred)
	}
	if plan := c.effects.indices[fn]; plan != nil && !deferred && plan.interval.Param < len(n.Args) {
		arg := n.Args[plan.interval.Param]
		if c.provesRange(arg, &plan.interval) {
			plan.calls[n] = arg
		}
	}
	if r := summary.IntRange; r != nil {
		c.checkRange(n, fn, r, deferred)
	}
	if summary.Result == viewResult {
		if summary.View.Window != [2]int{} {
			c.checkInterval(n, fn, summary.View, deferred)
		}
		c.checkViewCall(n, summary.View)
	}
	if !c.functions[fn] && !certified {
		reject(n, "missing ownership summary for "+fn.Sym().Name)
		return
	}
	if !method && fn.Sym().Pkg != nil && fn.Sym().Pkg.Path == "sync/atomic" && types.IsExported(fn.Sym().Name) &&
		(!ir.IsIntrinsicSym(fn.Sym()) || !atomicSignature(fn.Sym().Name, fn.Type())) {
		reject(n, "sync/atomic requires an integer atomic intrinsic")
		return
	}
	if fn.Type().IsVariadic() && !n.IsDDD {
		reject(n, "variadic calls require a checked slice argument")
		return
	}
	var byteViews bool
	var relays relayRoots
	carrier, relay := resultParam(fn)
	for i, a := range n.Args {
		if a.Type() != nil && a.Type().IsChan() {
			reject(a, "channel arguments require a direct worker launch or a single worker call on immutable captures")
			return
		}
		// Unified IR passes a read-only type dictionary in a hidden first
		// argument. Its symbols and formal name cannot be spelled in Go.
		if i == 0 && fn.Type().HasShape() && fn.Type().NumParams() > 0 &&
			fn.Type().Param(0).Sym != nil && fn.Type().Param(0).Sym.Name == typecheck.LocalDictName {
			if !c.dictionaryArg(n, fn, a) {
				reject(a, "invalid hidden generic dictionary argument")
			}
			continue
		}
		if len(c.tables) != 0 && summary.Frozen && i < len(fn.Type().RecvParams()) {
			p, _ := fn.Type().RecvParams()[i].Nname.(*ir.Name)
			if c.tables.argument(p, a, deferred) {
				continue
			}
		}
		if !deferred && c.tables.global(a) && c.lendTable(a.(*ir.Name), fn, i) {
			continue
		}
		if a.Op() == ir.OSTR2BYTES {
			if deferred || method || stored != nil || !c.lendStringBytes(n, i, a.(*ir.ConvExpr)) {
				reject(a, "temporary byte slice requires an immediate read-only call")
			}
			continue
		}
		if a.Op() == ir.OBYTES2STR {
			if !byteViews {
				if deferred || !byteViewCall(n) {
					reject(a, "temporary byte string requires an immediate call with immutable arguments")
					return
				}
				byteViews = true
			}
			c.byteView(n, i, a.(*ir.ConvExpr))
			continue
		}
		// An array or struct argument is copied before the call.
		// Only a pointer-free value can be copied this way.
		if method && i == 0 && emptyReceiver(a) {
			continue
		}
		if smallAggregate(a.Type()) || EmptyStruct(a.Type()) {
			c.copyOperand(a)
			continue
		}
		if method && i == 0 && plain(a.Type()) && !scalar(a.Type()) {
			if !c.plainLiteral(a) {
				c.place(a)
			}
			continue
		}
		if stringList(a.Type()) {
			c.listArgument(n, fn, i, deferred)
			continue
		}
		if !a.Type().IsPtr() && !view(a.Type()) && !a.Type().IsMap() {
			c.value(a)
			continue
		}
		// An omitted kernel record has no owner and cannot alias a
		// live argument. No ordinary Go pointer parameter gets this rule.
		if a.Type().IsPtr() && ir.IsNil(a) && len(a.Init()) == 0 && descriptorOperation(fn) {
			continue
		}
		if !deferred && a.Type().IsPtr() && c.temporaryPointer(n, fn, i, a) {
			continue
		}
		if (summary.Result != viewResult || i != summary.View.Source) && c.temporarySlice(a, deferred) {
			continue
		}
		if method && i == 0 && !deferred {
			if x, _ := syncReceiver(n); x != nil && x.Class == ir.PEXTERN {
				continue // auditMutexes and auditAtomics check all uses
			}
		}
		if i == 0 && !deferred && atomicAddress(n, a) != nil {
			continue
		}
		var l loan
		if x := c.tables.recordAddress(a); x != nil && !deferred {
			l = whole(x)
		} else if x := tableArgument(n, a, false); x != nil && !deferred {
			if s, ok := a.(*ir.SliceExpr); ok {
				s.SetBounded(true)
			}
			n.NoInline = true
			l = whole(x)
		} else if a.Type().IsMap() {
			l = c.mapArgument(n, fn, i, deferred)
			if typecheck.Target.OwnershipNilMaps[l.root] {
				seen[l.root] = append(seen[l.root], argument{loan: l, at: a, readOnly: true})
			}
			// Model the cursor as another shared use for the duration of
			// the call. A write, even through a forwarding helper, would
			// invalidate the cursor and any borrowed string key.
			for _, loop := range c.loops {
				if l.root != nil && loop.rangeRoot == l.root {
					seen[l.root] = append(seen[l.root], argument{loan: l, at: a, readOnly: true})
					break
				}
			}
		} else if method && i == 0 && recordReceiver(a.Type()) || !deferred && borrowedRecord(a.Type()) {
			l = c.recordLoan(a)
		} else {
			l = c.borrowAt(a, n)
		}
		if l.root == nil {
			continue
		}
		if deferred {
			c.pinDeferred(i-c.late[n], a, l)
		}
		if len(n.Args) > 1 && l.viaRelay {
			relays.add(l.root, i)
		}
		if relay && i == carrier {
			result = l
			result.viaRelay = true
			c.effects.pass(l.root, nil)
			seen[l.root] = append(seen[l.root], argument{loan: l, at: a})
			continue
		}
		arg := argument{loan: l, at: a}
		if method && i == 0 && len(summary.ReceiverFields) != 0 && types.Identical(a.Type(), fn.Type().Recv().Type) {
			arg.fields = summary.ReceiverFields
		}
		// A certified imported borrow cannot introduce a write into a
		// wrapper. Keep it in the overlap check against other arguments.
		// A returned view keeps the source live. Its separate effect
		// describes only the access during this call. Later writes
		// through the result use the original root.
		if !c.functions[fn] && (readsParam(summary.ReadOnly, i) || i == summary.View.Source && summary.Result == viewResult && !summary.WritesView) {
			arg.readOnly = true
			c.effects.bindBorrow(n, fn, i, arg, len(c.joined) != 0)
			seen[l.root] = append(seen[l.root], arg)
			continue
		}
		var param *ir.Name
		if params := fn.Type().RecvParams(); c.functions[fn] && i < len(params) {
			if p, ok := params[i].Nname.(*ir.Name); ok && p.Curfn == fn && p.Class == ir.PPARAM {
				param = p
			}
		}
		c.effects.pass(l.root, param)
		arg.param = param
		c.effects.bindBorrow(n, fn, i, arg, len(c.joined) != 0)
		seen[l.root] = append(seen[l.root], arg)
	}
	if !deferred && fn.Type().HasShape() && c.functions[fn] {
		c.recordGenericRead(n, fn)
	}
	if relay && result.root == nil {
		reject(n, "pointer relay requires an argument with live storage")
	}
	relays.check(n, c.borrowRoots)
	for _, group := range seen {
		if len(group) > 1 {
			g := argumentGroup{args: group, order: c.orders[n]}
			for i := range group {
				// Explicit pointer arguments save the selected address at
				// registration. Lifted captures are read at replay instead.
				if !deferred || c.late[n] == 0 {
					group[i].cells = c.argumentCells(group[i])
				}
				if deferred {
					continue
				}
				group[i].partition = c.slicePartition(group[i].at)
				if group[i].partition.header != nil && g.limits == nil {
					g.limits = slices.Clone(c.limits)
				}
			}
			c.effects.groups = append(c.effects.groups, g)
		}
	}
	return result
}

// A slice borrow includes its capacity because the callee can reslice it.
func (c *checker) borrow(a ir.Node) loan { return c.borrowAt(a, a) }

// A bare name carries the position of its declaration. For an invalid
// argument, report the call that tried to use the expired owner.
func (c *checker) borrowAt(a, at ir.Node) loan {
	if len(a.Init()) != 0 {
		reject(a, "unsupported borrow initializer")
		return loan{}
	}
	switch n := a.(type) {
	case *ir.CallExpr:
		if fn := fieldGetter(n); fn != nil {
			def, _ := at.(*ir.AssignStmt)
			return c.fieldBorrow(n, def)
		}
		if relaySource(n) != nil {
			return c.call(n, false)
		}
	case *ir.ConvExpr:
		// Changing the name of a pointer or slice preserves its storage
		// and extent when the element type is identical.
		from, to := n.X.Type(), n.Type()
		if n.Op() == ir.OCONVNOP && (pointer(from) && pointer(to) || view(from) && view(to)) && types.Identical(from.Elem(), to.Elem()) {
			return c.borrowAt(n.X, n)
		}
	case *ir.IndexExpr:
		if s := c.pointerSliceOwner(n.X); s != nil && n.Op() == ir.OINDEX {
			c.value(n.Index)
			c.proveIndex(n)
			if !n.Bounded() {
				reject(n, "pointer element requires a proven index")
			}
			return pointerElementLoan(s, n.Index)
		}
	case *ir.AddrExpr:
		return c.place(n.X)
	case *ir.SliceExpr:
		if !view(n.Type()) {
			break
		}
		for _, bound := range []ir.Node{n.Low, n.High, n.Max} {
			if bound != nil {
				c.value(bound)
			}
		}
		var l loan
		if n.X.Type().IsArray() {
			l = c.place(n.X)
		} else {
			l = c.borrowAt(n.X, n)
		}
		c.viewExtent(n)
		width := n.Type().Elem().Size()
		if width == 0 || l.hi < 0 {
			return l.unknown()
		}
		first := bound(n.Low, 0)
		limit := bound(n.Max, (l.hi-l.lo)/width)
		return l.elements(first, limit, width)
	case *ir.Name:
		if x := c.borrowRoots[n]; x != nil {
			if l, ok := c.reborrows[n]; ok {
				if !x.Type().IsArray() {
					c.ownerAt(x, at)
				}
				return l
			}
			if b := c.localBorrows[n]; b.Hi != 0 && b.Root == x {
				return stackLoan(b.OwnershipSlotBorrow)
			}
			return whole(x)
		}
		return c.ownerAt(n, at)
	}
	reject(a, "expected a borrow of live storage")
	return loan{}
}

// bound returns a constant index, the default for an omitted bound, or -1
// when the expression cannot establish a statically known offset.
func bound(n ir.Node, omitted int64) int64 {
	if n == nil {
		return omitted
	}
	if ir.IsConst(n, constant.Int) {
		if i, ok := constant.Int64Val(n.Val()); ok {
			return i
		}
	}
	return -1
}

// An empty package-level value can name a set of methods without
// granting a worker access to shared mutable data. Only direct calls
// may use the value. It is not an addressable place in ownership mode.
func emptyReceiver(v ir.Node) bool {
	for {
		t := v.Type()
		if len(v.Init()) != 0 || !t.IsStruct() || t.Sym() == nil || t.Size() != 0 || t.HasPointers() {
			return false
		}
		switch x := v.(type) {
		case *ir.Name:
			return x.Class == ir.PEXTERN && x.Sym().Linkname == "" && !x.Addrtaken()
		case *ir.SelectorExpr:
			if x.Op() != ir.ODOT || x.Selection == nil || x.Selection.Embedded == 0 {
				return false
			}
			v = x.X
		default:
			return false
		}
	}
}
