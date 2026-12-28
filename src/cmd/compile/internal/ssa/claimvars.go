// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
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

// varSet is a set of variables of the frame. Bit frameVar.bit stands for a variable.
type varSet uint64

const maxVarSet = 64

// varUses says which variables the pointers of a function refer to.
type varUses struct {
	c *claimer

	// By value ID: the variables that the value can have an address in, and those
	// that it relies on because it was loaded from a slot and has no claim.
	addr, loan []varSet

	names  []*ir.Name        // by bit
	inner  [maxVarSet]varSet // by bit: the variables with an address in this one
	pinned varSet            // stay until the function returns
}

// frameEnds says where variables of the frame give up their claims before the function
// returns.
type frameEnds struct {
	vars   varSet          // the variables that do this
	after  map[ID]varSet   // by value: those that nothing uses after it
	edge   map[Edge]varSet // from a block and the index of its successor
	atExit map[ID]varSet   // by MakeResult: those that still have claims
}

// set returns the variable name as a set, which is empty if it always stays until the
// function returns.
func (c *claimer) set(name *ir.Name) varSet {
	if i, ok := c.varOf[name]; ok && c.vars[i].bit >= 0 {
		return 1 << c.vars[i].bit
	}
	return 0
}

// findFrameEnds finds out where claims of variables end.
func (c *claimer) findFrameEnds() {
	c.frame = frameEnds{after: map[ID]varSet{}, edge: map[Edge]varSet{}, atExit: map[ID]varSet{}}
	if !c.f.Config.optimize {
		return // for the debugger
	}
	u := &varUses{c: c}
	for i := range c.vars {
		v := &c.vars[i]
		if v.auto && v.drop && v.enter == enterZero && !v.name.OpenDeferSlot() && len(u.names) < maxVarSet {
			v.bit = len(u.names)
			u.names = append(u.names, v.name)
		}
	}
	if len(u.names) == 0 {
		return
	}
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
	u.findEnds()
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

func (u *varUses) pin(s varSet) bool {
	old := u.pinned
	u.pinned = u.closure(u.pinned | s)
	return u.pinned != old
}

// put notes that the memory at address ptr can have addresses in the variables of s.
func (u *varUses) put(ptr *Value, s varSet) bool {
	if s == 0 {
		return false
	}
	if base, _, _ := slotBase(ptr); base.Op == OpLocalAddr {
		if x := u.c.set(base.Aux.(*ir.Name)); x != 0 {
			i := bits.TrailingZeros64(uint64(x))
			old := u.inner[i]
			u.inner[i] |= s &^ x
			return u.inner[i] != old || x&u.pinned != 0 && u.pin(s)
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
	// A pointer that comes from memory at address a.
	load := func(a *Value) {
		inner := varSet(0)
		for s := u.addr[a.ID]; s != 0; s &= s - 1 {
			inner |= u.inner[bits.TrailingZeros64(uint64(s))]
		}
		addr |= u.closure(inner)
		if n := c.node[v.ID]; n < 0 || !c.nodes[n].claimed {
			loan |= u.addr[a.ID] | u.loan[a.ID]
		}
	}
	isPointer := v.Type.IsPtrShaped() || v.Type.IsUnsafePtr() || countedPointer(v.Type) ||
		int(v.ID) < len(c.address) && c.address[v.ID] != 0 // an integer that becomes a pointer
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
	case v.Op == OpStore:
		val := v.Args[1]
		changed = u.put(v.Args[0], u.addr[val.ID])
		if !c.hasSlots(v) {
			changed = u.pin(u.addr[val.ID]|u.loan[val.ID]) || changed
		}
	case v.Op == OpMove:
		inner := varSet(0)
		for s := u.addr[v.Args[1].ID]; s != 0; s &= s - 1 {
			inner |= u.inner[bits.TrailingZeros64(uint64(s))]
		}
		changed = u.put(v.Args[0], u.closure(inner))
		if v.Aux.(*types.Type).HasPointers() && !c.hasSlots(v) {
			changed = u.pin(u.addr[v.Args[1].ID]|u.loan[v.Args[1].ID]) || changed
		}
	case isCall(v):
		// Escape analysis does not know the calls that walk has made, such as that of
		// mapIterStart, which stores the address of the map in the iterator. Such a
		// function only stores something where an argument points to.
		direct := varSet(0)
		for _, a := range v.Args {
			direct |= u.addr[a.ID]
		}
		all := u.closure(direct)
		for s := direct; s != 0; s &= s - 1 {
			i := bits.TrailingZeros64(uint64(s))
			if more := all &^ (1 << i) &^ u.inner[i]; more != 0 {
				u.inner[i] |= more
				changed = true
			}
		}
		if all&u.pinned != 0 {
			changed = u.pin(all) || changed
		}
		for _, r := range c.results[v.ID] {
			if r.slot != nil {
				for _, a := range v.Args {
					changed = u.pin(u.addr[a.ID]|u.loan[a.ID]) || changed
				}
				break
			}
		}
	case v.Op == OpSelectN && isCall(v.Args[0]):
		if !isPointer {
			break
		}
		// The result can be computed from an argument. It is a loan of what the
		// function has loaded if it has no claim.
		var args varSet
		for _, a := range v.Args[0].Args {
			add(a)
		}
		args, addr = addr, u.closure(addr)
		if n := c.node[v.ID]; n >= 0 && !c.nodes[n].claimed {
			loan |= args
		} else {
			loan = 0
		}
	case strings.HasPrefix(v.Op.String(), "Atomic"):
		for _, a := range v.Args[1:] {
			changed = u.pin(u.addr[a.ID]) || changed
		}
		if isPointer && !v.Type.IsMemory() && !v.Type.IsTuple() {
			for _, a := range v.Args {
				changed = u.pin(u.addr[a.ID]|u.loan[a.ID]) || changed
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
			changed = u.pin(u.addr[a.ID]|u.loan[a.ID]) || changed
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
	args := v.Args
	if isCall(v) && callsOneOf(v.Aux.(*AuxCall), receivers) && len(args) > 1 {
		// The channel first, and then the address for the value.
		if base, off, exact := slotBase(args[1]); base.Op == OpLocalAddr && exact && off == 0 {
			def = c.set(base.Aux.(*ir.Name))
		}
	}
	for _, a := range args {
		use |= u.uses(a)
	}
	return use &^ def, def
}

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

// findEnds finds out where the uses end, given what the pointers refer to.
func (u *varUses) findEnds() {
	c := u.c
	free := varSet(1)<<len(u.names) - 1
	if len(u.names) == maxVarSet {
		free = ^varSet(0)
	}
	free &^= u.pinned
	if free == 0 {
		return
	}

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

	// It is only worth it if the function can take some time after the last use.
	recovered := c.afterRecover()
	for _, b := range c.rpo {
		if b.Kind == BlockExit {
			continue // panics; the claims are given up with the frame
		}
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
