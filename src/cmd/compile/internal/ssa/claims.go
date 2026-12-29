// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/bitvec"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typebits"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"cmd/internal/src"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"strings"
)

// This file has the pass that makes compiled code count the claims on objects
// (-d=ownclaims). It takes the place of the pass writebarrier.
//
// A claim is the right to use an object. An object whose last claim is given
// up is dropped: the pointers in it give up their claims, and its memory is
// free. These hold claims:
//
//   - Slots. A slot is a word of memory that has a pointer according to its
//     type: in the heap, in a global, or in a variable of the frame that is
//     memory. A slot that refers to its own object does not count.
//   - Pointers in SSA values, but only where this pass decides so.
//   - Results of calls, which go to the caller. Arguments are only lent: the
//     caller has to see to it that they stay good until the call returns.
//
// What the pass does with slots is simple. It passes every write of a pointer
// to a runtime function that claims the new value and gives up the old one.
// Variables of the frame are zeroed at the entry of the function, so that they
// always have an old value, and give up what they have at the exits.
//
// SSA values are where claims can be saved. The pass divides the pointers of a
// function into nodes. A node is the origin of a pointer. Pointers that are
// computed from another one belong to its node. A node is one of
//
//   - static: nil, and addresses of globals and of the frame. Not counted.
//   - a parameter: lent to this function until it returns.
//   - a result of a call: a claim that this function has to give up.
//   - a loan: a pointer that was loaded from a slot. The slot has a claim, and
//     the pointer is good as long as the slot is not overwritten.
//   - a phi.
//
// Loans need a claim of their own only if they are used after, or by, an
// operation that can overwrite slots that this function does not know. If a
// loan needs none, the object with its slot has to stay. So a node for such an
// object counts as used wherever the loan is used.
//
// A phi can merge pointers that need no claim with others that have one, or that
// rely on one. Then it gets a companion, a second phi that has just these claims,
// and is nil where there is none. The phi itself is a loan that relies on it.
//
// A claim is given up directly after the last use, on every path. If the last
// use is one that needs a claim, such as a store or a return, the claim moves.

// Values of claimer.node other than the index of a node. An integer has nodeMany
// if it is computed from different addresses, or from one that nobody knows. A
// pointer gets a node of its own then.
const (
	nodeUnset  int32 = -5 // not known yet
	nodeMany   int32 = -4
	nodeNone   int32 = -3 // not a pointer, and not computed from one
	nodeStatic int32 = -2
	nodeParam  int32 = -1
)

// A claimNode is a pointer that may need a claim.
type claimNode struct {
	v       *Value
	dep     int32 // for a loan: the node through which it was loaded; for a phi: its companion
	phi     int32 // for a companion: the phi
	word    int32 // the claim word, or -1; see findWords
	claimed bool  // has a claim of its own
	leak    bool  // is never given up, because the uses are not known
	takes   bool  // for a phi: is stored or returned, so that a claim is of use
}

// A nodeSet is a set of nodes.
type nodeSet []uint64

func (s nodeSet) has(n int32) bool { return s[n/64]>>(n%64)&1 != 0 }
func (s nodeSet) add(n int32)      { s[n/64] |= 1 << (n % 64) }
func (s nodeSet) remove(n int32)   { s[n/64] &^= 1 << (n % 64) }

// A frameVar is a variable of the frame whose pointers are slots.
type frameVar struct {
	name  *ir.Name
	enter frameEnter
	drop  bool // give up the claims at the exits
	auto  bool // the program or walk has made it, and it is neither parameter nor result
	bit   int  // in a varSet, or -1; see claimvars.go
}

type frameEnter uint8

const (
	enterZero   frameEnter = iota // zero the variable
	enterStored                   // a parameter that the entry block stores from registers
	enterClaim                    // a parameter that the caller has put into memory
)

// A memResult is a result of a call that is in memory. The memory belongs to
// the next call, so the result is copied to the frame.
type memResult struct {
	off  int64
	typ  *types.Type
	copy *ir.Name // not a slot
	slot *ir.Name // a frameVar, nil for a type without pointers
}

type claimer struct {
	f      *Func
	sp, sb *Value
	sdom   SparseTree
	rpo    []*Block

	all   bool                  // claim every loan and move no claims, to compare with
	lends bool                  // the results of this function are loans
	lent  [maxLentResult]uint32 // not 0 for the results in registers that are loans; see ClaimFacts

	seq [][]*Value // by block ID: the values in the order of their effects
	pos []int32    // by value ID: index in seq

	address []addressUse // by value ID, of integers

	node  []int32 // by value ID
	def   []int32 // by value ID: the node that the value defines, or nodeNone
	nodes []claimNode
	held  []int32 // nodes that the code after a recovered panic uses

	vars    []frameVar
	varOf   map[*ir.Name]int
	plain   map[ID]bool        // stores of parameters to words that are not slots
	results map[ID][]memResult // by ID of a call
	pending map[ID][]int32     // by ID of a call or Convert: nodes that it uses besides its operands
	fresh   []bool             // by value ID: a write to words that are zero
	ends    []bool             // by value ID: the operation can end loans
	loud    bool               // the function can end loans of its callers

	words  int
	liveIn []nodeSet // by block ID, without the phis of the block
	bits   nodeSet   // claimed nodes
	buf    []int32

	frame    frameEnds
	ending   []blockEnds       // by block ID
	edges    map[Edge]edgeCode // from a block and the index of its successor
	taken    map[Edge][]int32  // by a block and the index of its predecessor: the phis that take over claims
	wordVars []*ir.Name        // claim words
	wordOf   map[*Value]int32  // the word that a Store is for

	// While writing the new code.
	b      *Block
	mem    *Value
	out    []*Value // by block ID: the memory at the end
	memPhi []*Value // by block ID
	area   []memResult
	next   []int32 // nodes that get their words before the function can panic
	last   bool    // the function cannot panic any more
	stats  claimStats
}

type claimStats struct {
	nodes, retain, release, store, moved, bulk, words int
}

// claims is the pass.
func claims(f *Func) {
	c := &claimer{
		f:       f,
		all:     base.Debug.OwnClaims > 1,
		varOf:   map[*ir.Name]int{},
		plain:   map[ID]bool{},
		results: map[ID][]memResult{},
		pending: map[ID][]int32{},
		wordOf:  map[*Value]int32{},
	}
	fn := f.OwnAux.Fn
	if fn != nil {
		_, c.lends = lentResult(f.OwnAux)
		c.lends = c.lends && f.OwnAux.ABI() != f.ABI0
	}
	deadcode(f) // fuse can leave blocks that nothing reaches
	if !c.all {
		c.useLent()
	}
	c.sp, c.sb = f.spSb()
	c.joinFamilies()
	c.convertStored()
	c.order()
	c.sdom = f.Sdom()
	c.findVars()
	c.findNodes()
	c.findFresh()
	if fn != nil {
		c.lent = loadFacts(&lentFacts, fn).Lent
		if c.lent == [maxLentResult]uint32{} {
			foundFacts.Store(fn, ClaimFacts{Quiet: !c.all && !c.loud && !f.fe.Func().HasDefer(), Lent: c.tryLent()})
		}
	}
	c.findTakers()
	c.findClaims()
	if c.lent != [maxLentResult]uint32{} && c.lent != c.findLent() {
		f.Fatalf("claims: cannot lend the results as %s", fn)
	}
	c.findFrameEnds()
	c.findEnds()
	c.findWords()
	c.rewrite()
	if f.pass.debug > 0 {
		s := &c.stats
		fmt.Printf("claims %s: %d pointers, %d claims, %d releases, %d moved, %d stores, %d bulk, %d stores to %d words\n", f.Name, s.nodes, s.retain, s.release, s.moved, s.store, s.bulk, s.words, len(c.wordVars))
	}
}

// countedPointer reports whether a value of type t is a pointer that can refer
// to the heap. It can be the only field of a struct.
func countedPointer(t *types.Type) bool {
	return (t.IsPtrShaped() || t.IsStruct() || t.IsArray()) && t.Size() == int64(types.PtrSize) && t.HasPointers()
}

// appendCountedRegs appends for each register that a value of type t takes as
// a parameter or a result whether it has a pointer that counts. The registers
// are those of abi.RegisterTypes. The type word of an interface does not count.
func appendCountedRegs(regs []bool, t *types.Type) []bool {
	if t.Size() == 0 {
		return regs
	}
	switch t.Kind() {
	case types.TARRAY:
		for range t.NumElem() {
			regs = appendCountedRegs(regs, t.Elem())
		}
		return regs
	case types.TSTRUCT:
		if t.IsSIMD() {
			return append(regs, false)
		}
		for _, f := range t.Fields() {
			regs = appendCountedRegs(regs, f.Type)
		}
		return regs
	case types.TSLICE:
		return append(regs, true, false, false)
	case types.TSTRING:
		return append(regs, true, false)
	case types.TINTER:
		return append(regs, false, true)
	}
	if t.IsComplex() || t.Size() > int64(types.RegSize) {
		return append(regs, false, false)
	}
	return append(regs, countedPointer(t))
}

// lentResult reports whether the results of a function are loans, although
// results are claims in general. arg is the index of the argument that refers
// to the storage of the result, or -1 if the caller must not rely on one.
func lentResult(aux *AuxCall) (arg int, ok bool) {
	if aux.Fn == nil {
		return 0, false
	}
	if aux.ABI().Which() == obj.ABI0 {
		return -1, true // assembly code
	}
	name := aux.Fn.Name
	switch {
	case strings.HasPrefix(name, "runtime.mapaccess"),
		strings.HasPrefix(name, "runtime.mapassign"),
		name == "reflect.mapaccess",
		name == "reflect.mapaccess_faststr":
		return 1, true
	case name == "runtime.slicebytetostringtmp":
		return 0, true
	case name == "internal/abi.NewName":
		return 0, false // the only function there that allocates
	case strings.HasPrefix(name, "internal/abi."):
		return -1, true // compiled without claims
	}
	return 0, false
}

// quietCalls are the functions of the runtime that neither give up claims of
// slots that exist nor let other goroutines do so. A name that ends in a star
// stands for all functions with this prefix.
var quietCalls = []string{
	"runtime.newobject", "runtime.mallocgc*", "runtime.makeslice*", "runtime.makechan*", "runtime.makemap*",
	"runtime.convT*", "runtime.concat*", "runtime.growslice", "runtime.growsliceNoAlias", "runtime.intstring",
	"runtime.slicebytetostring*", "runtime.stringto*", "runtime.slicerunetostring",
	"runtime.memequal*", "runtime.strequal", "runtime.interequal", "runtime.nilinterequal", "runtime.efaceeq", "runtime.ifaceeq",
	"runtime.cmpstring", "runtime.memmove", "runtime.memclrNoHeapPointers", "runtime.decoderune", "runtime.countrunes",
	"runtime.mapaccess*", "runtime.typeAssert", "runtime.interfaceSwitch", "runtime.assertE2I*",
	"runtime.panic*", "runtime.gopanic", "runtime.ownclaimframe", "runtime.ownjoin*", "type:.eq.*", "type:.hash.*",
	"runtime.memhash*", "runtime.strhash*", "runtime.interhash", "runtime.nilinterhash", "internal/runtime/maps.memHash*", "internal/bytealg.*",
}

// isCall reports whether v is a call with an AuxCall.
func isCall(v *Value) bool {
	_, ok := v.Aux.(*AuxCall)
	return ok && v.Op.IsCall()
}

// isNewMemory reports whether v is a call result that points to new memory in the
// heap, which is zero.
func isNewMemory(v *Value) bool {
	if v.Op != OpSelectN || !isCall(v.Args[0]) {
		return false
	}
	fn := v.Args[0].Aux.(*AuxCall).Fn
	return fn != nil && (fn.Name == "runtime.newobject" || strings.HasPrefix(fn.Name, "runtime.makeslice") && fn.Name != "runtime.makeslicecopy")
}

func isTailCall(v *Value) bool {
	return v.Op == OpTailCall || v.Op == OpTailCallInter
}

// isOutgoing reports whether ptr is an address in the area for the arguments
// and results of calls.
func isOutgoing(ptr *Value) bool {
	for ptr.Op == OpOffPtr || ptr.Op == OpCopy {
		ptr = ptr.Args[0]
	}
	return ptr.Op == OpSP
}

// slotBase returns the value that ptr was computed from, and the offset to it
// if that is a constant.
func slotBase(ptr *Value) (base *Value, off int64, exact bool) {
	exact = true
	for {
		switch ptr.Op {
		case OpOffPtr:
			off += ptr.AuxInt
		case OpCopy, OpNilCheck:
		case OpAddPtr, OpPtrIndex, OpSubPtr:
			exact = false
		default:
			return ptr, off, exact
		}
		ptr = ptr.Args[0]
	}
}

// convertStored converts the integers that are stored as pointers. The compiler
// makes such stores for the field Data of a reflect.SliceHeader.
func (c *claimer) convertStored() {
	for _, b := range c.f.Blocks {
		for _, v := range b.Values {
			if v.Op == OpStore && v.Args[1].Type.IsInteger() && countedPointer(v.Aux.(*types.Type)) {
				ptr := b.NewValue2(v.Pos.WithNotStmt(), OpConvert, types.Types[types.TUNSAFEPTR], v.Args[1], v.MemoryArg())
				v.SetArg(1, ptr)
			}
		}
	}
}

// order puts the values of each block in an order in which they can be looked
// at as a sequential program. The results of a call directly follow it. The
// stores of the arguments for a call directly precede it.
func (c *claimer) order() {
	f := c.f

	// Put the results of calls into the block of the call, and make those that
	// deadcode has removed: they have claims that somebody has to give up.
	var moved []*Value
	for _, b := range f.Blocks {
		kept := b.Values[:0]
		for _, v := range b.Values {
			if v.Op == OpSelectN && v.Args[0].Block != b {
				moved = append(moved, v)
				continue
			}
			kept = append(kept, v)
		}
		clear(b.Values[len(kept):])
		b.Values = kept
	}
	for _, v := range moved {
		v.Block = v.Args[0].Block
		v.Block.Values = append(v.Block.Values, v)
	}
	selects := map[ID][]*Value{}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == OpSelectN {
				selects[v.Args[0].ID] = append(selects[v.Args[0].ID], v)
			}
		}
	}
	for _, b := range f.Blocks {
		for _, call := range slices.Clip(b.Values) {
			if !isCall(call) || isTailCall(call) || call.Type == types.TypeMem {
				continue
			}
			regs := []bool{}
			for _, p := range call.Aux.(*AuxCall).ABIInfo().OutParams() {
				if len(p.Registers) > 0 {
					regs = appendCountedRegs(regs, p.Type)
				}
			}
			has := func(i int) bool {
				return slices.ContainsFunc(selects[call.ID], func(v *Value) bool { return v.AuxInt == int64(i) })
			}
			for i, counted := range regs {
				if counted && !has(i) {
					v := b.NewValue1I(call.Pos.WithNotStmt(), OpSelectN, types.Types[types.TUNSAFEPTR], int64(i), call)
					selects[call.ID] = append(selects[call.ID], v)
				}
			}
			if !has(len(regs)) {
				v := b.NewValue1I(call.Pos.WithNotStmt(), OpSelectN, types.TypeMem, int64(len(regs)), call)
				selects[call.ID] = append(selects[call.ID], v)
			}
			// The memory first.
			slices.SortFunc(selects[call.ID], func(v, w *Value) int { return int(w.AuxInt - v.AuxInt) })
		}
	}

	c.rpo = slices.Clone(f.postorder())
	slices.Reverse(c.rpo)
	c.seq = make([][]*Value, f.NumBlocks())
	n := f.NumValues()
	c.pos = make([]int32, n)
	sset := f.newSparseSet(n)
	defer f.retSparseSet(sset)
	storeNumber := f.Cache.allocInt32Slice(n)
	defer f.Cache.freeInt32Slice(storeNumber)
	for _, b := range c.rpo {
		// storeOrder does not order the values between two stores.
		var seq []*Value
		values := storeOrder(b.Values, sset, storeNumber)
		placed := map[*Value]bool{}
		for _, v := range values {
			if v.Op == OpPhi {
				placed[v] = true
				seq = append(seq, v)
			}
		}
		var place func(v *Value)
		place = func(v *Value) {
			if v.Block != b || placed[v] {
				return
			}
			placed[v] = true
			for _, a := range v.Args {
				place(a)
			}
			switch {
			case v.Op == OpSelectN: // follows the call
			case isCall(v):
				seq = argumentsLast(seq, v)
				seq = append(seq, v)
				seq = append(seq, selects[v.ID]...)
			default:
				seq = append(seq, v)
			}
		}
		for _, v := range values {
			place(v)
		}
		for i, v := range seq {
			c.pos[v.ID] = int32(i)
		}
		c.seq[b.ID] = seq
	}
}

// argumentsLast moves the stores of the arguments for a call behind all other
// values of seq, so that code between them and the call is not needed.
func argumentsLast(seq []*Value, call *Value) []*Value {
	n := 0
	for m := call.MemoryArg(); m != nil && m.Block == call.Block && (m.Op == OpStore || m.Op == OpMove || m.Op == OpZero) && isOutgoing(m.Args[0]); m = m.MemoryArg() {
		n++
	}
	if n == 0 {
		return seq
	}
	isStore := func(v *Value) bool {
		return (v.Op == OpStore || v.Op == OpMove || v.Op == OpZero) && isOutgoing(v.Args[0])
	}
	first := len(seq)
	for left := n; left > 0; {
		first--
		if isStore(seq[first]) {
			left--
		}
	}
	tail := slices.Clone(seq[first:])
	seq = seq[:first]
	for _, v := range tail {
		if !isStore(v) {
			seq = append(seq, v)
		}
	}
	for _, v := range tail {
		if isStore(v) {
			seq = append(seq, v)
		}
	}
	return seq
}

// findVars finds the variables of the frame that have slots, and makes
// variables for the results of calls that are in memory.
func (c *claimer) findVars() {
	add := func(name *ir.Name, enter frameEnter, drop bool) {
		c.varOf[name] = len(c.vars)
		c.vars = append(c.vars, frameVar{name: name, enter: enter, drop: drop, bit: -1})
	}
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if v.Op != OpLocalAddr || v.Uses == 0 {
				continue
			}
			name := v.Aux.(*ir.Name)
			if _, ok := c.varOf[name]; ok || !name.Type().HasPointers() {
				continue
			}
			switch name.Class {
			case ir.PAUTO:
				add(name, enterZero, true)
				c.vars[len(c.vars)-1].auto = true
			case ir.PPARAM:
				switch {
				case len(ParamAssignmentForArgName(c.f, name).Registers) == 0:
					add(name, enterClaim, true)
				case c.isStored(name):
					add(name, enterStored, true)
				default:
					add(name, enterZero, true)
				}
			case ir.PPARAMOUT:
				// A result in memory goes to the caller with its claims.
				add(name, enterZero, name.IsOutputParamInRegisters())
			default:
				v.Fatalf("claims: unexpected variable %v", name)
			}
		}
	}
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if !isCall(v) || isTailCall(v) {
				continue
			}
			aux := v.Aux.(*AuxCall)
			for i, p := range aux.ABIInfo().OutParams() {
				if len(p.Registers) > 0 || p.Type.Size() == 0 {
					continue
				}
				r := memResult{off: aux.OffsetOfResult(int64(i)), typ: p.Type, copy: c.f.NewLocal(v.Pos, p.Type)}
				if p.Type.HasPointers() {
					r.slot = c.f.NewLocal(v.Pos, p.Type)
					add(r.slot, enterZero, true)
				}
				c.results[v.ID] = append(c.results[v.ID], r)
			}
		}
	}
}

// isStored reports whether the entry block stores all pointers of a parameter
// that arrives in registers before anything can look at them. This is not so if
// the function overwrites the parameter at once. Both words of an interface
// arrive as an unsafe.Pointer, but the type word is not a slot: isStored puts
// its store into plain.
func (c *claimer) isStored(name *ir.Name) bool {
	_, offs := ParamAssignmentForArgName(c.f, name).RegisterTypesAndOffsets()
	stored := map[int64]bool{} // for the slots
	for i, counted := range appendCountedRegs(nil, name.Type()) {
		if counted {
			stored[offs[i]] = false
		}
	}
	early := true
	for _, v := range c.seq[c.f.Entry.ID] {
		if isCall(v) || v.Op == OpNilCheck {
			early = false
		}
		if v.Op != OpStore || v.Args[1].Op != OpArgIntReg || !countedPointer(v.Aux.(*types.Type)) {
			continue
		}
		base, off, exact := slotBase(v.Args[0])
		if !exact || base.Op != OpLocalAddr || base.Aux != name {
			continue
		}
		if arg := v.Args[1].Aux.(*AuxNameOffset); arg.Name != name || arg.Offset != off {
			continue // another parameter that is assigned to this one
		}
		if _, ok := stored[off]; !ok {
			c.plain[v.ID] = true
		} else if early {
			stored[off] = true
		}
	}
	for _, ok := range stored {
		if !ok {
			return false
		}
	}
	return true
}

// slotVar returns the variable of the frame that ptr is an address in.
func (c *claimer) slotVar(ptr *Value) *frameVar {
	base, _, _ := slotBase(ptr)
	if base.Op != OpLocalAddr {
		return nil
	}
	if i, ok := c.varOf[base.Aux.(*ir.Name)]; ok {
		return &c.vars[i]
	}
	return nil
}

// hasSlots reports whether the Store, Move or Zero v has to be accounted. This
// is not so for the area for arguments, for variables that have no pointers
// according to their type, such as the record of a deferred call, and for the
// words that isStored has found.
func (c *claimer) hasSlots(v *Value) bool {
	base, _, _ := slotBase(v.Args[0])
	switch base.Op {
	case OpSP:
		return false
	case OpLocalAddr:
		return c.slotVar(v.Args[0]) != nil && !c.plain[v.ID]
	}
	return true
}

// An addressUse says what becomes of an integer that may be an address.
type addressUse uint8

const (
	addressArgument addressUse = iota + 1 // an argument of a call, perhaps a system call
	addressPointer                        // a pointer, perhaps after a calculation
)

// findAddresses finds the integers that a pointer or an argument of a call is
// computed from. Package unsafe allows calculations with the address of an object
// if the result is a pointer to it again. The object has to stay meanwhile.
func (c *claimer) findAddresses() {
	c.address = make([]addressUse, c.f.NumValues())
	var work []*Value
	add := func(v *Value, use addressUse) {
		if v.Type.IsInteger() && c.address[v.ID] < use {
			c.address[v.ID] = use
			work = append(work, v)
		}
	}
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			switch {
			case v.Op == OpConvert:
				add(v.Args[0], addressPointer)
			case isCall(v):
				for _, a := range v.Args {
					add(a, addressArgument)
				}
			}
		}
	}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		if v.Op == OpLoad || v.Op == OpSelectN {
			continue // not computed
		}
		for _, a := range v.Args {
			add(a, c.address[v.ID])
		}
	}
}

// flow returns the operands from which origin computes the node of v.
func (c *claimer) flow(v *Value) []*Value {
	if c.def[v.ID] >= 0 || !countedPointer(v.Type) && !v.Type.IsInteger() && !v.Type.IsPtrShaped() {
		return nil
	}
	switch v.Op {
	case OpPhi:
		return v.Args
	case OpCondSelect:
		return v.Args[:2]
	case OpOffPtr, OpAddPtr, OpSubPtr, OpPtrIndex, OpNilCheck, OpCopy, OpConvert:
		return v.Args[:1]
	case OpLoad, OpSelectN, OpSelect0, OpArg, OpArgIntReg:
		return nil
	}
	if c.address[v.ID] == 0 {
		return nil
	}
	return v.Args
}

// nodeLoops has what followLoops knows about the values, by ID.
type nodeLoops struct {
	level []int32 // the last call that the value was in
	index []int32 // the number of the value in that call; 0 for none, less for a loop that is complete
	calls int32
	loops int32
}

// followLoops computes the nodes of the values, which it takes loop by loop, each
// after the values that flow into it. If these all have one node, so has the
// loop. Otherwise the values where they enter get nodes of their own, and what
// is left of the loop is taken apart in the same way. This is how Braun et al.
// find phis that are not needed ("Simple and Efficient Construction of Static
// Single Assignment Form"). The depth is the number of loops that this has
// taken apart around the values.
func (c *claimer) followLoops(values []*Value, l *nodeLoops, depth int) {
	const maxDepth = 100 // for functions with thousands of labels
	if depth > maxDepth {
		for _, v := range values {
			c.node[v.ID] = nodeUnset
			if v.Op == OpPhi && countedPointer(v.Type) {
				c.node[v.ID] = c.own(v) // needed or not
			}
		}
		return
	}

	l.calls++
	level := l.calls
	for _, v := range values {
		l.level[v.ID], l.index[v.ID] = level, 0
	}

	// Tarjan's algorithm finds a loop after those that flow into it.
	var stack, done []*Value
	var ends []int // of the loops in done
	next := int32(0)
	var visit func(v *Value) int32
	visit = func(v *Value) int32 {
		next++
		index, low := next, next
		l.index[v.ID] = index
		stack = append(stack, v)
		for _, a := range c.flow(v) {
			switch i := l.index[a.ID]; {
			case l.level[a.ID] != level || i < 0:
			case i == 0:
				low = min(low, visit(a))
			default:
				low = min(low, i)
			}
		}
		if low == index {
			l.loops++
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				l.index[w.ID] = -l.loops
				done = append(done, w)
				if w == v {
					break
				}
			}
			ends = append(ends, len(done))
		}
		return low
	}
	for _, v := range values {
		if l.index[v.ID] == 0 {
			visit(v)
		}
	}

	start := 0
	for _, end := range ends {
		loop := done[start:end]
		start = end
		if v := loop[0]; len(loop) == 1 && !slices.Contains(c.flow(v), v) {
			c.node[v.ID] = c.origin(v)
			continue
		}
		id := l.index[loop[0].ID]
		inside := func(a *Value) bool { return l.level[a.ID] == level && l.index[a.ID] == id }
		n := nodeUnset
		for _, v := range loop {
			for _, a := range c.flow(v) {
				if !inside(a) {
					n = c.meet(v, n, c.node[a.ID])
				}
			}
		}
		var rest []*Value
		for _, v := range loop {
			pointer := countedPointer(v.Type)
			enters := n == nodeNone && pointer && v.Op == OpConvert // see origin
			if n == nodeMany {
				enters = slices.ContainsFunc(c.flow(v), func(a *Value) bool {
					return !inside(a) && c.node[a.ID] != nodeNone && c.node[a.ID] != nodeUnset
				})
			}
			switch {
			case enters && pointer:
				c.node[v.ID] = c.own(v)
			case enters:
				c.node[v.ID] = nodeMany
			case n == nodeMany:
				c.node[v.ID] = nodeUnset
				rest = append(rest, v)
			default:
				c.node[v.ID] = n
				rest = append(rest, v)
			}
		}
		if len(rest) < len(loop) {
			c.followLoops(rest, l, depth+1)
		}
	}
}

// findNodes finds the node of each pointer.
func (c *claimer) findNodes() {
	c.findAddresses()
	n := c.f.NumValues()
	c.node = make([]int32, n)
	c.def = make([]int32, n)
	for i := range c.node {
		c.node[i] = nodeUnset
		c.def[i] = nodeNone
	}
	var all []*Value
	for _, b := range c.rpo {
		all = append(all, c.seq[b.ID]...)
	}
	c.followLoops(all, &nodeLoops{level: make([]int32, n), index: make([]int32, n)}, 0)

	// This does not change much any more. A value that has got a node of its own
	// keeps it, needed or not, and an integer gets nodeMany if its node would
	// change again. So this ends.
	for changed := true; changed; {
		changed = false
		for _, b := range c.rpo {
			for _, v := range c.seq[b.ID] {
				n, old := c.origin(v), c.node[v.ID]
				if n == old {
					continue
				}
				if !countedPointer(v.Type) && old != nodeUnset && old != nodeNone {
					if old == nodeMany {
						continue
					}
					n = nodeMany
				}
				c.node[v.ID] = n
				changed = true
			}
		}
	}
	c.stats.nodes = len(c.nodes)

	// If a pointer is computed from a phi of several addresses, nobody can say
	// how long the objects have to stay.
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if v.Op != OpPhi || c.node[v.ID] != nodeMany || c.address[v.ID] != addressPointer {
				continue
			}
			for _, a := range v.Args {
				for _, n := range c.sources(a) {
					c.nodes[n].leak = true
				}
			}
		}
	}

	// The slot of a loan is in the object of the pointer that it is loaded
	// through. The address of the element of a map is a loan of the map.
	for i := range c.nodes {
		n := &c.nodes[i]
		n.dep = nodeNone
		switch v := n.v; v.Op {
		case OpLoad:
			n.dep = c.node[v.Args[0].ID]
			n.claimed = c.all
		case OpSelectN:
			args, lent := lenders(v)
			for _, a := range args {
				switch m := c.node[a.ID]; {
				case m < 0 || m == n.dep:
				case n.dep >= 0:
					lent = false // there is no way to say that it relies on both
				default:
					n.dep = m
				}
			}
			n.claimed = !lent || c.all
		case OpPhi:
			n.claimed = c.all
		default:
			n.claimed = true
		}
		if n.leak {
			n.claimed = true // a loan would end with the claim that it relies on
		}
	}

	// A call uses its arguments on the stack until it returns. If one is a copy of
	// an object, the pointers in it are good as long as that object has them.
	for _, b := range c.rpo {
		var stored []int32
		for _, v := range c.seq[b.ID] {
			switch {
			case (v.Op == OpStore && !c.hasSlots(v) || v.Op == OpMove && isOutgoing(v.Args[0])) && c.node[v.Args[1].ID] >= 0:
				stored = append(stored, c.node[v.Args[1].ID])
			case isCall(v) && len(stored) > 0:
				c.pending[v.ID] = stored
				stored = nil
			}
		}
	}

	// An integer that becomes a pointer with a claim of its own does not say to
	// which object it points. So all that it is computed from have to stay until
	// then.
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if v.Op == OpConvert && c.def[v.ID] >= 0 {
				c.pending[v.ID] = c.sources(v.Args[0])
			}
		}
	}
}

// sources returns the nodes that the integer v is computed from, as far as this
// is without phis. Package unsafe allows unsafe.Pointer(v.Pointer()) for a
// reflect.Value, and v can have the only claim on the object. So the operands of
// a call count as well.
func (c *claimer) sources(v *Value) []int32 {
	var list []int32
	add := func(n int32) {
		if n >= 0 && !slices.Contains(list, n) {
			list = append(list, n)
		}
	}
	work := []*Value{v}
	for i := 0; i < len(work); i++ {
		v := work[i]
		add(c.node[v.ID])
		switch {
		case countedPointer(v.Type) || v.Op == OpPhi:
		case v.Op == OpSelectN:
			for _, a := range v.Args[0].Args {
				add(c.node[a.ID])
			}
			for _, n := range c.pending[v.Args[0].ID] {
				add(n)
			}
		default:
			for _, a := range c.flow(v) {
				if !slices.Contains(work, a) {
					work = append(work, a)
				}
			}
		}
	}
	return list
}

// isAddressCall reports whether v is a call that returns an address as an
// integer.
func isAddressCall(v *Value) bool {
	if v.Op != OpStaticCall {
		return false
	}
	fn := v.Aux.(*AuxCall).Fn
	return fn != nil && (fn.Name == "reflect.Value.Pointer" || fn.Name == "reflect.Value.UnsafeAddr")
}

// lendsResult reports whether result i of the function is a loan.
func (c *claimer) lendsResult(i int) bool { return c.lends || i < maxLentResult && c.lent[i] != 0 }

// findTakers finds the phis that something takes over a claim of.
func (c *claimer) findTakers() {
	var work []*Value // values whose claims something takes over
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if val := c.consumed(v); val != nil {
				work = append(work, val)
			}
			if v.Op != OpMakeResult {
				continue
			}
			for i, a := range v.Args {
				if !c.lendsResult(i) {
					work = append(work, a)
				}
			}
		}
	}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		if n := c.node[v.ID]; n >= 0 && c.nodes[n].v.Op == OpPhi && !c.nodes[n].takes {
			c.nodes[n].takes = true
			work = append(work, c.nodes[n].v.Args...)
		}
	}
}

// own returns the node that v defines.
func (c *claimer) own(v *Value) int32 {
	if c.def[v.ID] == nodeNone {
		c.def[v.ID] = int32(len(c.nodes))
		c.nodes = append(c.nodes, claimNode{v: v, phi: nodeNone, word: -1})
	}
	return c.def[v.ID]
}

// origin computes the node of v from those of its operands.
func (c *claimer) origin(v *Value) int32 {
	if c.def[v.ID] >= 0 {
		return c.def[v.ID]
	}
	pointer := countedPointer(v.Type)
	if !pointer && !v.Type.IsInteger() && !v.Type.IsPtrShaped() {
		return nodeNone
	}
	arg := func(i int) int32 { return c.node[v.Args[i].ID] }

	n := nodeNone
	switch v.Op {
	case OpAddr, OpLocalAddr, OpSP, OpSB, OpConstNil, OpGetCallerSP, OpSelectNAddr, OpGetG:
		return nodeStatic
	case OpArg, OpArgIntReg, OpGetClosurePtr:
		if pointer {
			return nodeParam
		}
		return nodeNone
	case OpLoad:
		switch base, _, _ := slotBase(v.Args[0]); {
		case !pointer:
			return nodeNone
		case IsGlobalAddr(v):
			return nodeStatic
		case base.Type.IsInteger() && base.Op != OpSP:
			return nodeStatic // from an itab, which is permanent, and so is all it refers to
		case base.Op == OpGetClosurePtr:
			return nodeParam // a variable captured by value never changes
		}
		return c.own(v)
	case OpSelectN, OpSelect0:
		if pointer {
			return c.own(v)
		}
		if isAddressCall(v.Args[0]) {
			return nodeMany
		}
		return nodeNone
	case OpOffPtr, OpAddPtr, OpSubPtr, OpPtrIndex, OpNilCheck, OpCopy, OpConvert:
		n = arg(0)
	case OpPhi:
		n = nodeUnset
		for i := range v.Args {
			n = c.meet(v, n, arg(i))
		}
	case OpCondSelect:
		n = c.meet(v, arg(0), arg(1))
	case OpConst64, OpConst32:
		if pointer {
			return nodeStatic
		}
		return nodeNone
	default:
		if pointer {
			v.Fatalf("claims: unexpected pointer %s", v.LongString())
		}
		if c.address[v.ID] == 0 {
			return nodeNone
		}
		n = nodeUnset
		for i := range v.Args {
			n = c.meet(v, n, arg(i))
		}
	}
	switch {
	case pointer && (n == nodeMany || n == nodeNone && v.Op == OpConvert):
		return c.own(v) // from different pointers, or from any integer
	case pointer && n == nodeNone:
		return nodeStatic // an itab or a type, which are integers in interfaces
	}
	return n
}

// meet returns the node of a value v that is computed from pointers with the
// nodes m and n.
func (c *claimer) meet(v *Value, m, n int32) int32 {
	if m == nodeUnset || m == n {
		return n
	}
	if n == nodeUnset {
		return m
	}
	if countedPointer(v.Type) {
		if m < 0 && n < 0 && m != nodeMany && n != nodeMany {
			return max(m, n)
		}
		return nodeMany
	}

	// An integer that has the bits of a pointer, which only code with package
	// unsafe and loops over slices have. Such a value cannot have a claim,
	// because it may point behind the object. It keeps the claim of the node.
	// There may be no single node for that: only one of the addresses is that of
	// the object, and the others are part of the offset, but it could be any.
	// A phi has to be behind the node, too. If both are in one block, the phi
	// has the address of the object of the last round.
	m, n = min(m, n), max(m, n)
	if m != nodeNone { // different addresses
		return nodeMany
	}
	if n >= 0 && v.Op == OpPhi {
		if b := c.nodes[n].v.Block; b == v.Block || !c.sdom.IsAncestorEq(b, v.Block) {
			return nodeMany
		}
	}
	return n
}

// zeroMem says which of the words of an object are zero.
type zeroMem struct {
	all  bool   // all words, however many
	mask uint64 // of the first 64 words
}

// findFresh finds the writes to words that are zero, and the operations that
// can end loans.
func (c *claimer) findFresh() {
	n := c.f.NumValues()
	c.fresh = make([]bool, n)
	c.ends = make([]bool, n)
	exits := make([]map[any]zeroMem, c.f.NumBlocks())
	for _, b := range c.rpo {
		// Keys are variables of the frame, and values for new objects.
		zero := map[any]zeroMem{}
		if b == c.f.Entry {
			for _, v := range c.vars {
				if v.enter != enterClaim {
					zero[v.name] = zeroMem{true, ^uint64(0)}
				}
			}
		} else if len(b.Preds) == 1 && exits[b.Preds[0].b.ID] != nil {
			zero = maps.Clone(exits[b.Preds[0].b.ID])
		}
		for _, v := range c.seq[b.ID] {
			c.step(v, zero)
		}
		for _, e := range b.Succs {
			if len(e.b.Preds) == 1 && len(zero) > 0 {
				exits[b.ID] = zero
			}
		}
	}
}

// step updates zero for the effect of v and records what is known of v.
func (c *claimer) step(v *Value, zero map[any]zeroMem) {
	ptrSize := c.f.Config.PtrSize
	key := func(base *Value) any {
		if base.Op == OpLocalAddr {
			return base.Aux.(*ir.Name)
		}
		return base
	}
	switch {
	case v.Op == OpStore || v.Op == OpMove || v.Op == OpZero:
		t := v.Aux.(*types.Type)
		size := t.Size()
		if v.Op != OpStore {
			size = v.AuxInt
		}
		base, off, exact := slotBase(v.Args[0])
		k := key(base)
		z, known := zero[k]
		// The words from first to last.
		words := func(first, last int64) uint64 {
			if !exact || first < 0 || first >= last || last > 64 {
				return 0
			}
			return ^uint64(0) >> (64 - (last - first)) << first
		}
		mask := words(off/ptrSize, (off+size+ptrSize-1)/ptrSize)
		if off < 0 {
			mask = 0
		}
		c.fresh[v.ID] = known && exact && (z.all || mask != 0 && z.mask&mask == mask)
		if t.HasPointers() && c.hasSlots(v) {
			c.ends[v.ID] = !c.fresh[v.ID]
			if base.Op != OpLocalAddr && !isNewMemory(base) {
				c.loud = true
			}
		}
		switch {
		case known && v.Op == OpZero && c.fresh[v.ID]:
		case known && exact && mask != 0:
			if v.Op == OpZero {
				z.mask |= words((off+ptrSize-1)/ptrSize, (off+size)/ptrSize) // not those that it clears a part of
			} else {
				z.all = false
				z.mask &^= mask
			}
			zero[k] = z
		case known:
			delete(zero, k)
		case base.Op == OpLocalAddr || base.Op == OpAddr || base.Op == OpSP || base.Op == OpArg || base.Op == OpArgIntReg:
			// Neither a variable of this frame that is in zero nor an object
			// that this function has made. Any other pointer can be the address
			// of one of them, such as a phi.
		default:
			clear(zero)
		}
	case v.Op == OpVarDef:
		if _, ok := c.varOf[v.Aux.(*ir.Name)]; ok {
			if c.setBy(v) != nil {
				c.fresh[v.ID] = true // nothing to do here
				return
			}
			z := zero[v.Aux.(*ir.Name)]
			c.fresh[v.ID] = z.all
			c.ends[v.ID] = !z.all
			zero[v.Aux.(*ir.Name)] = zeroMem{true, ^uint64(0)}
		}
	case isCall(v):
		aux := v.Aux.(*AuxCall)
		quiet := callsOneOf(aux, quietCalls)
		if !quiet {
			// A quiet function can still write to words that are not slots.
			clear(zero)
			quiet = c.facts(aux.Fn).Quiet
		}
		if !quiet {
			c.ends[v.ID] = true
			c.loud = true
		}
		// Of the others only memmove writes to memory of the caller that can have
		// pointers.
		if isSameCall(aux, "runtime.memmove") {
			clear(zero)
		}
		if callsOneOf(aux, joinCalls) {
			// From now on the runtime has to know about each store into the object.
			delete(zero, v.Args[0])
		}
		for _, r := range c.results[v.ID] {
			if r.slot != nil {
				c.ends[v.ID] = true
				delete(zero, r.slot)
			}
		}
	case c.def[v.ID] >= 0 && isNewMemory(v) && !isContainer(v):
		zero[v] = zeroMem{true, ^uint64(0)}
	case strings.HasPrefix(v.Op.String(), "AtomicLoad"):
		// A write that ends a loan has to happen after the read of the slot. A
		// load does not let another goroutine know that this has been. But a loop
		// with a load can wait for any time, and a loan that is used after it
		// would keep its owner until then.
		if c.f.loopnest().b2l[v.Block.ID] != nil {
			c.ends[v.ID] = true
			c.loud = true
		}
	case strings.HasPrefix(v.Op.String(), "Atomic"):
		c.ends[v.ID] = true
		c.loud = true
		clear(zero)
	}
}

// setBy returns the next memory operation after the VarDef v if it is a Move that
// sets the whole variable, and else nil. The Move gives up what the variable has,
// after it has claimed the new value. This must not happen before, because the
// source can be the variable itself: x = *p, where p is &x.
func (c *claimer) setBy(v *Value) *Value {
	for _, w := range c.seq[v.Block.ID][c.pos[v.ID]+1:] {
		if w.Op == OpMove {
			base, off, exact := slotBase(w.Args[0])
			if exact && off == 0 && base.Op == OpLocalAddr && base.Aux == v.Aux && w.AuxInt == v.Aux.(*ir.Name).Type().Size() {
				return w
			}
		}
		if w.Type.IsMemory() {
			break
		}
	}
	return nil
}

// keeper returns the node that a loan without a claim relies on, or a negative
// number if there is none.
func (c *claimer) keeper(n int32) int32 {
	for {
		n = c.nodes[n].dep
		if n < 0 || c.nodes[n].claimed {
			return n
		}
	}
}

// appendUse appends n to list, and the node that n relies on.
func (c *claimer) appendUse(list []int32, n int32) []int32 {
	if n < 0 {
		return list
	}
	list = append(list, n)
	if !c.nodes[n].claimed {
		if k := c.keeper(n); k >= 0 {
			list = append(list, k)
		}
	}
	return list
}

// uses returns the nodes that v uses. The result is good until the next call.
func (c *claimer) uses(v *Value) []int32 {
	list := c.buf[:0]
	switch v.Op {
	case OpPhi, OpSelectN, OpSelect0, OpSelect1, OpVarDef, OpVarLive, OpLocalAddr,
		OpOffPtr, OpAddPtr, OpSubPtr, OpPtrIndex, OpNilCheck, OpCopy:
		return nil // phis use their operands on the edges
	case OpConvert:
		// Uses only what is in pending.
	case OpMakeResult:
		list = append(list, c.held...)
		fallthrough
	default:
		for _, a := range v.Args {
			list = c.appendUse(list, c.node[a.ID])
		}
	}
	for _, n := range c.pending[v.ID] {
		list = c.appendUse(list, n)
	}
	c.buf = list
	return list
}

// findClaims decides which nodes have a claim.
func (c *claimer) findClaims() {
	c.words = (2*len(c.nodes) + 63) / 64 // with the companions
	c.bits = make(nodeSet, c.words)
	c.liveIn = make([]nodeSet, c.f.NumBlocks())
	slab := make(nodeSet, c.words*len(c.rpo))
	for i, b := range c.rpo {
		c.liveIn[b.ID] = slab[i*c.words : (i+1)*c.words]
	}
	for again := true; again; {
		c.claimPhis()
		c.liveness()
		again = c.hold() || c.claimEnded()
	}
}

// hold finds the nodes that the function uses after it has recovered from a
// panic. It then goes on in block DeferReturn, wherever it was. So these nodes
// count as used from the entry to the exits. hold reports whether there are
// new ones.
//
// The stack may have moved before the panic, and the stack maps of the calls that
// lead to it do not have these nodes. So a pointer that can refer to the stack
// must not be given up there.
func (c *claimer) hold() bool {
	r := c.f.DeferReturn
	if r == nil || c.liveIn[r.ID] == nil {
		return false
	}
	changed := false
	for i := range c.nodes {
		n := &c.nodes[i]
		if !c.liveIn[r.ID].has(int32(i)) || n.leak || n.phi >= 0 || slices.Contains(c.held, int32(i)) {
			continue
		}
		if n.v.Block == c.f.Entry && isNewMemory(n.v) {
			c.held = append(c.held, int32(i))
		} else {
			c.claim(int32(i))
			n.leak = true
		}
		changed = true
	}
	return changed
}

// claimPhis gives a claim or a companion to each phi that needs one. A phi can do
// without if all its operands do, and rely on no node: a node that only one operand
// relies on cannot be kept for the phi.
func (c *claimer) claimPhis() {
	for changed := true; changed; {
		changed = false
		for i := range int32(len(c.nodes)) {
			n := &c.nodes[i]
			if n.claimed || n.v.Op != OpPhi || n.phi >= 0 || n.dep >= 0 {
				continue
			}
			for _, a := range n.v.Args {
				if m := c.node[a.ID]; m >= 0 && m != i && c.support(m) >= 0 {
					if n.takes {
						c.claim(i)
					} else {
						c.accompany(i)
					}
					changed = true
					break
				}
			}
		}
	}
	for i := range c.nodes {
		if c.nodes[i].claimed {
			c.bits.add(int32(i))
		}
	}
}

// support returns the node with a claim that n relies on, which can be n, or a
// negative number if there is none.
func (c *claimer) support(n int32) int32 {
	if n < 0 || c.nodes[n].claimed {
		return n
	}
	return c.keeper(n)
}

// accompany makes a companion for the phi with node n.
func (c *claimer) accompany(n int32) {
	phi := c.nodes[n].v
	b := phi.Block
	v := b.NewValue0(phi.Pos.WithNotStmt(), OpPhi, types.Types[types.TUNSAFEPTR]) // has no operands until rewrite
	for int(v.ID) >= len(c.node) {
		c.node = append(c.node, nodeNone)
		c.def = append(c.def, nodeNone)
		c.pos = append(c.pos, 0)
	}
	m := int32(len(c.nodes))
	c.nodes = append(c.nodes, claimNode{v: v, dep: nodeNone, phi: n, word: -1, claimed: true})
	c.nodes[n].dep = m
	c.node[v.ID], c.def[v.ID] = m, m
	c.setSeq(b, append([]*Value{v}, c.seq[b.ID]...))
}

func (c *claimer) setSeq(b *Block, seq []*Value) {
	c.seq[b.ID] = seq
	for i, v := range seq {
		c.pos[v.ID] = int32(i)
	}
}

// claim gives node n a claim. If it is a phi, it needs no companion then.
func (c *claimer) claim(n int32) {
	c.nodes[n].claimed = true
	c.bits.add(n)
	if m := c.nodes[n].dep; m >= 0 && c.nodes[m].phi == n {
		v := c.nodes[m].v
		c.nodes[n].dep = nodeNone
		c.nodes[m].claimed = false
		c.bits.remove(m)
		// The caller may be on its way through the old list.
		c.setSeq(v.Block, slices.DeleteFunc(slices.Clone(c.seq[v.Block.ID]), func(w *Value) bool { return w == v }))
	}
}

// shaky returns the nodes without a claim that may not be good for as long as the
// node that they rely on, because a slot changes. All are, except for the phis of
// parameters and nodes with a claim.
func (c *claimer) shaky() nodeSet {
	s := make(nodeSet, c.words)
	for changed := true; changed; {
		changed = false
		for i := range int32(len(c.nodes)) {
			n := &c.nodes[i]
			if n.claimed || s.has(i) {
				continue
			}
			if n.v.Op != OpPhi || slices.ContainsFunc(n.v.Args, func(a *Value) bool {
				m := c.node[a.ID]
				return m >= 0 && s.has(m)
			}) {
				s.add(i)
				changed = true
			}
		}
	}
	return s
}

// phiOperand returns the node that goes over edge i into phi, which has a claim,
// and the pointer. The node is negative if there is nothing to claim.
func (c *claimer) phiOperand(phi *Value, i int) (n int32, ptr *Value) {
	if of := c.nodes[c.def[phi.ID]].phi; of >= 0 {
		n = c.support(c.node[c.nodes[of].v.Args[i].ID])
		if n < 0 {
			return nodeStatic, nil
		}
		return n, c.nodes[n].v
	}
	ptr = phi.Args[i]
	return c.node[ptr.ID], ptr
}

// edgeUses calls use for the nodes that the phis of succ use on its edge i.
func (c *claimer) edgeUses(succ *Block, i int, use func(n int32)) {
	for _, phi := range c.seq[succ.ID] {
		if phi.Op != OpPhi {
			break
		}
		n := nodeNone
		if len(phi.Args) > 0 {
			n = c.node[phi.Args[i].ID]
		} else {
			n, _ = c.phiOperand(phi, i) // a companion
		}
		if n >= 0 {
			for _, m := range c.appendUse(nil, n) {
				use(m)
			}
		}
	}
}

// liveOut sets live to the nodes that are used after block b.
func (c *claimer) liveOut(b *Block, live nodeSet) {
	clear(live)
	for _, e := range b.Succs {
		for i, w := range c.liveIn[e.b.ID] {
			live[i] |= w
		}
		c.edgeUses(e.b, e.i, live.add)
	}
	if b.Kind != BlockRet {
		for _, n := range c.held {
			live.add(n)
		}
	}
}

// backward walks through b from its end. It calls visit for each value but the
// phis while live is the set of nodes that are used after the value.
func (c *claimer) backward(b *Block, live nodeSet, visit func(v *Value)) {
	seq := c.seq[b.ID]
	for i := len(seq) - 1; i >= 0; i-- {
		v := seq[i]
		if v.Op == OpPhi {
			break
		}
		if visit != nil {
			visit(v)
		}
		if n := c.def[v.ID]; n >= 0 {
			live.remove(n)
		}
		for _, n := range c.uses(v) {
			live.add(n)
		}
	}
}

func (c *claimer) liveness() {
	for _, s := range c.liveIn {
		clear(s)
	}
	live := make(nodeSet, c.words)
	for changed := true; changed; {
		changed = false
		for i := len(c.rpo) - 1; i >= 0; i-- {
			b := c.rpo[i]
			c.liveOut(b, live)
			c.backward(b, live, nil)
			for _, phi := range c.seq[b.ID] {
				if phi.Op != OpPhi {
					break
				}
				if n := c.def[phi.ID]; n >= 0 {
					live.remove(n)
				}
			}
			if !slices.Equal(live, c.liveIn[b.ID]) {
				copy(c.liveIn[b.ID], live)
				changed = true
			}
		}
	}
}

// claimEnded gives a claim to each loan that is used after an operation that
// can end it, or by such a call. It reports whether there were any.
func (c *claimer) claimEnded() bool {
	changed := false
	var shaky nodeSet // nil if it has to be calculated again
	claim := func(n int32) {
		if c.nodes[n].claimed || c.nodes[n].phi >= 0 {
			return // a companion without a claim is not needed any more
		}
		if shaky == nil {
			shaky = c.shaky()
		}
		if shaky.has(n) {
			c.claim(n)
			shaky = nil
			changed = true
		}
	}
	live := make(nodeSet, c.words)
	for _, b := range c.rpo {
		c.liveOut(b, live)
		c.backward(b, live, func(v *Value) {
			if !c.ends[v.ID] {
				return
			}
			for i, w := range live {
				for w &^= c.bits[i]; w != 0; w &= w - 1 {
					claim(int32(i*64 + bits.TrailingZeros64(w)))
				}
			}
			if v.Op == OpMove {
				// The old value can be all that keeps the source, as in *p = *p.next. Its
				// claim ends in ownmove, and the copy comes after that. Meanwhile somebody
				// else can free the source, or the scheduler, if a signal stops the copy.
				if n := c.node[v.Args[1].ID]; n >= 0 {
					claim(n)
				}
			}
			if isCall(v) {
				for _, a := range v.Args {
					if n := c.node[a.ID]; n >= 0 {
						claim(n)
					}
				}
				for _, n := range c.pending[v.ID] {
					claim(n)
				}
			}
		})
	}
	return changed
}

// blockEnds says where the claims of a block end.
type blockEnds struct {
	dead  map[ID][]int32 // by value: the nodes that nothing uses after it
	moves map[ID]bool    // the values that take over the claim of their operand
}

// findEnds finds out where claims end.
func (c *claimer) findEnds() {
	c.ending = make([]blockEnds, c.f.NumBlocks())
	c.edges = map[Edge]edgeCode{}
	c.taken = map[Edge][]int32{}
	for _, b := range c.rpo {
		c.ending[b.ID] = c.deaths(b)
		for i := range b.Succs {
			c.edges[Edge{b, i}] = c.atEdge(b, i)
		}
	}
}

// deaths returns where the claims of block b end.
func (c *claimer) deaths(b *Block) blockEnds {
	dead := map[ID][]int32{}
	moves := map[ID]bool{}
	live := make(nodeSet, c.words)
	c.liveOut(b, live)
	ends := func(n int32) bool {
		return c.nodes[n].claimed && !c.nodes[n].leak && !live.has(n)
	}
	c.backward(b, live, func(v *Value) {
		var list []int32
		if n := c.def[v.ID]; n >= 0 && ends(n) {
			list = append(list, n)
		}
		for _, n := range c.uses(v) {
			if ends(n) && !slices.Contains(list, n) {
				list = append(list, n)
			}
		}
		if val := c.consumed(v); val != nil && !c.all {
			if n := c.node[val.ID]; n >= 0 && ends(n) {
				used := false
				for _, a := range v.Args {
					if a != val {
						used = used || slices.Contains(c.appendUse(nil, c.node[a.ID]), n)
					}
				}
				if !used {
					moves[v.ID] = true
					list = slices.DeleteFunc(list, func(m int32) bool { return m == n })
				}
			}
		}
		if len(list) > 0 {
			dead[v.ID] = list
		}
	})
	return blockEnds{dead, moves}
}

// consumed returns the operand of v whose claim v can take over.
func (c *claimer) consumed(v *Value) *Value {
	switch {
	case v.Op == OpStore && countedPointer(v.Aux.(*types.Type)) && c.hasSlots(v):
		return v.Args[1]
	case isPanic(v):
		return v.Args[1]
	}
	return nil
}

// isPanic reports whether v is a call of runtime.gopanic. It takes over the
// claim of its argument, since it does not return.
func isPanic(v *Value) bool {
	return isCall(v) && isSameCall(v.Aux, "runtime.gopanic")
}

// rewrite writes the new code.
func (c *claimer) rewrite() {
	f := c.f
	c.out = make([]*Value, f.NumBlocks())
	c.memPhi = make([]*Value, f.NumBlocks())
	for _, b := range c.rpo {
		c.block(b)
	}
	for _, b := range c.rpo {
		if phi := c.memPhi[b.ID]; phi != nil {
			phi.resetArgs()
			for _, e := range b.Preds {
				phi.AddArg(c.out[e.b.ID])
			}
		}
	}
	for i := range c.nodes {
		if n := &c.nodes[i]; n.phi >= 0 && n.claimed {
			for j := range c.nodes[n.phi].v.Args {
				_, ptr := c.phiOperand(n.v, j)
				if ptr == nil {
					ptr = f.ConstNil(n.v.Type)
				}
				n.v.AddArg(ptr)
			}
		}
	}
	f.invalidateCFG()
	c.removeWords()
	copyelim(f)
}

// add appends v to the current block.
func (c *claimer) add(v *Value) {
	switch v.Op {
	case OpPhi, OpSelectN, OpSelect0, OpSelect1:
	default:
		if v.MemoryArg() != nil {
			v.SetArg(len(v.Args)-1, c.mem)
		}
	}
	c.b.Values = append(c.b.Values, v)
	if v.Type == types.TypeMem {
		c.mem = v
	}
}

// remove drops v, which was a memory operation.
func (c *claimer) remove(v *Value) { v.resetArgs() }

func (c *claimer) call(pos src.XPos, name string, args ...*Value) {
	c.mem = wbcall(pos, c.b, c.f.fe.Syslook(name), c.sp, c.mem, args...)
}

// count calls ownretain or ownrelease for ptr.
func (c *claimer) count(pos src.XPos, name string, ptr *Value) {
	if op := c.f.Config.claimOp; op != OpInvalid {
		c.mem = c.b.NewValue2A(pos, op, types.TypeMem, c.f.fe.Syslook(name), ptr, c.mem)
		return
	}
	c.call(pos, name, ptr)
}

func (c *claimer) retain(pos src.XPos, ptr *Value) {
	c.stats.retain++
	c.count(pos, "ownretain", ptr)
}

func (c *claimer) release(pos src.XPos, list []int32) {
	for _, n := range list {
		c.stats.release++
		c.clearWord(pos, n)
		c.count(pos, "ownrelease", c.nodes[n].v)
	}
}

// claimFrame takes the claims of a variable of the frame, whose words are loans.
func (c *claimer) claimFrame(pos src.XPos, name *ir.Name) {
	if !c.countSlots(pos, "ownretain", name) {
		c.stats.bulk++
		c.call(pos, "ownclaimframe", c.typ(pos, name.Type()), c.addr(pos, name))
	}
}

// dropFrame gives up the claims of a variable of the frame.
func (c *claimer) dropFrame(pos src.XPos, name *ir.Name) {
	if !c.countSlots(pos, "ownrelease", name) {
		c.stats.bulk++
		c.call(pos, "owndropframe", c.typ(pos, name.Type()), c.addr(pos, name))
	}
}

// countSlots calls ownretain or ownrelease for each slot of a variable of the
// frame, if there are few. It reports whether it did.
func (c *claimer) countSlots(pos src.XPos, fn string, name *ir.Name) bool {
	const maxSlots, maxWords = 4, 64
	t := name.Type()
	ptrSize := c.f.Config.PtrSize
	words := types.PtrDataSize(t) / ptrSize
	if words > maxWords {
		return false
	}
	slots := bitvec.New(int32(words))
	typebits.SetNoCheck(t, 0, slots)
	if slots.Count() > maxSlots {
		return false
	}
	ptr := types.Types[types.TUNSAFEPTR]
	for i := slots.Next(0); i >= 0; i = slots.Next(i + 1) {
		slot := c.b.NewValue1I(pos, OpOffPtr, ptr.PtrTo(), int64(i)*ptrSize, c.addr(pos, name))
		c.count(pos, fn, c.b.NewValue2(pos, OpLoad, ptr, slot, c.mem))
	}
	return true
}

func (c *claimer) typ(pos src.XPos, t *types.Type) *Value {
	return c.b.NewValue1A(pos, OpAddr, c.f.Config.Types.Uintptr, reflectdata.TypeLinksym(t), c.sb)
}

func (c *claimer) addr(pos src.XPos, name *ir.Name) *Value {
	return c.b.NewValue2A(pos, OpLocalAddr, name.Type().PtrTo(), name, c.sp, c.mem)
}

func (c *claimer) zero(pos src.XPos, name *ir.Name) {
	t := name.Type()
	c.mem = c.b.NewValue2I(pos, OpZero, types.TypeMem, t.Size(), c.addr(pos, name), c.mem)
	c.mem.Aux = t
}

func (c *claimer) varDef(pos src.XPos, name *ir.Name) {
	c.mem = c.b.NewValue1A(pos, OpVarDef, types.TypeMem, name, c.mem)
}

func (c *claimer) copy(pos src.XPos, t *types.Type, dst, src *Value) {
	c.mem = c.b.NewValue3I(pos, OpMove, types.TypeMem, t.Size(), dst, src, c.mem)
	c.mem.Aux = t
}

// block writes the new code of b.
func (c *claimer) block(b *Block) {
	seq := c.seq[b.ID]
	dead, moves := c.ending[b.ID].dead, c.ending[b.ID].moves
	c.b = b
	c.mem = nil
	c.area = nil
	b.Values = nil

	// The memory at the start.
	phis := 0
	for ; phis < len(seq) && seq[phis].Op == OpPhi; phis++ {
		if seq[phis].Type == types.TypeMem {
			if len(b.Preds) > 1 {
				c.memPhi[b.ID] = seq[phis]
			} else {
				seq[phis].resetArgs()
			}
			continue
		}
		b.Values = append(b.Values, seq[phis])
	}
	switch {
	case len(b.Preds) > 1:
		if c.memPhi[b.ID] == nil {
			c.memPhi[b.ID] = b.NewValue0(b.Pos, OpPhi, types.TypeMem)
		} else {
			b.Values = append(b.Values, c.memPhi[b.ID])
		}
		c.mem = c.memPhi[b.ID]
	case len(b.Preds) == 1:
		p := b.Preds[0]
		c.mem = c.out[p.b.ID]
		if len(p.b.Succs) > 1 {
			c.edge(b.Pos, c.edges[Edge{p.b, p.i}])
		}
	}

	// Phis that nothing uses.
	live := make(nodeSet, c.words)
	c.liveOut(b, live)
	c.backward(b, live, nil)
	for _, phi := range seq[:phis] {
		if n := c.def[phi.ID]; n >= 0 && c.nodes[n].claimed && !c.nodes[n].leak && !live.has(n) {
			c.release(b.Pos, []int32{n})
		}
	}
	c.phiWords(b)

	if b == c.f.Entry && !slices.ContainsFunc(seq, func(v *Value) bool { return v.Op == OpInitMem }) {
		c.mem = b.NewValue0(b.Pos, OpInitMem, types.TypeMem)
		c.enter()
	}
	for i := phis; i < len(seq); i++ {
		v := seq[i]
		pos := v.Pos.WithNotStmt()
		over := c.frame.after[v.ID] & c.frame.vars
		c.retarget(v)
		switch {
		case v.Op == OpInitMem:
			c.add(v)
			c.enter()
		case v.Op == OpVarDef:
			c.define(v)
		case v.Op == OpStore:
			c.store(v, moves[v.ID])
			c.release(pos, dead[v.ID])
		case v.Op == OpMove || v.Op == OpZero:
			c.bulk(v)
			c.release(pos, dead[v.ID])
		case v.Op == OpMakeResult:
			c.exit(v, dead[v.ID])
		case isCall(v):
			switch {
			case moves[v.ID]:
				c.clearWord(pos, c.node[v.Args[1].ID])
			case isPanic(v) && c.node[v.Args[1].ID] != nodeStatic:
				c.retain(pos, v.Args[1])
			}
			c.add(v)
			first := i
			for i+1 < len(seq) && seq[i+1].Op == OpSelectN && seq[i+1].Args[0] == v {
				i++
				c.add(seq[i])
			}
			c.takeResults(v)
			for _, r := range seq[first+1 : i+1] {
				if n := c.def[r.ID]; n >= 0 && c.nodes[n].claimed {
					c.next = append(c.next, n)
					if isLoan(r) {
						c.retain(pos, r)
					}
				}
			}
			if isTailCall(v) {
				if len(dead[v.ID]) > 0 || len(c.vars) > 0 {
					v.Fatalf("claims: a tail call leaves claims behind")
				}
				break
			}
			for _, r := range seq[first : i+1] {
				c.release(pos, dead[r.ID])
			}
		default:
			c.add(v)
			if n := c.def[v.ID]; n >= 0 && c.nodes[n].claimed {
				c.next = append(c.next, n)
				c.retain(pos, v)
			}
			c.release(pos, dead[v.ID])
		}
		c.setWords(pos, c.next)
		c.next = c.next[:0]
		c.endVars(pos, over)
	}

	if len(b.Succs) == 1 {
		c.edge(b.Pos, c.edges[Edge{b, 0}])
	}
	for i, v := range b.ControlValues() {
		if v.Type.IsMemory() && v.Op != OpMakeResult {
			b.ReplaceControl(i, c.mem)
		}
	}
	c.setOut(b)

	// The code for an edge from a block with several successors goes to the
	// start of the next block, or into a block of its own if that one has
	// several predecessors.
	if len(b.Succs) > 1 {
		for i := range b.Succs {
			if e := c.edges[Edge{b, i}]; len(b.Succs[i].b.Preds) > 1 && (len(e.claims) > 0 || len(e.dead) > 0 || e.vars != 0) {
				c.split(b, i, e)
			}
		}
	}
}

func (c *claimer) setOut(b *Block) {
	for int(b.ID) >= len(c.out) {
		c.out = append(c.out, nil)
	}
	c.out[b.ID] = c.mem
}

// edgeCode is what has to be done on an edge.
type edgeCode struct {
	claims []*Value // for the phis at the end of the edge
	dead   []int32  // nodes that nothing uses behind it
	vars   varSet   // variables that nothing uses behind it
}

// edge writes the code for an edge into the current block.
func (c *claimer) edge(pos src.XPos, e edgeCode) {
	for _, ptr := range e.claims {
		c.retain(pos, ptr)
	}
	c.release(pos, e.dead)
	c.endVars(pos, e.vars)
}

// atEdge returns the code for edge i of block b.
func (c *claimer) atEdge(b *Block, i int) edgeCode {
	succ, pred := b.Succs[i].b, b.Succs[i].i
	if b.Kind == BlockDefer && i == 1 {
		// The function does not take this way when it executes the defer
		// statement, but after a recovered panic, when the claims are not
		// known.
		return edgeCode{}
	}
	var claims []*Value
	var dead []int32
	live := make(nodeSet, c.words)
	c.liveOut(b, live)
	after := c.liveIn[succ.ID]
	ends := func(n int32) bool {
		return c.nodes[n].claimed && !c.nodes[n].leak && live.has(n) && !after.has(n) && !slices.Contains(c.held, n)
	}
	for _, phi := range c.seq[succ.ID] {
		if phi.Op != OpPhi {
			break
		}
		n := c.def[phi.ID]
		if n < 0 || !c.nodes[n].claimed {
			continue
		}
		m, a := c.phiOperand(phi, pred)
		switch {
		case m == nodeStatic:
		case m >= 0 && ends(m) && !c.all:
			live.remove(m) // the claim moves to the phi
			c.taken[Edge{succ, pred}] = append(c.taken[Edge{succ, pred}], n)
			c.stats.moved++
		default:
			claims = append(claims, a)
		}
	}
	for n := range int32(len(c.nodes)) {
		if ends(n) {
			dead = append(dead, n)
		}
	}
	return edgeCode{claims, dead, c.frame.edge[Edge{b, i}] & c.frame.vars}
}

// split puts a block with code on edge i of block b.
func (c *claimer) split(b *Block, i int, code edgeCode) {
	d := c.f.NewBlock(BlockPlain)
	d.Pos = b.Pos
	e := b.Succs[i]
	b.Succs[i] = Edge{d, 0}
	d.Preds = append(d.Preds, Edge{b, i})
	d.Succs = append(d.Succs, e)
	e.b.Preds[e.i] = Edge{d, 0}
	c.b = d
	c.mem = c.out[b.ID]
	c.edge(d.Pos, code)
	c.setOut(d)
}

// enter prepares the variables of the frame at the entry of the function.
func (c *claimer) enter() {
	pos := c.f.Entry.Pos.WithNotStmt()
	// All variables that are live in the whole function have to be zero before
	// the first call.
	for _, v := range c.vars {
		if v.enter == enterZero {
			c.varDef(pos, v.name)
			c.zero(pos, v.name)
		}
	}
	for w, name := range c.wordVars {
		c.setWord(pos, int32(w), c.f.ConstNil(name.Type()))
	}
	c.f.ClaimVars = slices.Clone(c.wordVars)
	for _, v := range c.vars {
		v.name.SetNonMergeable(true)
		c.f.ClaimVars = append(c.f.ClaimVars, v.name)
	}
	for _, v := range c.vars {
		if v.enter == enterClaim {
			c.claimFrame(pos, v.name)
		}
	}
}

// exit writes the code before a return with the results v.
func (c *claimer) exit(v *Value, dead []int32) {
	pos := v.Pos.WithNotStmt()
	c.last = true
	defer func() { c.last = false }()
	for i, a := range v.Args {
		n := c.node[a.ID]
		if c.lendsResult(i) || n == nodeNone || n == nodeStatic || !countedPointer(a.Type) {
			continue
		}
		if i := slices.Index(dead, n); i >= 0 && !c.all {
			dead = slices.Delete(dead, i, i+1)
			c.stats.moved++
			continue
		}
		c.retain(pos, a)
	}
	ended := c.frame.vars &^ c.frame.atExit[v.ID]
	for _, x := range c.vars {
		if x.drop && c.set(x.name)&ended == 0 {
			c.dropFrame(pos, x.name)
		}
	}
	c.release(pos, dead)
	c.add(v)
}

// endVars gives up the claims of variables that nothing uses any more. They are zero
// from then on, like at the entry.
func (c *claimer) endVars(pos src.XPos, vars varSet) {
	for i := range vars.all() {
		name := c.frame.names[i]
		c.dropFrame(pos, name)
		c.zero(pos, name)
	}
}

// define replaces the VarDef v of a variable with slots. The variable is not
// undefined before, but has what the last round of a loop has left there, unless
// its claims end earlier.
func (c *claimer) define(v *Value) {
	name := v.Aux.(*ir.Name)
	if _, ok := c.varOf[name]; !ok {
		c.add(v)
		return
	}
	if !c.fresh[v.ID] && c.set(name)&c.frame.vars == 0 {
		pos := v.Pos.WithNotStmt()
		c.dropFrame(pos, name)
		c.zero(pos, name)
	}
	c.remove(v)
}

// store writes a Store. moves says that it takes over the claim of its value.
func (c *claimer) store(v *Value, moves bool) {
	t := v.Aux.(*types.Type)
	if !t.HasPointers() || !c.hasSlots(v) {
		c.add(v)
		return
	}
	if !countedPointer(t) {
		v.Fatalf("claims: unexpected type of a store: %s", v.LongString())
	}
	pos := v.Pos.WithNotStmt()
	slot, val := v.Args[0], v.Args[1]
	static := c.node[val.ID] == nodeStatic
	if moves {
		c.stats.moved++
		c.clearWord(pos, c.node[val.ID])
	}
	switch fresh := c.fresh[v.ID]; {
	case fresh && static:
	case fresh && c.apart(slot, val):
		if !moves {
			c.retain(pos, val)
		}
	case moves:
		c.stats.store++
		c.call(pos, "ownput", slot, val)
	default:
		if static {
			val = c.f.ConstNil(val.Type)
		}
		c.stats.store++
		c.call(pos, "ownstore", slot, val)
	}
	c.add(v)
}

// apart reports whether ptr surely does not refer to the object that has slot.
func (c *claimer) apart(slot, ptr *Value) bool {
	base, _, _ := slotBase(slot)
	if base.Op == OpLocalAddr || base.Op == OpAddr {
		return true
	}
	if base.Op != OpSelectN {
		return false
	}
	// The slot is in an object that this function has made. A pointer that was
	// there before is not one to the object.
	n := c.node[ptr.ID]
	if n < 0 {
		return true
	}
	v := c.nodes[n].v
	if v.Block == base.Block {
		return c.pos[v.ID] < c.pos[base.ID]
	}
	return c.sdom.IsAncestorEq(v.Block, base.Block)
}

// bulk writes a Move or a Zero.
func (c *claimer) bulk(v *Value) {
	t := v.Aux.(*types.Type)
	if !t.HasPointers() || !c.hasSlots(v) {
		c.add(v)
		return
	}
	fresh := c.fresh[v.ID]
	if v.Op == OpZero && fresh {
		c.remove(v)
		return
	}
	pos := v.Pos.WithNotStmt()
	src := c.f.ConstNil(types.Types[types.TUNSAFEPTR])
	if v.Op == OpMove && !IsReadOnlyGlobalAddr(v.Args[1]) {
		src = v.Args[1]
	} else if fresh {
		c.add(v)
		return
	}
	c.stats.bulk++
	c.call(pos, "ownmove", c.typ(pos, t), v.Args[0], src)
	c.add(v)
}

// takeResults copies the results of a call that are in memory to the frame.
func (c *claimer) takeResults(call *Value) {
	c.area = c.results[call.ID]
	if c.area == nil {
		return
	}
	pos := call.Pos.WithNotStmt()
	for _, r := range c.area {
		if r.slot != nil {
			c.varDef(pos, r.copy)
		}
		c.copy(pos, r.typ, c.addr(pos, r.copy), c.f.ConstOffPtrSP(r.typ.PtrTo(), r.off, c.sp))
	}
	_, lent := lentResult(call.Aux.(*AuxCall))
	for _, r := range c.area {
		if r.slot == nil {
			continue
		}
		if lent {
			c.claimFrame(pos, r.copy)
		}
		c.dropFrame(pos, r.slot)
		c.copy(pos, r.typ, c.addr(pos, r.slot), c.addr(pos, r.copy))
	}
}

// retarget changes the operands of v that refer to results of a call to the
// copies of the results.
func (c *claimer) retarget(v *Value) {
	i := 0
	switch v.Op {
	case OpLoad:
	case OpMove:
		i = 1
	default:
		return
	}
	if !isOutgoing(v.Args[i]) {
		return
	}
	_, off, _ := slotBase(v.Args[i])
	for _, r := range c.area {
		if off < r.off || off >= r.off+r.typ.Size() {
			continue
		}
		name := r.slot
		if name == nil {
			name = r.copy
		}
		pos := v.Pos.WithNotStmt()
		v.SetArg(i, c.b.NewValue1I(pos, OpOffPtr, v.Args[i].Type, off-r.off, c.addr(pos, name)))
		return
	}
	v.Fatalf("claims: the result of a call is used after the next one: %s", v.LongString())
}
