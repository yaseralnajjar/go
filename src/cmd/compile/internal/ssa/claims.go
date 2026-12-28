// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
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
// A claim is given up directly after the last use, on every path. If the last
// use is one that needs a claim, such as a store or a return, the claim moves.

// Values of claimer.node other than the index of a node.
const (
	nodeUnset  int32 = -5 // not known yet
	nodeMany   int32 = -4 // a phi with different nodes, only as a result of meet
	nodeNone   int32 = -3 // not a pointer
	nodeStatic int32 = -2
	nodeParam  int32 = -1
)

// A claimNode is a pointer that may need a claim.
type claimNode struct {
	v       *Value
	dep     int32 // for a loan: the node through which it was loaded
	claimed bool  // has a claim of its own
	leak    bool  // is never given up, because the uses are not known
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

	all    bool // claim every loan and move no claims, to compare with
	lends  bool // the results of this function are loans
	stable bool // the nodes of all operands are final

	seq [][]*Value // by block ID: the values in the order of their effects
	pos []int32    // by value ID: index in seq

	address []bool // by value ID: an integer that is used as an address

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

	words  int
	liveIn []nodeSet // by block ID, without the phis of the block
	bits   nodeSet   // claimed nodes
	buf    []int32

	// While writing the new code.
	b      *Block
	mem    *Value
	out    []*Value          // by block ID: the memory at the end
	memPhi []*Value          // by block ID
	edges  map[Edge]edgeCode // from blocks with several successors
	area   []memResult
	stats  claimStats
}

type claimStats struct {
	nodes, retain, release, store, moved, bulk int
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
	}
	if f.OwnAux.Fn != nil {
		_, c.lends = lentResult(f.OwnAux)
		c.lends = c.lends && f.OwnAux.ABI() != f.ABI0
	}
	deadcode(f) // fuse can leave blocks that nothing reaches
	c.sp, c.sb = f.spSb()
	c.order()
	c.sdom = f.Sdom()
	c.findVars()
	c.findNodes()
	c.findFresh()
	c.findClaims()
	c.rewrite()
	if f.pass.debug > 0 {
		s := &c.stats
		fmt.Printf("claims %s: %d pointers, %d claims, %d releases, %d moved, %d stores, %d bulk\n", f.Name, s.nodes, s.retain, s.release, s.moved, s.store, s.bulk)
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
	"runtime.panic*", "runtime.gopanic", "runtime.ownclaimframe", "type:.eq.*", "type:.hash.*",
}

func quietCall(aux *AuxCall) bool {
	if aux.Fn == nil {
		return false
	}
	for _, name := range quietCalls {
		if prefix, ok := strings.CutSuffix(name, "*"); ok && strings.HasPrefix(aux.Fn.Name, prefix) || aux.Fn.Name == name {
			return true
		}
	}
	return false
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
		c.vars = append(c.vars, frameVar{name, enter, drop})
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
		if isCall(v) {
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

// findAddresses finds the integers that a pointer or an argument of a call is
// computed from. Package unsafe allows calculations with the address of an object
// if the result is a pointer to it again. The object has to stay meanwhile.
func (c *claimer) findAddresses() {
	c.address = make([]bool, c.f.NumValues())
	var work []*Value
	add := func(v *Value) {
		if v.Type.IsInteger() && !c.address[v.ID] {
			c.address[v.ID] = true
			work = append(work, v)
		}
	}
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if v.Op == OpConvert || isCall(v) {
				for _, a := range v.Args {
					add(a)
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
			add(a)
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
	for changed := true; changed; {
		changed = false
		for _, b := range c.rpo {
			for _, v := range c.seq[b.ID] {
				if n := c.origin(v); n != c.node[v.ID] {
					c.node[v.ID] = n
					changed = true
				}
			}
		}
	}
	c.stats.nodes = len(c.nodes)

	// See meet.
	c.stable = true
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			c.origin(v)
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
			call := v.Args[0]
			arg, lent := lentResult(call.Aux.(*AuxCall))
			if lent && arg >= 0 && !c.all {
				n.dep = c.node[call.Args[arg].ID]
			} else {
				n.claimed = true
			}
		case OpPhi:
			n.claimed = c.all
		default:
			n.claimed = true
		}
	}

	for _, b := range c.rpo {
		var stored []int32
		for _, v := range c.seq[b.ID] {
			switch {
			case v.Op == OpStore && c.node[v.Args[1].ID] >= 0 && !c.hasSlots(v):
				stored = append(stored, c.node[v.Args[1].ID])
			case isCall(v) && len(stored) > 0:
				c.pending[v.ID] = stored
				stored = nil
			}
		}
	}

	// Package unsafe allows unsafe.Pointer(v.Pointer()) for a reflect.Value,
	// and v can have the only claim on the object. So what a call gets has to
	// stay until its result is a pointer again.
	for _, b := range c.rpo {
		for _, v := range c.seq[b.ID] {
			if v.Op != OpConvert || c.def[v.ID] < 0 {
				continue
			}
			n := v.Args[0]
			for n.Op == OpCopy || (n.Op == OpAdd64 || n.Op == OpAdd32) && n.Args[1].isGenericIntConst() {
				n = n.Args[0]
			}
			if n.Op != OpSelectN {
				continue
			}
			call := n.Args[0]
			list := slices.Clone(c.pending[call.ID])
			for _, a := range call.Args {
				if n := c.node[a.ID]; n >= 0 {
					list = append(list, n)
				}
			}
			c.pending[v.ID] = list
		}
	}
}

// own returns the node that v defines.
func (c *claimer) own(v *Value) int32 {
	if c.def[v.ID] == nodeNone {
		c.def[v.ID] = int32(len(c.nodes))
		c.nodes = append(c.nodes, claimNode{v: v})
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
		if !c.address[v.ID] {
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
	if n == nodeMany {
		return nodeNone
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
	// If there is no single node for that, the claims are never given up.
	if m == nodeMany || n == nodeMany {
		return nodeMany
	}
	m, n = min(m, n), max(m, n)
	if n >= 0 && (m >= 0 || v.Op == OpPhi && !c.sdom.IsAncestorEq(c.nodes[n].v.Block, v.Block)) {
		if c.stable {
			c.nodes[n].leak = true
			if m >= 0 {
				c.nodes[m].leak = true
			}
		}
		return nodeMany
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
			if c.setsAll(v) {
				c.fresh[v.ID] = true // nothing to do here
				return
			}
			z := zero[v.Aux.(*ir.Name)]
			c.fresh[v.ID] = z.all
			c.ends[v.ID] = !z.all
			zero[v.Aux.(*ir.Name)] = zeroMem{true, ^uint64(0)}
		}
	case isCall(v):
		quiet := quietCall(v.Aux.(*AuxCall))
		if !quiet {
			c.ends[v.ID] = true
		}
		// Of the quiet functions only memmove writes to memory of the caller that
		// can have pointers.
		if !quiet || isSameCall(v.Aux, "runtime.memmove") {
			clear(zero)
		}
		for _, r := range c.results[v.ID] {
			if r.slot != nil {
				c.ends[v.ID] = true
				delete(zero, r.slot)
			}
		}
	case c.def[v.ID] >= 0 && isNewMemory(v):
		zero[v] = zeroMem{true, ^uint64(0)}
	case strings.HasPrefix(v.Op.String(), "Atomic"):
		c.ends[v.ID] = true
		clear(zero)
	}
}

// setsAll reports whether the next memory operation after the VarDef v is a
// Move that sets the whole variable. The Move gives up what the variable has,
// after it has claimed the new value. This must not happen before, because the
// source can be the variable itself: x = *p, where p is &x.
func (c *claimer) setsAll(v *Value) bool {
	for _, w := range c.seq[v.Block.ID][c.pos[v.ID]+1:] {
		if w.Op == OpMove {
			base, off, exact := slotBase(w.Args[0])
			return exact && off == 0 && base.Op == OpLocalAddr && base.Aux == v.Aux && w.AuxInt == v.Aux.(*ir.Name).Type().Size()
		}
		if w.Type.IsMemory() {
			break
		}
	}
	return false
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
	c.words = (len(c.nodes) + 63) / 64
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
		if !c.liveIn[r.ID].has(int32(i)) || n.leak || slices.Contains(c.held, int32(i)) {
			continue
		}
		if n.v.Block == c.f.Entry && isNewMemory(n.v) {
			c.held = append(c.held, int32(i))
		} else {
			n.claimed = true
			n.leak = true
		}
		changed = true
	}
	return changed
}

// claimPhis gives a claim to each phi that needs one. A phi can do without if
// all its operands do, and rely on no node: a node that only one operand
// relies on cannot be kept for the phi.
func (c *claimer) claimPhis() {
	for changed := true; changed; {
		changed = false
		for i := range c.nodes {
			n := &c.nodes[i]
			if n.claimed || n.v.Op != OpPhi {
				continue
			}
			for _, a := range n.v.Args {
				if m := c.node[a.ID]; m >= 0 && m != int32(i) && (c.nodes[m].claimed || c.keeper(m) >= 0) {
					n.claimed = true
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

// edgeUses calls use for the nodes that the phis of succ use on its edge i.
func (c *claimer) edgeUses(succ *Block, i int, use func(n int32)) {
	for _, phi := range c.seq[succ.ID] {
		if phi.Op != OpPhi {
			break
		}
		if n := c.node[phi.Args[i].ID]; n >= 0 {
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
	claim := func(n int32) {
		if !c.nodes[n].claimed {
			c.nodes[n].claimed = true
			c.bits.add(n)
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

// deaths returns the claims of block b that end at each of its values, and the
// values that take over the claim of their operand.
func (c *claimer) deaths(b *Block) (dead map[ID][]int32, moves map[ID]bool) {
	dead = map[ID][]int32{}
	moves = map[ID]bool{}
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
	return dead, moves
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
	c.edges = map[Edge]edgeCode{}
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
	f.invalidateCFG()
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

func (c *claimer) retain(pos src.XPos, ptr *Value) {
	c.stats.retain++
	c.call(pos, "ownretain", ptr)
}

func (c *claimer) release(pos src.XPos, list []int32) {
	for _, n := range list {
		c.stats.release++
		c.call(pos, "ownrelease", c.nodes[n].v)
	}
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
	dead, moves := c.deaths(b)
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

	if b == c.f.Entry && !slices.ContainsFunc(seq, func(v *Value) bool { return v.Op == OpInitMem }) {
		c.mem = b.NewValue0(b.Pos, OpInitMem, types.TypeMem)
		c.enter()
	}
	for i := phis; i < len(seq); i++ {
		v := seq[i]
		pos := v.Pos.WithNotStmt()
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
			if isPanic(v) && !moves[v.ID] && c.node[v.Args[1].ID] != nodeStatic {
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
					if _, lent := lentResult(v.Aux.(*AuxCall)); lent {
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
				c.retain(pos, v)
			}
			c.release(pos, dead[v.ID])
		}
	}

	if len(b.Succs) == 1 {
		c.edge(b.Pos, c.atEdge(b, 0))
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
			c.edges[Edge{b, i}] = c.atEdge(b, i)
		}
		for i := range b.Succs {
			if e := c.edges[Edge{b, i}]; len(b.Succs[i].b.Preds) > 1 && (len(e.claims) > 0 || len(e.dead) > 0) {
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
}

// edge writes the code for an edge into the current block.
func (c *claimer) edge(pos src.XPos, e edgeCode) {
	for _, ptr := range e.claims {
		c.retain(pos, ptr)
	}
	c.release(pos, e.dead)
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
		a := phi.Args[pred]
		switch m := c.node[a.ID]; {
		case m == nodeStatic:
		case m >= 0 && ends(m) && !c.all:
			live.remove(m) // the claim moves to the phi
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
	return edgeCode{claims, dead}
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
		if v.drop {
			c.f.ExitVars = append(c.f.ExitVars, v.name)
		}
	}
	for _, v := range c.vars {
		if v.enter == enterClaim {
			c.stats.bulk++
			c.call(pos, "ownclaimframe", c.typ(pos, v.name.Type()), c.addr(pos, v.name))
		}
	}
}

// exit writes the code before a return with the results v.
func (c *claimer) exit(v *Value, dead []int32) {
	pos := v.Pos.WithNotStmt()
	for _, a := range v.Args {
		n := c.node[a.ID]
		if c.lends || n == nodeNone || n == nodeStatic || !countedPointer(a.Type) {
			continue
		}
		if i := slices.Index(dead, n); i >= 0 && !c.all {
			dead = slices.Delete(dead, i, i+1)
			c.stats.moved++
			continue
		}
		c.retain(pos, a)
	}
	for _, x := range c.vars {
		if x.drop {
			c.stats.bulk++
			c.call(pos, "owndropframe", c.typ(pos, x.name.Type()), c.addr(pos, x.name))
		}
	}
	c.release(pos, dead)
	c.add(v)
}

// define replaces the VarDef v of a variable with slots. The variable is not
// undefined before, but has what the last round of a loop has left there.
func (c *claimer) define(v *Value) {
	name := v.Aux.(*ir.Name)
	if _, ok := c.varOf[name]; !ok {
		c.add(v)
		return
	}
	if !c.fresh[v.ID] {
		pos := v.Pos.WithNotStmt()
		c.stats.bulk++
		c.call(pos, "owndropframe", c.typ(pos, name.Type()), c.addr(pos, name))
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
		c.stats.bulk++
		if lent {
			c.call(pos, "ownclaimframe", c.typ(pos, r.typ), c.addr(pos, r.copy))
		}
		c.call(pos, "owndropframe", c.typ(pos, r.typ), c.addr(pos, r.slot))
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
