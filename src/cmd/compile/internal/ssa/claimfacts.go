// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/internal/obj"
	"cmd/internal/objabi"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// ClaimFacts are what the pass claims found out about a function, for its callers.
// The zero value says nothing.
type ClaimFacts struct {
	// Quiet says that the function ends no loans of its callers: it writes to no
	// slot that was there before the call, and does nothing that lets another
	// goroutine do so.
	Quiet bool

	// Lent has for each of the first registers with results a set of registers
	// with parameters. If it is not empty, the result is what one of these
	// parameters refers to, or was loaded through one of them from slots that are
	// intact when the function returns. So the result can be a loan.
	Lent [maxLentResult]uint32
}

const (
	maxLentResult = 9
	lentGlobal    = 1 << 31 // in a set of ClaimFacts.Lent: a slot of a global
)

func (facts *ClaimFacts) lends() bool { return facts.Lent != [maxLentResult]uint32{} }

// A function that can lend results is compiled twice. The second form, which lends
// them, has a symbol of its own, and only static calls use it: any other caller
// does not know what it calls, and takes the results for claims as always. The name
// is that of the function with objabi.LentMark and the list of the loans, because
// packages that compile the same instance of a generic function can come to
// different lists.

// lentList returns the list for the name.
func (facts *ClaimFacts) lentList() string {
	var loans []string
	for i, from := range facts.Lent {
		if from != 0 {
			loans = append(loans, fmt.Sprintf("%d=%x", i, from))
		}
	}
	return strings.Join(loans, ",")
}

// String returns the facts in the form that the export data has: "" if there are
// none.
func (facts ClaimFacts) String() string {
	s := facts.lentList()
	if facts.Quiet {
		s = "quiet " + s
	}
	return s
}

// ParseClaimFacts is the inverse of String.
func ParseClaimFacts(s string) (facts ClaimFacts, ok bool) {
	list, quiet := strings.CutPrefix(s, "quiet ")
	facts.Quiet = quiet
	if list == "" {
		return facts, true
	}
	for loan := range strings.SplitSeq(list, ",") {
		result, from, _ := strings.Cut(loan, "=")
		i, err := strconv.ParseUint(result, 10, 32)
		set, err1 := strconv.ParseUint(from, 16, 32)
		if err != nil || err1 != nil || i >= maxLentResult {
			return facts, false
		}
		facts.Lent[i] = uint32(set)
	}
	return facts, true
}

// Facts by *obj.LSym: those from other packages, those about the functions of this
// one, and those about the second forms.
var importedFacts, foundFacts, lentFacts sync.Map

// claimCallees has for each function of this package those that are compiled before
// it. It does not change while functions are compiled.
var claimCallees map[*ir.Func][]*obj.LSym

func loadFacts(m *sync.Map, fn *obj.LSym) ClaimFacts {
	facts, _ := m.Load(fn)
	known, _ := facts.(ClaimFacts)
	return known
}

// ImportClaimFacts makes the facts about a function of another package known.
func ImportClaimFacts(fn *obj.LSym, facts ClaimFacts) { importedFacts.Store(fn, facts) }

// ClaimFactsOf returns the facts about a function, for the export data.
func ClaimFactsOf(fn *obj.LSym) ClaimFacts {
	if facts := loadFacts(&importedFacts, fn); facts != (ClaimFacts{}) {
		return facts
	}
	return loadFacts(&foundFacts, fn)
}

// SetClaimCallees says for the functions of this package which others will have been
// compiled before them.
func SetClaimCallees(callees map[*ir.Func][]*obj.LSym) { claimCallees = callees }

// facts returns what the compilation of c.f can use about a function that it calls.
// If fn has not been compiled for certain, this is nothing, even if it has: the code
// must not depend on that. Such calls come from calls through an interface or a
// closure for which the backend finds the function.
func (c *claimer) facts(fn *obj.LSym) ClaimFacts {
	if c.all || fn == nil {
		return ClaimFacts{}
	}
	for _, m := range []*sync.Map{&lentFacts, &importedFacts} {
		if facts := loadFacts(m, fn); facts != (ClaimFacts{}) {
			return facts
		}
	}
	if slices.Contains(claimCallees[c.f.fe.Func()], fn) {
		return loadFacts(&foundFacts, fn)
	}
	return ClaimFacts{}
}

// LentSym returns the symbol for the second form of a function that has just been
// compiled, or nil if there is none.
func LentSym(fn *obj.LSym) *obj.LSym {
	facts := loadFacts(&foundFacts, fn)
	if !facts.lends() {
		return nil
	}
	return lentSym(fn, facts)
}

func lentSym(fn *obj.LSym, facts ClaimFacts) *obj.LSym {
	return base.Ctxt.LookupABIInit(fn.Name+objabi.LentMark+facts.lentList(), fn.ABI(), func(s *obj.LSym) {
		s.Pkg = "_" // other packages know only the name
		lentFacts.Store(s, facts)
	})
}

// useLent makes the calls in f use the second forms.
func (c *claimer) useLent() {
	for _, b := range c.f.Blocks {
		for _, v := range b.Values {
			if !isCall(v) || isTailCall(v) {
				continue
			}
			aux := v.Aux.(*AuxCall)
			if aux.Fn == nil || aux.ABI() != c.f.ABI1 {
				continue
			}
			if facts := c.facts(aux.Fn); facts.lends() {
				lent := *aux
				lent.Fn = lentSym(aux.Fn, facts)
				v.Aux = &lent
			}
		}
	}
}

// lenders returns the arguments that a result of a call in a register relies on.
// ok is false if the result is a claim.
func lenders(v *Value) (args []*Value, ok bool) {
	call := v.Args[0]
	aux := call.Aux.(*AuxCall)
	if arg, ok := lentResult(aux); ok {
		if arg < 0 {
			return nil, false
		}
		return []*Value{call.Args[arg]}, true
	}
	if aux.Fn == nil || v.AuxInt >= maxLentResult {
		return nil, false
	}
	from := loadFacts(&lentFacts, aux.Fn).Lent[v.AuxInt]
	if from == 0 {
		return nil, false
	}
	i := 0
	for _, p := range aux.ABIInfo().InParams() {
		for _, r := range p.Registers {
			if r < 31 && from>>r&1 != 0 {
				args = append(args, call.Args[i])
			}
			i++
		}
	}
	return args, true
}

// isLoan reports whether v, a result of a call in a register, comes without a claim.
func isLoan(v *Value) bool {
	aux := v.Args[0].Aux.(*AuxCall)
	if _, lent := lentResult(aux); lent {
		return true
	}
	return aux.Fn != nil && v.AuxInt < maxLentResult && loadFacts(&lentFacts, aux.Fn).Lent[v.AuxInt] != 0
}

// findLent finds the results that can be loans, and returns the list of what they
// rely on. c.lent says which ones may be, and has to say so when the code is
// written.
func (c *claimer) findLent() (lent [maxLentResult]uint32) {
	claims := [maxLentResult]bool{}
	for _, b := range c.rpo {
		if b.Kind != BlockRet {
			continue
		}
		result := b.Controls[0]
		if result.Op != OpMakeResult {
			return [maxLentResult]uint32{}
		}
		for i, a := range result.Args[:len(result.Args)-1] {
			if i >= maxLentResult || !countedPointer(a.Type) {
				continue
			}
			from, ok := c.reliesOn(a)
			lent[i] |= from
			claims[i] = claims[i] || !ok
		}
	}
	for i := range lent {
		if claims[i] || c.lent[i] == 0 {
			lent[i] = 0
		}
	}
	return lent
}

// reliesOn returns the registers with parameters that a result relies on, as in
// ClaimFacts. ok is false if it relies on anything else, or on a claim.
func (c *claimer) reliesOn(result *Value) (from uint32, ok bool) {
	work := []*Value{result}
	add := func(v *Value) {
		for _, w := range work {
			if v == w {
				return
			}
		}
		work = append(work, v)
	}
	for i := 0; i < len(work); i++ {
		if len(work) > 100 {
			return 0, false
		}
		v := work[i]
		n := c.node[v.ID]
		if n >= 0 && (c.support(n) >= 0 || c.nodes[n].leak) {
			return 0, false
		}
		// An address in the frame also has nodeStatic, but its slots are gone when
		// the function returns.
		switch v.Op {
		case OpAddr, OpConstNil, OpConst64, OpConst32:
			from |= lentGlobal
		case OpArgIntReg:
			if v.AuxInt >= 31 {
				return 0, false
			}
			from |= 1 << v.AuxInt
		case OpOffPtr, OpAddPtr, OpSubPtr, OpPtrIndex, OpNilCheck, OpCopy:
			add(v.Args[0])
		case OpLoad:
			if n == nodeStatic {
				from |= lentGlobal
				continue
			}
			add(v.Args[0])
		case OpPhi:
			for _, a := range v.Args {
				add(a)
			}
		case OpCondSelect:
			add(v.Args[0])
			add(v.Args[1])
		case OpSelectN:
			args, ok := lenders(v)
			if !ok {
				return 0, false
			}
			from |= lentGlobal
			for _, a := range args {
				add(a)
			}
		default:
			return 0, false
		}
	}
	return from, true
}

// tryLent finds out which results the function can lend. A result that cannot be
// a loan changes what the others rely on, so this can take several attempts.
func (c *claimer) tryLent() (lent [maxLentResult]uint32) {
	fn := c.f.fe.Func()
	if c.all || c.lends || c.f.OwnAux.ABI() != c.f.ABI1 || fn.HasDefer() {
		return lent
	}
	if name := fn.LSym.Name; obj.TrimInlineHash(name) != name {
		return lent // a closure in an inlined call; the linker sees a name that is not unique
	}
	defer func() { c.lent = [maxLentResult]uint32{} }()
	for i := range c.lent {
		c.lent[i] = ^uint32(0)
	}
	// The first time without any claims, to find out if it is worth it.
	for first := true; ; first = false {
		nodes, seq := append([]claimNode(nil), c.nodes...), append([][]*Value(nil), c.seq...)
		if !first {
			c.findTakers()
			c.findClaims()
		}
		lent = c.findLent()
		c.nodes, c.held = nodes, nil
		for _, b := range c.rpo {
			if len(seq[b.ID]) != len(c.seq[b.ID]) {
				c.setSeq(b, seq[b.ID]) // without the companions
			}
		}
		if lent == [maxLentResult]uint32{} || !first && lent == c.lent {
			return lent
		}
		c.lent = lent
	}
}
