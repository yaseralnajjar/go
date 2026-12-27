// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"math/bits"

	"cmd/compile/internal/ir"
)

// A slotSet is a set of slots.
type slotSet []uint64

func newSlotSet(g *Graph) slotSet { return make(slotSet, (len(g.Slots)+63)/64) }

func (s slotSet) has(id slotID) bool { return s[id/64]>>(id%64)&1 != 0 }
func (s slotSet) add(id slotID)      { s[id/64] |= 1 << (id % 64) }
func (s slotSet) remove(id slotID)   { s[id/64] &^= 1 << (id % 64) }

func (s slotSet) copy() slotSet { return append(slotSet(nil), s...) }

// union adds the elements of t and reports whether that changed s.
func (s slotSet) union(t slotSet) bool {
	changed := false
	for i, w := range t {
		if w&^s[i] != 0 {
			s[i] |= w
			changed = true
		}
	}
	return changed
}

func (s slotSet) each(f func(slotID)) {
	for i, w := range s {
		for ; w != 0; w &= w - 1 {
			f(slotID(i*64 + bits.TrailingZeros64(w)))
		}
	}
}

// eachUse calls f for every slot whose contents e reads, or may allow
// others to read by taking the address.
func (g *Graph) eachUse(e *Event, f func(slotID)) {
	use := func(r Ref) {
		if r.N != 0 {
			f(r.Slot)
		}
	}
	use(e.Src)
	use(e.Ptr)
	if c := e.Call; c != nil {
		use(c.Fun)
		for _, a := range c.Args {
			use(a)
		}
		for _, a := range c.Lent {
			use(a)
		}
	}
	if e.Op == OpReturn {
		for _, r := range g.Results {
			use(r)
		}
	}
}

// eachDef calls f for every slot whose previous contents e discards.
func (g *Graph) eachDef(e *Event, f func(slotID)) {
	def := func(r Ref) {
		if r.N != 0 && r.N == g.Slots[r.Slot].words.len() {
			f(r.Slot)
		}
	}
	if !e.Weak && !e.Maybe {
		def(e.Dst)
	}
	if e.Call != nil {
		for _, r := range e.Call.Results {
			def(r)
		}
	}
	for _, id := range e.Slots {
		f(id)
	}
}

// A liveness records, for each event, the slots whose contents may be
// read by name after the event completes, or through a pointer that is
// created after it. Contents that are read only through a pointer that
// exists already are not included. The solver finds those by following
// the pointers.
type liveness struct {
	entry []slotSet   // by block
	after [][]slotSet // by block and event
}

func (g *Graph) liveness() *liveness {
	l := &liveness{entry: make([]slotSet, len(g.Blocks)), after: make([][]slotSet, len(g.Blocks))}
	for i := range l.entry {
		l.entry[i] = newSlotSet(g)
	}
	for changed := true; changed; {
		changed = false
		for i := len(g.Blocks) - 1; i >= 0; i-- {
			if l.entry[i].union(l.block(g, g.Blocks[i], nil)) {
				changed = true
			}
		}
	}
	for i, b := range g.Blocks {
		l.after[i] = make([]slotSet, len(b.Events))
		l.block(g, b, l.after[i])
	}
	return l
}

// block returns the slots live on entry to b. If after is not nil it
// also records the slots live after each event.
func (l *liveness) block(g *Graph, b *Block, after []slotSet) slotSet {
	live := newSlotSet(g)
	for _, s := range b.Succs {
		live.union(l.entry[s.ID])
	}
	for i := len(b.Events) - 1; i >= 0; i-- {
		e := b.Events[i]
		if after != nil {
			after[i] = live.copy()
		}
		g.eachDef(e, live.remove)
		g.eachUse(e, live.add)
		if e.Fail {
			live.union(l.entry[g.Fail.ID])
		}
	}
	return live
}

// undefined returns an event that may refer to a variable before its
// declaration or after the end of its scope. The language does not allow
// such a program, so the graph must be wrong.
func (g *Graph) undefined() ir.Node {
	entry := make([]slotSet, len(g.Blocks))
	start := newSlotSet(g)
	for id, s := range g.Slots {
		if s.declared {
			start.add(slotID(id))
		}
	}
	entry[g.Entry.ID] = start
	work := []*Block{g.Entry}
	flow := func(to *Block, s slotSet) {
		if entry[to.ID] == nil {
			entry[to.ID] = s.copy()
		} else if !entry[to.ID].union(s) {
			return
		}
		work = append(work, to)
	}
	var bad ir.Node
	for len(work) != 0 && bad == nil {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		s := entry[b.ID].copy()
		for _, e := range b.Events {
			check := func(id slotID) {
				if s.has(id) && bad == nil {
					bad = e.Node
				}
			}
			g.eachUse(e, check)
			if e.Op == OpAddr {
				check(e.Src.Slot) // even if it has no words
			}
			for _, id := range e.Slots {
				if e.Op == OpDecl {
					s.remove(id)
				} else if g.Slots[id].declared {
					s.add(id)
				}
			}
		}
		for _, to := range b.Succs {
			flow(to, s)
		}
	}
	return bad
}
