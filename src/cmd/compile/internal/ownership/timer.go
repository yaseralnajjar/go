// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func timerPointer(t *types.Type) bool {
	if !t.IsPtr() || t.Sym() != nil {
		return false
	}
	t = t.Elem()
	if !t.IsStruct() || t.Sym() == nil || t.Sym().Pkg.Path != "time" || t.Sym().Name != "Timer" || t.NumFields() != 2 {
		return false
	}
	ch, init := t.Field(0), t.Field(1)
	return ch.Sym != nil && ch.Sym.Name == "C" && timerChannel(ch.Type, t.Sym().Pkg) &&
		init.Sym != nil && init.Sym.Name == "initTimer" && init.Type == types.Types[types.TBOOL]
}

func timerChannel(t *types.Type, pkg *types.Pkg) bool {
	return t.IsChan() && t.Sym() == nil && t.ChanDir() == types.Crecv && t.Elem().IsStruct() &&
		t.Elem().Sym() != nil && t.Elem().Sym().Pkg == pkg && t.Elem().Sym().Name == "Time"
}

func newTimerFunction(fn *ir.Func) bool {
	return fn != nil && fn.Sym().Pkg.Path == "time" && fn.Sym().Name == "NewTimer" &&
		durationParameter(fn) && fn.Type().NumResults() == 1 && timerPointer(fn.Type().Result(0).Type)
}

func timerMethod(fn *ir.Func) bool {
	if fn == nil || fn.Sym().Pkg.Path != "time" || fn.Sym().Linkname != "" {
		return false
	}
	sig := fn.Type()
	if sig.Recv() == nil || !timerPointer(sig.Recv().Type) || sig.HasShape() || sig.IsVariadic() ||
		sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TBOOL] {
		return false
	}
	_, method := types.SplitMethSuffix(fn.Sym().Name)
	return method == ".Stop" && sig.NumParams() == 0 || method == ".Reset" && sig.NumParams() == 1 && durationType(sig.Param(0).Type, fn.Sym().Pkg)
}

// A private synchronous timer is pending until a receive commits, even
// after its deadline passes. Stop and Reset report that pending bit.
// A select that chooses a different arm leaves the deadline untouched.
// The scheduler receives a copy of the deadline, never a frame pointer.
type localTimers struct {
	signals map[*ir.Name]ir.OwnershipSignal // persistent deadlines of private cancellation signals
	slots   map[*ir.Name]*ir.Name
	changes map[*ir.CallExpr]*ir.Name
}

func (p *localTimers) plan(fn *ir.Func) {
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || !x.Type().IsChan() && !timerPointer(x.Type()) {
			continue
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || as.Y == nil || !types.Identical(x.Type(), as.Y.Type()) {
			continue
		}
		target := directTarget(as.Y)
		if !newTimerFunction(target) && !(afterFunction(target) && afterSignature(target)) {
			continue
		}
		call := as.Y.(*ir.CallExpr)
		if target.Sym().Linkname != "" || ir.Reassigned(x) || len(call.KeepAlive) != 0 || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.Args) != 1 || !types.Identical(call.Args[0].Type(), target.Type().Param(0).Type) {
			continue
		}
		if p.slots == nil {
			p.slots = make(map[*ir.Name]*ir.Name)
		}
		p.slots[x] = typecheck.TempAt(as.Pos(), fn, types.Types[types.TUINT64])
	}
}

// A timer delivers one value. A closed Done channel remains ready
// after every receive, including a successful select.
type timerReceive struct {
	slot       *ir.Name
	persistent bool
	gate       *ir.Name // a borrowed parent can close before the local deadline
}

func (p *localTimers) receive(recv *ir.UnaryExpr) timerReceive {
	if recv.Op() != ir.ORECV || len(recv.Init()) != 0 {
		return timerReceive{}
	}
	if x, ok := recv.X.(*ir.Name); ok && p.signals[x].Deadline != nil {
		sig := p.signals[x]
		return timerReceive{slot: sig.Deadline, persistent: true, gate: sig.Gate}
	}
	return timerReceive{slot: p.channel(recv.X)}
}

func (p *localTimers) channel(n ir.Node) *ir.Name {
	if x, ok := n.(*ir.Name); ok && x.Type().IsChan() {
		return p.slots[x]
	}
	sel, ok := n.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOTPTR || len(sel.Init()) != 0 || sel.Sel.Name != "C" || !timerPointer(sel.X.Type()) {
		return nil
	}
	x, _ := sel.X.(*ir.Name)
	return p.slots[x]
}

func (p *localTimers) selected(cc *ir.CommClause) timerReceive {
	as, ok := cc.Comm.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OSELRECV2 || len(as.Rhs) != 1 || as.Def {
		return timerReceive{}
	}
	recv, ok := as.Rhs[0].(*ir.UnaryExpr)
	if !ok || !discardedReceive(recv, as) {
		return timerReceive{}
	}
	return p.receive(recv)
}

func timerOff(pos src.XPos) ir.Node {
	return ir.NewBasicLit(pos, types.Types[types.TUINT64], constant.MakeUint64(^uint64(0)))
}

func timerStore(pos src.XPos, slot *ir.Name, value ir.Node) ir.Node {
	return typecheck.Stmt(ir.NewAssignStmt(pos, slot, value))
}

func timerChange(call *ir.CallExpr, slot *ir.Name) ir.Node {
	next := timerOff(call.Pos())
	if len(call.Args) == 2 {
		next = timerDeadline(call.Args[1])
	}
	return timerStore(call.Pos(), slot, next)
}

func (p *localTimers) receiver(call *ir.CallExpr) *ir.Name {
	if len(p.slots) == 0 || call.Op() != ir.OCALLFUNC || len(call.Args) == 0 || len(call.KeepAlive) != 0 || call.IsDDD || len(call.Init()) != 0 {
		return nil
	}
	x, _ := call.Args[0].(*ir.Name)
	slot := p.slots[x]
	if slot == nil {
		return nil
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.OMETHEXPR || len(sel.Init()) != 0 {
		return nil
	}
	fn := writerTarget(sel)
	if !timerMethod(fn) || !types.Identical(fn.Type().Recv().Type, x.Type()) || len(call.Args) != 1+fn.Type().NumParams() {
		return nil
	}
	if len(call.Args) == 2 {
		if !types.Identical(call.Args[1].Type(), fn.Type().Param(0).Type) {
			return nil
		}
	}
	return slot
}

func (c *checker) changeTimer(call *ir.CallExpr) *ir.Name {
	if call.GoDefer {
		return nil
	}
	slot := c.timers.receiver(call)
	if slot != nil && len(call.Args) == 2 {
		c.value(call.Args[1])
	}
	return slot
}

// Keep each value-producing call in its original evaluation context.
// In particular, the right operand of && can be skipped. A reference
// outside a checked operation invalidates the entire transformation.
func (p *localTimers) finish(fn *ir.Func) {
	if len(p.slots) == 0 && len(p.signals) == 0 {
		return
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if n.Op() == ir.OLEN || n.Op() == ir.OCAP {
			if p.channel(n.(*ir.UnaryExpr).X) != nil {
				return ir.NewZero(n.Pos(), n.Type())
			}
		}
		if x, ok := n.(*ir.Name); ok && (p.slots[x] != nil || p.signals[x].Deadline != nil) {
			reject(x, "private timer cannot be aliased, captured or transferred")
			return n
		}
		if call, ok := n.(*ir.CallExpr); ok && p.changes[call] != nil {
			slot := p.changes[call]
			pos := call.Pos()
			var init ir.Nodes
			next := timerOff(pos)
			if len(call.Args) == 2 {
				// The argument can itself stop or reset the timer. Finish
				// evaluating it before reading the previous pending bit.
				when := typecheck.TempAt(pos, fn, slot.Type())
				init.Append(timerStore(pos, when, timerDeadline(edit(call.Args[1]))))
				next = when
			}
			old := typecheck.TempAt(pos, fn, types.Types[types.TBOOL])
			active := ir.NewBinaryExpr(pos, ir.ONE, slot, timerOff(pos))
			save := typecheck.Stmt(ir.NewAssignStmt(pos, old, active))
			init.Append(save, timerStore(pos, slot, next))
			return ir.InitExpr(init, old)
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, n := range fn.Body {
		fn.Body[i] = edit(n)
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return p.slots[x] != nil || p.signals[x].Deadline != nil })
}

func timerDeadline(duration ir.Node) ir.Node {
	ns := typecheck.Conv(duration, types.Types[types.TINT64])
	return typecheck.Call(duration.Pos(), typecheck.LookupRuntime("ownershipDeadline"), ir.Nodes{ns}, false)
}

// A fresh wait passes a duration. An existing timer passes its
// absolute deadline and zero duration. Recheck this convention on
// the emitted code, independently of the original receiver.
func relativeWait(d ir.Node) ir.Nodes {
	return ir.Nodes{typecheck.Conv(d, types.Types[types.TINT64]), ir.NewZero(d.Pos(), types.Types[types.TUINT64])}
}

func timerWaitArgs(call *ir.CallExpr) bool {
	a := call.Args
	return len(a) == 2 && a[0].Type() == types.Types[types.TINT64] && a[1].Type() == types.Types[types.TUINT64] &&
		(integerLiteral(a[0], 0) || integerLiteral(a[1], 0))
}

func (c *checker) timerWait(pos src.XPos, args ir.Nodes) ir.Node {
	if c.canSuspend() {
		return c.cancelGuard(typecheck.Call(pos, typecheck.LookupRuntime("ownershipSleep"), args, false))
	}
	return typecheck.Call(pos, typecheck.LookupRuntime("ownershipDelay"), args, false)
}
