// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"iter"
	"math/bits"
	"slices"
	"strings"
)

// This file finds out where the variables of the frame that have slots are used for
// the last time.
//
// Without that, a variable has its claims until the function returns. This would be too
// late if the function waits or runs for a long time: the variable that a worker
// receives into would keep the last job until the next one comes.
//
// A variable is used by each operation that gets an address in it, or a pointer that
// relies on one of its slots. Pointers can only take ways that escape analysis allows,
// or else the variable would be in the heap. So its address can be in other variables of
// the frame, and in results of calls that got it, but in no other memory. Where this
// file does not know what becomes of an address, the variable stays until the function
// returns.
//
// A call can store addresses in variables too. For escape analysis, a store through a
// pointer is one to the heap, so only code that names a variable can store an address of
// the frame in it. Outside of this function these are its closures, and ir.Name knows
// from escape analysis which variables they concern. Functions without a body are the
// exception, like those that walk calls: mapIterStart stores the address of the map in
// the iterator. They only store something where an argument points to.

// varSet is a set of variables of the frame. Bit frameVar.bit stands for a variable.
type varSet uint64

const (
	maxVars = 63

	// otherVars stands for all variables with slots that have no bit of their own.
	// They stay until the function returns, and so does what they have an address of.
	otherVars varSet = 1 << maxVars
)

// all returns an iterator over the bits of s.
func (s varSet) all() iter.Seq[int] {
	return func(yield func(int) bool) {
		for ; s != 0; s &= s - 1 {
			if !yield(bits.TrailingZeros64(uint64(s))) {
				return
			}
		}
	}
}

// varUses says which variables the pointers of a function refer to.
type varUses struct {
	c *claimer

	// By value ID: the variables that the value can have an address in, and those
	// that it relies on because it was loaded from a slot and has no claim.
	addr, loan []varSet

	stack   map[ID][]*Value     // by call: the stores of its arguments on the stack
	inner   [maxVars + 1]varSet // by bit: the variables with an address in this one
	holders varSet              // closures can store addresses in these
	pinned  varSet              // stay until the function returns
}

// frameEnds says where variables of the frame give up their claims before the function
// returns.
type frameEnds struct {
	names  []*ir.Name      // by bit
	vars   varSet          // the variables that do this
	after  map[ID]varSet   // by value: those that nothing uses after it
	edge   map[Edge]varSet // from a block and the index of its successor
	atExit map[ID]varSet   // by MakeResult: those that still have claims
}

// set returns the variable name as a set, which is empty if it has no slots.
func (c *claimer) set(name *ir.Name) varSet {
	i, ok := c.varOf[name]
	switch {
	case !ok:
		return 0
	case c.vars[i].bit < 0:
		return otherVars
	}
	return 1 << c.vars[i].bit
}

// findFrameEnds finds out where claims of variables end.
func (c *claimer) findFrameEnds() {
	c.frame = frameEnds{after: map[ID]varSet{}, edge: map[Edge]varSet{}, atExit: map[ID]varSet{}}
	if !c.f.Config.optimize {
		return // for the debugger
	}
	u := &varUses{c: c, stack: map[ID][]*Value{}, holders: otherVars, pinned: otherVars}
	add := func(v *frameVar) {
		if len(c.frame.names) == maxVars {
			return
		}
		v.bit = len(c.frame.names)
		c.frame.names = append(c.frame.names, v.name)
		if v.name.HoldsFrameAddr() {
			u.holders |= 1 << v.bit
		}
	}
	canEnd := func(v *frameVar) bool {
		return v.auto && v.drop && v.enter == enterZero && !v.name.OpenDeferSlot()
	}
	for i := range c.vars {
		if v := &c.vars[i]; canEnd(v) {
			add(v)
		}
	}
	free := varSet(1)<<len(c.frame.names) - 1
	if free == 0 {
		return
	}
	// Parameters and results stay, but it is good to know which addresses they have.
	for i := range c.vars {
		if v := &c.vars[i]; v.name.Class != ir.PAUTO {
			add(v)
		}
	}
	u.findArguments()

	n := c.f.NumValues()
	masks := make([]varSet, 2*n)
	u.addr, u.loan = masks[:n], masks[n:]
	for changed := true; changed; {
		changed = false
		for _, b := range c.rpo {
			for _, v := range c.seq[b.ID] {
				if u.step(v) {
					changed = true
				}
			}
		}
	}
	u.findEnds(free &^ u.pinned)
	if checkEnabled {
		u.check()
	}
}

// findArguments finds the stores of arguments on the stack, which directly precede the
// call.
func (u *varUses) findArguments() {
	for _, b := range u.c.rpo {
		var stores []*Value
		for _, v := range u.c.seq[b.ID] {
			switch {
			case (v.Op == OpStore || v.Op == OpMove) && isOutgoing(v.Args[0]):
				stores = append(stores, v)
			case isCall(v) && len(stores) > 0:
				u.stack[v.ID] = stores
				stores = nil
			}
		}
		if len(stores) > 0 {
			stores[0].Fatalf("claims: an argument without a call: %s", stores[0].LongString())
		}
	}
}

// closure adds the variables to s that others in s have an address in.
func (u *varUses) closure(s varSet) varSet {
	for work := s; work != 0; {
		more := u.inner[bits.TrailingZeros64(uint64(work))] &^ s
		work &= work - 1
		s |= more
		work |= more
	}
	return s
}

// contents returns the variables that the memory at address ptr can have an address in.
func (u *varUses) contents(ptr *Value) varSet {
	var inner varSet
	for i := range u.addr[ptr.ID].all() {
		inner |= u.inner[i]
	}
	return u.closure(inner)
}

// arguments returns the variables that the arguments of a call have an address in, and
// those that they rely on. If an argument is a variable that was copied to the stack,
// the pointers in it rely on the variable.
func (u *varUses) arguments(call *Value) (addr, loan varSet) {
	for _, a := range call.Args {
		addr |= u.addr[a.ID]
		loan |= u.loan[a.ID]
	}
	for _, store := range u.stack[call.ID] {
		a := store.Args[1]
		loan |= u.loan[a.ID]
		if store.Op == OpMove {
			addr |= u.contents(a)
			loan |= u.addr[a.ID]
		} else {
			addr |= u.addr[a.ID]
		}
	}
	return addr, loan
}

func (u *varUses) pin(s varSet) bool {
	old := u.pinned
	u.pinned = u.closure(u.pinned | s)
	return u.pinned != old
}

// hold notes that variable i can have addresses in the variables of s.
func (u *varUses) hold(i int, s varSet) bool {
	x := varSet(1) << i
	if u.holders&x == 0 {
		// The program never stores the address of a variable in x. It is in s because
		// a call got the address of x, or because it returned a pointer.
		s &^= x
	}
	old := u.inner[i]
	u.inner[i] |= s
	return u.pinned&x != 0 && u.pin(s) || u.inner[i] != old
}

// put notes that the memory at address ptr can have addresses in the variables of s.
func (u *varUses) put(ptr *Value, s varSet) bool {
	if base, _, _ := slotBase(ptr); base.Op == OpLocalAddr {
		if x := u.c.set(base.Aux.(*ir.Name)); x != 0 {
			return u.hold(bits.TrailingZeros64(uint64(x)), s)
		}
	}
	return u.pin(s)
}

// step adds what v tells about the variables. It reports whether there was something new.
func (u *varUses) step(v *Value) bool {
	c := u.c
	var addr, loan varSet
	changed := false
	add := func(a *Value) {
		addr |= u.addr[a.ID]
		loan |= u.loan[a.ID]
	}
	pin := func(a *Value) {
		changed = u.pin(u.addr[a.ID]|u.loan[a.ID]) || changed
	}
	// A pointer that comes from memory at address a.
	load := func(a *Value) {
		addr |= u.contents(a)
		if n := c.node[v.ID]; n < 0 || !c.nodes[n].claimed {
			loan |= u.addr[a.ID] | u.loan[a.ID]
		}
	}
	var use addressUse // of an integer
	if int(v.ID) < len(c.address) {
		use = c.address[v.ID]
	}
	isPointer := v.Type.IsPtrShaped() || v.Type.IsUnsafePtr() || countedPointer(v.Type) || use != 0
	switch {
	case v.Op == OpLocalAddr:
		addr = c.set(v.Aux.(*ir.Name))
	case v.Op == OpPhi:
		if !v.Type.IsMemory() {
			for _, a := range v.Args {
				add(a)
			}
		}
	case v.Op == OpCondSelect:
		add(v.Args[0])
		add(v.Args[1])
	case v.Op == OpOffPtr || v.Op == OpAddPtr || v.Op == OpSubPtr || v.Op == OpPtrIndex || v.Op == OpNilCheck || v.Op == OpCopy:
		add(v.Args[0])
	case v.Op == OpLoad:
		if isPointer {
			load(v.Args[0])
		}
	case (v.Op == OpStore || v.Op == OpMove) && isOutgoing(v.Args[0]):
		// See arguments.
	case v.Op == OpStore:
		changed = u.put(v.Args[0], u.addr[v.Args[1].ID])
		if !c.hasSlots(v) {
			pin(v.Args[1])
		}
	case v.Op == OpMove:
		changed = u.put(v.Args[0], u.contents(v.Args[1]))
		if v.Aux.(*types.Type).HasPointers() && !c.hasSlots(v) {
			pin(v.Args[1])
		}
	case isCall(v):
		// Functions without a body can store something where an argument points to,
		// and closures wherever they can get.
		direct, lent := u.arguments(v)
		all := u.closure(direct)
		if callsOneOf(v.Aux.(*AuxCall), copiers) {
			all = u.copied(direct)
		}
		for i := range (direct | all&u.holders).all() {
			changed = u.hold(i, all) || changed
		}
		if slices.ContainsFunc(c.results[v.ID], func(r memResult) bool { return r.slot != nil }) {
			changed = u.pin(direct|lent) || changed
		}
	case v.Op == OpSelectN && isCall(v.Args[0]):
		if !isPointer {
			break
		}
		// The result can be computed from an argument. It is a loan of what the
		// function has loaded if it has no claim. An integer never has one, but it
		// only matters if it becomes a pointer.
		direct, lent := u.arguments(v.Args[0])
		if callsOneOf(v.Args[0].Aux.(*AuxCall), copiers) {
			addr = u.copied(direct)
		} else {
			addr = u.closure(direct)
		}
		if n := c.node[v.ID]; use != addressArgument && (n < 0 || !c.nodes[n].claimed) {
			loan = direct | lent
		}
	case strings.HasPrefix(v.Op.String(), "Atomic"):
		for _, a := range v.Args[1:] {
			changed = u.pin(u.addr[a.ID]) || changed
		}
		if isPointer && !v.Type.IsMemory() && !v.Type.IsTuple() {
			for _, a := range v.Args {
				pin(a)
			}
		}
	case (v.Op == OpSelect0 || v.Op == OpSelect1) && strings.HasPrefix(v.Args[0].Op.String(), "Atomic"):
		if isPointer {
			load(v.Args[0].Args[0])
		}
	case v.Op == OpMakeResult || v.Type.IsMemory() || v.Type.IsVoid() || v.Type.IsBoolean() || v.Type.IsFlags():
		// Only a use.
	default:
		for _, a := range v.Args {
			pin(a)
			if isPointer {
				add(a) // calculated by code with package unsafe
			}
		}
	}
	if addr|u.addr[v.ID] != u.addr[v.ID] || loan|u.loan[v.ID] != u.loan[v.ID] {
		u.addr[v.ID] |= addr
		u.loan[v.ID] |= loan
		changed = true
	}
	return changed
}

// uses returns the variables that a user of v uses.
func (u *varUses) uses(v *Value) varSet { return u.closure(u.addr[v.ID]) | u.loan[v.ID] }

// effect returns the variables that v uses, and those that have nothing before v that
// anybody needs.
func (u *varUses) effect(v *Value) (use, def varSet) {
	c := u.c
	switch v.Op {
	case OpPhi, OpSelectN, OpSelect0, OpSelect1, OpLocalAddr, OpOffPtr, OpAddPtr, OpSubPtr, OpPtrIndex, OpNilCheck, OpCopy:
		return 0, 0
	case OpVarLive:
		return u.closure(c.set(v.Aux.(*ir.Name))), 0
	case OpVarDef:
		def = c.set(v.Aux.(*ir.Name))
		if w := c.setBy(v); w != nil && u.uses(w.Args[1])&def != 0 {
			def = 0 // the source of the Move is in the variable
		}
		return 0, def
	}
	if !isCall(v) {
		for _, a := range v.Args {
			use |= u.uses(a)
		}
		return use, 0
	}
	// A variable that is copied to the stack stays until the call returns. To give up
	// its claims earlier would take a call, for which the stack is in use already.
	addr, loan := u.arguments(v)
	use = u.closure(addr) | loan
	if callsOneOf(v.Aux.(*AuxCall), receivers) && len(v.Args) > 1 {
		// The channel first, and then the address for the value.
		if base, off, exact := slotBase(v.Args[1]); base.Op == OpLocalAddr && exact && off == 0 {
			def = c.set(base.Aux.(*ir.Name))
		}
	}
	return use &^ def, def
}

// copied returns the variables that a copy of the variables in s can have an address in.
func (u *varUses) copied(s varSet) varSet {
	var inner varSet
	for i := range s.all() {
		inner |= u.inner[i]
	}
	return u.closure(inner)
}

// copiers are functions of the runtime that only copy what an argument points to, either
// to where another one points or to new memory that they return. So the copy has the
// addresses that are in a variable, but never one of the variable itself.
var copiers = []string{"runtime.typedslicecopy", "runtime.typedmemmove",
	"runtime.makeslicecopy", "runtime.growslice", "runtime.growsliceNoAlias",
	"runtime.moveSlice", "runtime.moveSliceNoScan", "runtime.moveSliceNoCap", "runtime.moveSliceNoCapNoScan"}

// receivers are the functions of the runtime that set the whole variable to which
// their second argument points.
var receivers = []string{"runtime.chanrecv1", "runtime.chanrecv2"}

// backward walks through b from its end, like claimer.backward.
func (u *varUses) backward(b *Block, live varSet, visit func(v *Value, live varSet)) varSet {
	seq := u.c.seq[b.ID]
	for i := len(seq) - 1; i >= 0 && seq[i].Op != OpPhi; i-- {
		if visit != nil {
			visit(seq[i], live)
		}
		use, def := u.effect(seq[i])
		live = live&^def | use
	}
	return live
}

// findEnds finds out where the uses of the variables in free end, given what the
// pointers refer to.
func (u *varUses) findEnds(free varSet) {
	if free == 0 {
		return
	}
	c := u.c

	liveIn := make([]varSet, c.f.NumBlocks())
	liveOut := func(b *Block) (live varSet) {
		for _, e := range b.Succs {
			live |= liveIn[e.b.ID]
			for _, phi := range c.seq[e.b.ID] {
				if phi.Op != OpPhi {
					break
				}
				if len(phi.Args) > 0 { // is no companion
					live |= u.uses(phi.Args[e.i])
				}
			}
		}
		return live
	}
	// waits says whether an operation that can take any time is ahead, by block ID.
	waits := make([]bool, c.f.NumBlocks())
	waitsAfter := func(b *Block) bool {
		return slices.ContainsFunc(b.Succs, func(e Edge) bool { return waits[e.b.ID] })
	}
	canWait := func(v *Value) bool { return c.ends[v.ID] && (isCall(v) || strings.HasPrefix(v.Op.String(), "Atomic")) }
	for changed := true; changed; {
		changed = false
		for i := len(c.rpo) - 1; i >= 0; i-- {
			b := c.rpo[i]
			live := u.backward(b, liveOut(b), nil)
			wait := waitsAfter(b) || slices.ContainsFunc(c.seq[b.ID], canWait)
			if live != liveIn[b.ID] || wait != waits[b.ID] {
				liveIn[b.ID], waits[b.ID] = live, wait
				changed = true
			}
		}
	}

	// After a recovered panic, the function goes on at a call of deferreturn, wherever
	// it was. What it uses there has to stay, like the nodes in claimer.held.
	for _, b := range c.rpo {
		u.backward(b, liveOut(b), func(v *Value, live varSet) {
			if isDeferReturn(v) {
				free &^= live
			}
		})
	}

	// It is only worth it if the function can take some time after the last use. The
	// blocks that end with a panic count as well: define relies on it that a variable
	// has given up its claims, wherever the function sets it again.
	recovered := c.afterRecover()
	for _, b := range c.rpo {
		live, wait := liveOut(b), waitsAfter(b)
		for i, e := range b.Succs {
			if b.Kind == BlockDefer && i == 1 {
				continue // see atEdge
			}
			if dead := live &^ liveIn[e.b.ID] & free; dead != 0 {
				c.frame.edge[Edge{b, i}] = dead
				if waits[e.b.ID] {
					c.frame.vars |= dead
				}
			}
		}
		u.backward(b, live, func(v *Value, live varSet) {
			use, def := u.effect(v)
			switch {
			case v.Op == OpVarDef:
			case v.Op == OpMakeResult:
				c.frame.atExit[v.ID] = use
				if recovered[b.ID] {
					c.frame.atExit[v.ID] = ^varSet(0)
				}
			default:
				if dead := (use | def) &^ live & free; dead != 0 {
					c.frame.after[v.ID] = dead
					if wait {
						c.frame.vars |= dead
					}
				}
			}
			wait = wait || canWait(v)
		})
	}
}

// check verifies that the variables have given up their claims on every way to a place
// where define and exit rely on it.
func (u *varUses) check() {
	c := u.c
	hasIn := make([]varSet, c.f.NumBlocks()) // by block ID: the variables that can have claims
	for changed := true; changed; {
		changed = false
		for _, b := range c.rpo {
			has := hasIn[b.ID]
			for _, v := range c.seq[b.ID] {
				switch {
				case v.Op == OpVarDef:
					if c.setBy(v) != nil {
						break // the Move gives up what the variable has
					}
					x := c.set(v.Aux.(*ir.Name))
					if has&x&c.frame.vars != 0 {
						v.Fatalf("claims: %v still has claims when it is set again", v.Aux)
					}
					has &^= x
				case v.Op == OpMakeResult:
					if has&c.frame.vars&^c.frame.atExit[v.ID] != 0 {
						v.Fatalf("claims: a variable still has claims at a return")
					}
				case isDeferReturn(v):
					has = ^varSet(0) // perhaps after a panic
				default:
					use, def := u.effect(v)
					has = (has | use | def) &^ c.frame.after[v.ID]
				}
			}
			for i, e := range b.Succs {
				out := has &^ c.frame.edge[Edge{b, i}]
				if b.Kind == BlockDefer && i == 1 {
					out = ^varSet(0)
				}
				if out&^hasIn[e.b.ID] != 0 {
					hasIn[e.b.ID] |= out
					changed = true
				}
			}
		}
	}
}

// isDeferReturn reports whether v is a call of runtime.deferreturn. A function that has
// recovered from a panic goes on at one of these calls. The linker takes the first one
// in the code, which need not be that in block Func.DeferReturn.
func isDeferReturn(v *Value) bool { return isCall(v) && isSameCall(v.Aux, "runtime.deferreturn") }

// afterRecover returns the blocks, by ID, that the function can reach after it has
// recovered from a panic. Any variable can have claims there.
func (c *claimer) afterRecover() []bool {
	reached := make([]bool, c.f.NumBlocks())
	var work []*Block
	for _, b := range c.rpo {
		if slices.ContainsFunc(c.seq[b.ID], isDeferReturn) {
			reached[b.ID] = true
			work = append(work, b)
		}
	}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range b.Succs {
			if !reached[e.b.ID] {
				reached[e.b.ID] = true
				work = append(work, e.b)
			}
		}
	}
	return reached
}
