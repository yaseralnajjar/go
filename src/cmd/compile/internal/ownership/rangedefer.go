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
	"internal/abi"
	"slices"
)

// One bit per iteration, independent of the source index. Keep small
// frames compact. The linker also checks the complete nosplit call chain.
const maxDeferTrips = 64

func deferMaskType(trips int64) *types.Type {
	if trips <= 8 {
		return types.Types[types.TUINT8]
	}
	return types.Types[types.TUINT64]
}

// Recompute the reservation from the source loop during verification.
// No fact about a branch or mutable length is needed at replay. The
// registration mask omits every iteration that did not execute.
func deferTrips(n *ir.RangeStmt) int64 {
	if ir.IsConst(n.X, constant.Int) {
		if count, ok := constant.Int64Val(n.X.Val()); ok {
			return max(count, 0)
		}
		return -1
	}
	if n.X.Type().IsInteger() && len(n.X.Init()) == 0 {
		return tripCeiling(n.X)
	}
	return workerIterations(n)
}

type rangeDefers struct {
	trips          int64
	frame, ordinal *ir.Name
	drain          *ir.Func
	sites          []*rangeDeferSite // forward lexical order, within one iteration
	byStmt         map[*ir.GoDeferStmt]*rangeDeferSite
}

type rangeDeferSite struct {
	first, nargs int // mask field followed by one [trips]T per argument
	call         ir.Node
}

// A pointer argument saves the selected address. The underlying
// storage must exist before this loop starts and survive every backedge.
// A pointer created inside the loop can still select such a slot. Range
// variables declared by the loop itself get fresh storage each iteration.
func (c *checker) rangeDeferBorrow(loop *ir.RangeStmt, stmt *ir.GoDeferStmt, call *ir.CallExpr, arg ir.Node) bool {
	if !pointer(arg.Type()) || c.late[call] != 0 || !deferredStackArgument(arg, call, stmt) {
		return false
	}
	root := derivedPointer(c.fn, arg, c.localBorrows).Root
	if root == nil {
		addr, ok := stackPointerOperand(arg).(*ir.AddrExpr)
		if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.Prealloc != nil {
			return false
		}
		b, ok := directStackAddress(c.fn, nil, addr)
		if !ok {
			return false
		}
		root = b.Root
	}
	return c.deferSlots.Has(root) && (!loop.Def || root != loop.Key && root != loop.Value)
}

func (c *checker) prepareRangeDefers(n *ir.RangeStmt) *rangeDefers {
	if len(c.loops) != 0 {
		return nil
	}

	var stmts []*ir.GoDeferStmt
	var visit func(ir.Node) bool
	visit = func(x ir.Node) bool {
		switch x.Op() {
		case ir.OCLOSURE, ir.OFOR, ir.ORANGE:
			return false // separate invocation or another backedge
		case ir.ODEFER:
			stmts = append(stmts, x.(*ir.GoDeferStmt))
		default:
			ir.DoChildren(x, visit)
		}
		return false
	}
	for _, x := range n.Body {
		visit(x)
	}
	if len(stmts) == 0 {
		return nil
	}

	trips := deferTrips(n)
	if trips > maxDeferTrips {
		// Keep the proved limit visible to the post-escape check.
		// For an unchanged count, min(x, high) is x on this edge,
		// including when x is negative. The ordinal check remains
		// independent of the range key and the source-level guard.
		if x, ok := n.X.(*ir.Name); ok && x.Type().IsInteger() && x.Curfn == c.fn &&
			!x.Addrtaken() && !x.IsClosureVar() && !ir.Reassigned(x) {
			_, high := c.integerBounds(x)
			if high > 0 && high <= maxDeferTrips {
				k := ir.NewBasicLit(x.Pos(), x.Type(), constant.MakeInt64(high))
				n.X = typecheck.Expr(ir.NewCallExpr(n.Pos(), ir.OMIN, nil, ir.Nodes{x, k}))
				trips = deferTrips(n)
			}
		}
	}
	if trips < 0 || trips > maxDeferTrips {
		return nil
	}
	group := &rangeDefers{trips: trips, byStmt: make(map[*ir.GoDeferStmt]*rangeDeferSite)}
	var fields, results []*types.Field
	add := func(t *types.Type) {
		fields = append(fields, types.NewField(n.Pos(), typecheck.LookupNum(".slot", len(fields)), t))
	}
	for _, stmt := range stmts {
		site := &rangeDeferSite{first: len(fields)}
		group.byStmt[stmt] = site
		group.sites = append(group.sites, site)
		add(deferMaskType(trips))
		call, ok := stmt.Call.(*ir.CallExpr)
		if !ok {
			continue
		}
		if call.Op() != ir.OPRINT && call.Op() != ir.OPRINTLN && call.Op() != ir.OCALLFUNC {
			continue
		}
		if results == nil && c.canRecover && c.signals[directTarget(call)] != nil {
			results = []*types.Field{types.NewField(n.Pos(), nil, types.Types[types.TBOOL])}
		}
		for _, a := range call.Args {
			if staticDeferArg(call, a) {
				continue
			}
			if !copyValue(a.Type()) && !c.rangeDeferBorrow(n, stmt, call, a) {
				reject(a, "a deferred call in a loop requires scalar arguments or fixed stack borrows of storage declared outside the loop")
				return &rangeDefers{} // diagnosed, suppress storage and replay
			}
			add(types.NewArray(a.Type(), group.trips))
			site.nargs++
		}
	}
	if group.trips == 0 {
		return group
	}

	pos := n.Pos()
	frameType := types.NewStruct(fields)
	if frameType.Size() > abi.StackNosplitBase-c.deferFrameBytes {
		reject(n, "loop defer storage exceeds the nosplit stack budget")
		return &rangeDefers{}
	}
	c.deferFrameBytes += frameType.Size()
	group.frame = typecheck.TempAt(pos, c.fn, frameType)
	group.frame.SetNonMergeable(true)
	if frameType.HasPointers() {
		// Initialize saved addresses and string headers on every path.
		// Stack liveness does not model the registration masks.
		c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(pos, group.frame, nil)))
	} else {
		// The mask dominates all reads of pointer-free saved operands.
		for _, site := range group.sites {
			mask := typecheck.DotField(pos, group.frame, site.first)
			c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(pos, mask, ir.NewInt(pos, 0))))
		}
	}
	group.ordinal = typecheck.TempAt(pos, c.fn, types.Types[types.TINT])
	n.PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(pos, group.ordinal, ir.NewInt(pos, -1))))

	param := types.NewField(pos, typecheck.Lookup("frame"), types.NewPtr(frameType))
	// Imported generic instantiations can have identical unqualified names.
	// Give each drain its own symbol in this compilation unit.
	name := typecheck.LookupNum(".ownershipDefer", len(typecheck.Target.Funcs))
	group.drain = ir.NewFunc(pos, pos, name, types.NewSignature(nil, []*types.Field{param}, results))
	if results != nil {
		// The drain itself now signals a failure to the enclosing
		// defer group. Retain the source range for verification.
		c.signals[group.drain] = n
	}
	group.drain.Pragma |= ir.Nosplit | ir.Noinline
	// Install the entry before visiting returns in the loop. A return above
	// a site may still have to run that site from a previous iteration.
	drain := typecheck.Call(pos, group.drain.Nname, []ir.Node{typecheck.NodAddrAt(pos, group.frame)}, false)
	c.defers = append(c.defers, deferredCall{call: drain})
	return group
}

func (g *rangeDefers) maskBit(pos src.XPos, index ir.Node) ir.Node {
	one := ir.NewBasicLit(pos, deferMaskType(g.trips), constant.MakeInt64(1))
	return ir.NewBinaryExpr(pos, ir.OLSH, one, typecheck.Conv(index, types.Types[types.TUINT]))
}

func savedOperand(pos src.XPos, frame ir.Node, field int, index ir.Node) ir.Node {
	// Registration is inside finish's explicit ordinal guard. Replay uses
	// the reverse index of a range over the same array length.
	n := ir.NewIndexExpr(pos, typecheck.DotField(pos, frame, field), index)
	n.SetBounded(true)
	return typecheck.Expr(n)
}

func (g *rangeDefers) register(n *ir.GoDeferStmt, call ir.Node, args ir.Nodes, init ir.Nodes) ir.Node {
	pos := n.Pos()
	if g.trips != 0 {
		site := g.byStmt[n]
		site.call = call
		for i, a := range args {
			dst := savedOperand(pos, g.frame, site.first+1+i, g.ordinal)
			init = append(init, typecheck.Stmt(ir.NewAssignStmt(pos, dst, a)))
		}
		mask := typecheck.DotField(pos, g.frame, site.first)
		init = append(init, typecheck.Stmt(ir.NewAssignOpStmt(pos, ir.OOR, mask, g.maskBit(pos, g.ordinal))))
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

func (g *rangeDefers) finish(n *ir.RangeStmt, signals unwindPlan) {
	if g.trips == 0 {
		return
	}
	pos := n.Pos()
	advance := typecheck.Stmt(ir.NewAssignOpStmt(pos, ir.OADD, g.ordinal, ir.NewInt(pos, 1)))
	// Keep a checked index in the lowered program. The private ordinal
	// cannot leave this interval in a valid range, and SSA can
	// use the explicit guard to eliminate checks on the saved operands.
	index := typecheck.Conv(g.ordinal, types.Types[types.TUINT])
	valid := ir.NewBinaryExpr(pos, ir.OLT, index, ir.NewInt(pos, g.trips))
	fail := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
	n.Body = ir.Nodes{advance, typecheck.Stmt(ir.NewIfStmt(pos, valid, n.Body, ir.Nodes{fail}))}

	typecheck.DeclFunc(g.drain)
	defer typecheck.FinishFuncBody()
	var pending *ir.Name
	if signals[g.drain] != nil {
		pending = typecheck.TempAt(pos, g.drain, types.Types[types.TBOOL])
		g.drain.Body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, pending, ir.NewBool(pos, false))))
	}
	frame := g.drain.Dcl[0]
	i := typecheck.TempAt(pos, g.drain, types.Types[types.TINT])
	var body ir.Nodes
	for k := len(g.sites) - 1; k >= 0; k-- {
		site := g.sites[k]
		if site.call == nil {
			continue // already diagnosed during checking
		}
		call := ir.Copy(site.call).(*ir.CallExpr)
		if site.nargs != 0 {
			call.Args = slices.Clone(call.Args)
			field := site.first + 1
			for k, arg := range call.Args {
				if staticDeferArg(call, arg) {
					continue
				}
				call.Args[k] = savedOperand(pos, frame, field, i)
				field++
			}
		}
		mask := typecheck.DotField(pos, frame, site.first)
		armed := ir.NewBinaryExpr(pos, ir.ONE, ir.NewBinaryExpr(pos, ir.OAND, mask, g.maskBit(pos, i)), ir.NewInt(pos, 0))
		clear := ir.NewAssignOpStmt(pos, ir.OANDNOT, typecheck.DotField(pos, frame, site.first), g.maskBit(pos, i))
		var invoke ir.Node = call
		if pending != nil && signals[directTarget(call)] != nil {
			invoke = deferUpdate(call, pending)
		}
		body = append(body, ir.NewIfStmt(pos, armed, ir.Nodes{clear, invoke}, nil))
	}
	// Keep the bound visible to the worker call-graph check before walk.
	// Replay the registered iterations from the last slot to the first.
	k := typecheck.TempAt(pos, g.drain, types.Types[types.TINT])
	reverse := ir.NewBinaryExpr(pos, ir.OSUB, ir.NewInt(pos, g.trips-1), k)
	body = append(ir.Nodes{ir.NewAssignStmt(pos, i, reverse)}, body...)
	trips := ir.NewBasicLit(pos, types.Types[types.TINT], constant.MakeInt64(g.trips))
	g.drain.Body.Append(typecheck.Stmt(ir.NewRangeStmt(pos, k, nil, trips, body, false)))
	if pending != nil {
		g.drain.Body.Append(typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{pending})))
	}
}

// rangeDeferFailure recognizes only the failure edge emitted by finish.
// The ordinal starts at -1 and advances once before each registration.
// No source statement can name the private ordinal.
func (a *fixedAudit) rangeDeferFailure(n, parent ir.Node) bool {
	guard, ok := parent.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 1 || guard.Else[0] != n ||
		len(n.Init()) != 0 || len(n.(*ir.CallExpr).Args) != 0 {
		return false
	}
	loop, ok := a.statements[guard].(*ir.RangeStmt)
	if !ok || len(loop.Body) != 2 || loop.Body[1] != guard || len(loop.Init()) == 0 {
		return false
	}
	trips := deferTrips(loop)
	check, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || check.Op() != ir.OLT || len(check.Init()) != 0 || trips < 1 || trips > maxDeferTrips ||
		len(check.Y.Init()) != 0 || bound(check.Y, -1) != trips {
		return false
	}
	index, ok := check.X.(*ir.ConvExpr)
	if !ok || index.Op() != ir.OCONV && index.Op() != ir.OCONVNOP || index.Type().Kind() != types.TUINT || len(index.Init()) != 0 {
		return false
	}
	ordinal, ok := index.X.(*ir.Name)
	if !ok || !ordinal.AutoTemp() || ordinal.Type().Kind() != types.TINT || ordinal.Addrtaken() {
		return false
	}
	seed, ok := loop.Init()[len(loop.Init())-1].(*ir.AssignStmt)
	if !ok || seed.X != ordinal || seed.Y == nil || len(seed.Init()) != 0 || len(seed.Y.Init()) != 0 || bound(seed.Y, 0) != -1 || !ir.IsConst(seed.Y, constant.Int) {
		return false
	}
	step, ok := loop.Body[0].(*ir.AssignOpStmt)
	return ok && step.X == ordinal && step.AsOp == ir.OADD && len(step.Init()) == 0 && len(step.Y.Init()) == 0 && bound(step.Y, 0) == 1
}
