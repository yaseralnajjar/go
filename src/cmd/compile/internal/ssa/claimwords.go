// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"iter"
	"math/bits"
	"slices"
	"strings"
)

// This file is the part of the pass claims that lets the runtime give up the
// claims of a frame that a panic or runtime.Goexit ends.
//
// The runtime cannot know which registers and spill slots have claims. So each
// claim that the function has during an operation that can panic is also in a
// claim word, which is a variable of the frame. A claim word is nil if it has no
// claim, so it says the same wherever the function stops. The function itself
// never reads it. Claims that do not exist at the same time can share a word.
//
// FUNCDATA_ClaimInfo tells the runtime where the words are, and the variables
// with slots. See ownunwind there.

// calmCalls are the functions of the runtime that do not panic, in the form of
// quietCalls. A function that reads or writes memory of the program can do that,
// as canFault says. The last three may too, but the write itself follows them.
var calmCalls = []string{
	"runtime.newobject", "runtime.mallocgc*", "runtime.convT*", "runtime.intstring", "runtime.deferproc*",
	"runtime.ownretain", "runtime.ownrelease", "runtime.ownclaimframe", "runtime.owndropframe", "runtime.ownnewproc",
	"runtime.ownjoin*", "runtime.ownstore", "runtime.ownput", "runtime.ownmove",
}

// canUnwind reports whether the function can end at v without a return.
func canUnwind(v *Value) bool {
	switch v.Op {
	case OpNilCheck, OpPanicBounds, OpPanicExtend:
		return true
	case OpLoad, OpDereference, OpStore, OpZero,
		OpLoadMasked8, OpLoadMasked16, OpLoadMasked32, OpLoadMasked64,
		OpStoreMasked8, OpStoreMasked16, OpStoreMasked32, OpStoreMasked64:
		return canFault(v.Args[0])
	case OpMove, OpMemEq:
		return canFault(v.Args[0]) || canFault(v.Args[1])
	}
	if isCall(v) {
		return !isTailCall(v) && !callsOneOf(v.Aux.(*AuxCall), calmCalls)
	}
	return strings.HasPrefix(v.Op.String(), "Atomic") // has no NilCheck
}

// canFault reports whether an access to memory at ptr, which is not nil, can panic.
// If a program calls debug.SetPanicOnFault, it can in memory that is not from Go,
// such as a mapped file.
func canFault(ptr *Value) bool {
	switch base, _, _ := slotBase(ptr); base.Op {
	case OpAddr, OpLocalAddr, OpSP, OpSB, OpGetClosurePtr:
		return false
	case OpSelectN:
		aux, ok := base.Args[0].Aux.(*AuxCall)
		return !ok || !callsOneOf(aux, []string{"runtime.newobject", "runtime.mallocgc*"})
	}
	return true
}

// callsOneOf reports whether aux is for one of the functions in names. A name
// that ends in a star stands for all functions with this prefix.
func callsOneOf(aux *AuxCall, names []string) bool {
	if aux.Fn == nil {
		return false
	}
	return slices.ContainsFunc(names, func(name string) bool {
		prefix, ok := strings.CutSuffix(name, "*")
		return ok && strings.HasPrefix(aux.Fn.Name, prefix) || aux.Fn.Name == name
	})
}

// and returns an iterator over the nodes that are in s and in t.
func (s nodeSet) and(t nodeSet) iter.Seq[int32] {
	return func(yield func(int32) bool) {
		for i, w := range s {
			for w &= t[i]; w != 0; w &= w - 1 {
				if !yield(int32(i*64 + bits.TrailingZeros64(w))) {
					return
				}
			}
		}
	}
}

// findWords gives a claim word to each node that needs one.
func (c *claimer) findWords() {
	// The nodes with a claim during an operation that can panic.
	need := make(nodeSet, c.words)
	live := make(nodeSet, c.words)
	for _, b := range c.rpo {
		moves := c.ending[b.ID].moves
		c.liveOut(b, live)
		c.backward(b, live, func(v *Value) {
			if !canUnwind(v) {
				return
			}
			for i, w := range live {
				need[i] |= w
			}
			if moves[v.ID] {
				return // has only the claim that moves; see isPanic
			}
			for _, n := range c.uses(v) {
				need.add(n)
			}
		})
	}
	any := false
	for i := range c.nodes {
		n := &c.nodes[i]
		if !n.claimed || n.leak {
			need.remove(int32(i))
		}
		any = any || need.has(int32(i))
	}
	if !any {
		return
	}

	// A phi is best in the word of its operands, since their claims move to it.
	into := map[int32]int32{} // from an operand to the phi
	for i := range int32(len(c.nodes)) {
		if v := c.nodes[i].v; need.has(i) && v.Op == OpPhi {
			for j := range v.Block.Preds {
				if m, _ := c.phiOperand(v, j); m >= 0 && need.has(m) {
					into[m] = i
				}
			}
		}
	}

	// The blocks are in an order in which all nodes that are live at the start
	// of a block have their words already.
	var users []int32 // by word: the node that has it now, or nodeNone
	give := func(n int32) {
		var hints []int32
		if v := c.nodes[n].v; v.Op == OpPhi {
			for j := range v.Block.Preds {
				if m, _ := c.phiOperand(v, j); m >= 0 {
					hints = append(hints, c.nodes[m].word)
				}
			}
		}
		if phi, ok := into[n]; ok {
			hints = append(hints, c.nodes[phi].word)
		}
		word := int32(slices.Index(users, nodeNone))
		for _, w := range hints {
			if w >= 0 && users[w] == nodeNone {
				word = w
				break
			}
		}
		if word < 0 {
			word = int32(len(users))
			users = append(users, nodeNone)
		}
		c.nodes[n].word = word
		users[word] = n
	}
	for _, b := range c.rpo {
		for w := range users {
			users[w] = nodeNone
		}
		for n := range c.liveIn[b.ID].and(need) {
			users[c.nodes[n].word] = n
		}
		moves := c.ending[b.ID].moves
		for _, v := range c.seq[b.ID] {
			for _, n := range c.ending[b.ID].dead[v.ID] {
				if w := c.nodes[n].word; w >= 0 && c.def[v.ID] != n {
					users[w] = nodeNone
				}
			}
			if moves[v.ID] {
				if w := c.nodes[c.node[c.consumed(v).ID]].word; w >= 0 {
					users[w] = nodeNone
				}
			}
			if n := c.def[v.ID]; n >= 0 && need.has(n) {
				give(n)
			}
		}
	}

	// After a recovery the function goes on behind a call of deferreturn. Only
	// the held nodes still exist then. The runtime has given up all others.
	order := make([]int32, 0, len(users)) // the words in the order of the variables
	held := make([]bool, len(users))
	for _, n := range c.held {
		if w := c.nodes[n].word; w >= 0 {
			held[w] = true
		}
	}
	for _, late := range []bool{false, true} {
		for w := range int32(len(users)) {
			if held[w] == late {
				order = append(order, w)
			}
		}
		if !late {
			c.f.ClaimWords = len(order)
		}
	}
	index := make([]int32, len(users))
	for i, w := range order {
		index[w] = int32(i)
		c.wordVars = append(c.wordVars, c.f.NewLocal(c.f.Entry.Pos, types.Types[types.TUNSAFEPTR]))
	}
	for i := range c.nodes {
		if n := &c.nodes[i]; n.word >= 0 {
			n.word = index[n.word]
		}
	}
}

// setWord stores ptr in a claim word.
func (c *claimer) setWord(pos src.XPos, word int32, ptr *Value) {
	c.stats.words++
	name := c.wordVars[word]
	c.mem = c.b.NewValue3A(pos, OpStore, types.TypeMem, name.Type(), c.addr(pos, name), ptr, c.mem)
	c.wordOf[c.mem] = word
}

// removeWords removes the stores to claim words that no operation can see, because
// the function returns or stores in the word again before it can panic.
func (c *claimer) removeWords() {
	if len(c.wordVars) == 0 {
		return
	}
	size := (len(c.wordVars) + 63) / 64
	seenIn := make([]nodeSet, c.f.NumBlocks()) // by block ID: the words that count at the start
	for _, b := range c.f.Blocks {
		seenIn[b.ID] = make(nodeSet, size)
	}
	seen := make(nodeSet, size)
	scan := func(b *Block, unseen func(v *Value)) {
		clear(seen)
		for _, e := range b.Succs {
			for i, w := range seenIn[e.b.ID] {
				seen[i] |= w
			}
		}
		for i := len(b.Values) - 1; i >= 0; i-- {
			v := b.Values[i]
			if word, ok := c.wordOf[v]; ok {
				if !seen.has(word) && unseen != nil {
					unseen(v)
				}
				seen.remove(word)
			} else if canUnwind(v) {
				for i := range seen {
					seen[i] = ^uint64(0)
				}
			}
		}
	}
	order := c.f.postorder()
	for changed := true; changed; {
		changed = false
		for _, b := range order {
			scan(b, nil)
			if !slices.Equal(seen, seenIn[b.ID]) {
				copy(seenIn[b.ID], seen)
				changed = true
			}
		}
	}
	for _, b := range order {
		scan(b, func(v *Value) {
			c.stats.words--
			v.copyOf(v.MemoryArg())
		})
	}
}

// setWords stores the claims of the given nodes in their words.
func (c *claimer) setWords(pos src.XPos, list []int32) {
	for _, n := range list {
		if w := c.nodes[n].word; w >= 0 {
			c.setWord(pos, w, c.nodes[n].v)
		}
	}
}

// clearWord clears the word of node n, whose claim ends or moves. This is not
// necessary if the word gets another claim before the function can panic.
func (c *claimer) clearWord(pos src.XPos, n int32) {
	if w := c.nodes[n].word; w >= 0 && !c.isNext(w) {
		c.setWord(pos, w, c.f.ConstNil(types.Types[types.TUNSAFEPTR]))
	}
}

// isNext reports whether one of the nodes in c.next has the given word.
func (c *claimer) isNext(word int32) bool {
	return c.last || slices.ContainsFunc(c.next, func(n int32) bool { return c.nodes[n].word == word })
}

// phiWords writes the claims of the phis at the start of block b to their words.
// The claims of their operands have moved, so it also clears the words of those.
func (c *claimer) phiWords(b *Block) {
	if len(c.wordVars) == 0 {
		return
	}
	pos := b.Pos.WithNotStmt()
	free := map[int32]bool{} // words that had claims before that have moved
	taken := make([]bool, len(c.wordVars))
	for n := range c.liveIn[b.ID].and(c.bits) {
		if w := c.nodes[n].word; w >= 0 {
			taken[w] = true
		}
	}
	for _, phi := range c.seq[b.ID] {
		if phi.Op != OpPhi {
			break
		}
		n := c.def[phi.ID]
		if n < 0 || !c.nodes[n].claimed {
			continue
		}
		word := c.nodes[n].word
		inPlace := true
		for i := range b.Preds {
			m, _ := c.phiOperand(phi, i)
			moves := m >= 0 && slices.Contains(c.taken[Edge{b, i}], n)
			if moves && c.nodes[m].word >= 0 {
				free[c.nodes[m].word] = true
			}
			if !moves || c.nodes[m].word != word {
				inPlace = false
			}
		}
		if word >= 0 {
			taken[word] = true
			if !inPlace {
				c.setWord(pos, word, phi)
			}
		}
	}
	for w := range int32(len(c.wordVars)) {
		if free[w] && !taken[w] {
			c.setWord(pos, w, c.f.ConstNil(types.Types[types.TUNSAFEPTR]))
		}
	}
}
