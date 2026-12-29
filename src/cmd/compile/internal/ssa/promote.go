// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"math/bits"
)

// A promoter replaces variables of the frame by SSA values.
type promoter struct {
	f     *Func
	vars  map[*ir.Name][]promotedWord // nil for one that has to stay
	words []*types.Type               // type by index of a word
}

// A promotedWord is a part of a variable that loads and stores access as a whole.
type promotedWord struct {
	off   int64
	typ   *types.Type
	index int // in promoter.words
}

// maxPromoted is the number of words that promote replaces in one function.
const maxPromoted = 64

// promote replaces variables of the frame with pointers by SSA values if the
// function uses their address only to load and store single words. Such variables
// come from methods with a pointer receiver that have been inlined.
//
// Without claims this would save little. But a variable in memory has claims on
// what it refers to, and a value can do with a loan.
func promote(f *Func) {
	if !base.Claims() {
		return
	}
	p := &promoter{f: f, vars: make(map[*ir.Name][]promotedWord)}
	p.find()
	if len(p.words) > 0 {
		deadcode(f) // storeOrder needs every memory operation to be in use
		p.replace()
		phielim(f)
		deadcode(f)
	}
}

// address returns the variable that ptr is an address in, and the offset. It
// returns nil if ptr is something else, or not computed in the simplest way.
func (p *promoter) address(ptr *Value) (name *ir.Name, off int64) {
	for {
		switch ptr.Op {
		case OpOffPtr:
			off += ptr.AuxInt
		case OpCopy:
		case OpLocalAddr:
			return ptr.Aux.(*ir.Name), off
		default:
			return nil, 0
		}
		ptr = ptr.Args[0]
	}
}

// find finds the variables to replace, and their words.
func (p *promoter) find() {
	f := p.f
	keep := func(name *ir.Name) {
		if name != nil {
			p.vars[name] = nil
		}
	}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op != OpLocalAddr {
				continue
			}
			name := v.Aux.(*ir.Name)
			if _, ok := p.vars[name]; !ok {
				p.vars[name] = nil
				if name.Type().HasPointers() && !name.IsOutputParamHeapAddr() &&
					(name.Class == ir.PAUTO || name.Class == ir.PPARAM && len(ParamAssignmentForArgName(f, name).Registers) > 0) {
					p.vars[name] = []promotedWord{}
				}
			}
		}
	}

	type zeroed struct {
		name     *ir.Name
		off, end int64
	}
	var zeros []zeroed
	for _, b := range f.Blocks {
		for _, v := range b.ControlValues() {
			name, _ := p.address(v)
			keep(name)
		}
		for _, v := range b.Values {
			switch v.Op {
			case OpOffPtr, OpCopy, OpLocalAddr:
				continue // what uses them counts
			case OpVarLive:
				keep(v.Aux.(*ir.Name))
				continue
			}
			for i, a := range v.Args {
				name, off := p.address(a)
				switch {
				case name == nil:
				case v.Op == OpLoad:
					p.access(name, off, v.Type)
				case v.Op == OpStore && i == 0:
					t := v.Aux.(*types.Type)
					if countedPointer(t) != countedPointer(v.Args[1].Type) {
						// An integer in a slot, as with reflect.SliceHeader. As
						// a value it would have no claim.
						keep(name)
						continue
					}
					p.access(name, off, t)
				case v.Op == OpZero && i == 0:
					zeros = append(zeros, zeroed{name, off, off + v.AuxInt})
				default:
					keep(name)
				}
			}
		}
	}
	for _, z := range zeros {
		for _, w := range p.vars[z.name] {
			if end := w.off + w.typ.Size(); w.off < z.end && z.off < end && (w.off < z.off || z.end < end) {
				keep(z.name) // zeroes a part of a word
				break
			}
		}
	}

	// After a recovered panic the function goes on in this block, and nothing says
	// which values the variables had when it happened.
	if r := f.DeferReturn; r != nil {
		seen := map[*Block]bool{r: true}
		for work := []*Block{r}; len(work) > 0; {
			b := work[len(work)-1]
			work = work[:len(work)-1]
			for _, v := range b.Values {
				if v.Op == OpLocalAddr {
					keep(v.Aux.(*ir.Name))
				}
			}
			for _, e := range b.Succs {
				if !seen[e.b] {
					seen[e.b] = true
					work = append(work, e.b)
				}
			}
		}
	}

	// In the order of the function, so that the result is always the same.
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op != OpLocalAddr {
				continue
			}
			name := v.Aux.(*ir.Name)
			words := p.vars[name]
			if len(words) == 0 || words[0].index >= 0 {
				continue
			}
			if len(p.words)+len(words) > maxPromoted {
				keep(name)
				continue
			}
			for i := range words {
				words[i].index = len(p.words)
				p.words = append(p.words, words[i].typ)
			}
		}
	}
}

// access notes an access to a word of a variable.
func (p *promoter) access(name *ir.Name, off int64, t *types.Type) {
	words := p.vars[name]
	if words == nil {
		return
	}
	if !countedPointer(t) && !t.IsInteger() && !t.IsBoolean() && !t.IsFloat() || t.IsStruct() || t.IsArray() {
		p.vars[name] = nil
		return
	}
	for _, w := range words {
		if off >= w.off+w.typ.Size() || w.off >= off+t.Size() {
			continue
		}
		if off != w.off || t.Size() != w.typ.Size() || countedPointer(t) != countedPointer(w.typ) || t.IsBoolean() != w.typ.IsBoolean() || t.IsFloat() != w.typ.IsFloat() {
			p.vars[name] = nil
		}
		return
	}
	p.vars[name] = append(words, promotedWord{off, t, -1})
}

// word returns the word of a variable at ptr, or nil if that is not one to replace.
func (p *promoter) word(ptr *Value) *promotedWord {
	name, off := p.address(ptr)
	if name == nil {
		return nil
	}
	words := p.vars[name]
	for i := range words {
		if words[i].off == off {
			return &words[i]
		}
	}
	return nil
}

// effect calls set for the words that v writes, with nil for zero.
func (p *promoter) effect(v *Value, set func(word int, val *Value)) (found bool) {
	switch v.Op {
	case OpStore:
		if w := p.word(v.Args[0]); w != nil {
			set(w.index, v.Args[1])
			return true
		}
	case OpZero:
		if name, off := p.address(v.Args[0]); name != nil {
			for _, w := range p.vars[name] {
				if off <= w.off && w.off < off+v.AuxInt {
					set(w.index, nil)
				}
			}
			return p.vars[name] != nil
		}
	case OpVarDef:
		words := p.vars[v.Aux.(*ir.Name)]
		for _, w := range words {
			set(w.index, nil)
		}
		return words != nil
	}
	return false
}

// replace replaces the variables.
func (p *promoter) replace() {
	f := p.f
	po := f.postorder()
	order := make([][]*Value, f.NumBlocks())
	sset := f.newSparseSet(f.NumValues())
	defer f.retSparseSet(sset)
	storeNumber := f.Cache.allocInt32Slice(f.NumValues())
	defer f.Cache.freeInt32Slice(storeNumber)

	// Words that a block reads before it writes them, and those that it writes.
	reads, writes := make([]uint64, f.NumBlocks()), make([]uint64, f.NumBlocks())
	for _, b := range po {
		order[b.ID] = storeOrder(b.Values, sset, storeNumber)
		for _, v := range order[b.ID] {
			if v.Op == OpLoad {
				if w := p.word(v.Args[0]); w != nil {
					reads[b.ID] |= 1 << w.index &^ writes[b.ID]
				}
			}
			p.effect(v, func(word int, _ *Value) { writes[b.ID] |= 1 << word })
		}
	}
	live := reads // at the start of each block
	for changed := true; changed; {
		changed = false
		for _, b := range po {
			in := live[b.ID]
			for _, e := range b.Succs {
				in |= live[e.b.ID] &^ writes[b.ID]
			}
			if in != live[b.ID] {
				live[b.ID] = in
				changed = true
			}
		}
	}

	zero := func(word int) *Value {
		switch t := p.words[word]; {
		case countedPointer(t):
			return f.ConstNil(t)
		case t.IsBoolean():
			return f.ConstBool(t, false)
		case t.IsFloat() && t.Size() == 4:
			return f.ConstFloat32(t, 0)
		case t.IsFloat():
			return f.ConstFloat64(t, 0)
		case t.Size() == 1:
			return f.ConstInt8(t, 0)
		case t.Size() == 2:
			return f.ConstInt16(t, 0)
		case t.Size() == 4:
			return f.ConstInt32(t, 0)
		default:
			return f.ConstInt64(t, 0)
		}
	}
	ends := make([][]*Value, f.NumBlocks()) // by word, nil for zero
	type wordPhi struct {
		phi  *Value
		word int
	}
	var phis []wordPhi
	for i := len(po) - 1; i >= 0; i-- {
		b := po[i]
		vals := make([]*Value, len(p.words))
		switch {
		case len(b.Preds) == 1:
			copy(vals, ends[b.Preds[0].b.ID])
		case len(b.Preds) > 1:
			for in := live[b.ID]; in != 0; in &= in - 1 {
				word := bits.TrailingZeros64(in)
				vals[word] = b.NewValue0(b.Pos.WithNotStmt(), OpPhi, p.words[word])
				phis = append(phis, wordPhi{vals[word], word})
			}
		}
		for _, v := range order[b.ID] {
			if v.Op == OpLoad {
				w := p.word(v.Args[0])
				if w == nil {
					continue
				}
				val := vals[w.index]
				if val == nil {
					val = zero(w.index)
				}
				v.copyOf(val)
				continue
			}
			if p.effect(v, func(word int, val *Value) { vals[word] = val }) {
				v.copyOf(v.MemoryArg())
			}
		}
		ends[b.ID] = vals
	}
	for _, x := range phis {
		for _, e := range x.phi.Block.Preds {
			var val *Value
			if vals := ends[e.b.ID]; vals != nil { // else nothing reaches e.b
				val = vals[x.word]
			}
			if val == nil {
				val = zero(x.word)
			}
			x.phi.AddArg(val)
		}
	}
}
