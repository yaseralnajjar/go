// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"encoding/binary"
	"errors"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Callers in other packages get the summary of a function from the export
// data, without its outline. For them it is a contract:
//
//   - It is an upper bound of what a call does at any time, on every path and
//     for all arguments, also if it panics, and in the goroutines it starts.
//     A cause for an operand means that nothing is promised about the storage,
//     except that the function does not release it.
//   - A result that is fresh, and neither mixed nor unplanned, is nil at every
//     return, or refers to read-only data or to a heap object that this call
//     has made. The object does not share its allocation with others, and
//     nothing leads to it except what the summary names. The function does not
//     release it. The caller has to.
//   - If the function signals, a fresh result can also be mixed, except with
//     storage that another object or result may own. Then the function tells
//     each time whether the result is new, and in that case the same holds. See
//     told, and ownhand in package runtime.
//   - The function releases nothing that existed before the call.
//   - There are no silent assumptions. In particular, what a call of unknown
//     target may do is part of the summary.
//
// This holds if both packages are compiled with -d=lowerlifetime. A function
// without a summary may do anything that its escape tags allow.
//
// The format is a byte with the version, the flags of the function, and then
// each input word and each result word. The signature tells how many there
// are. The flags of each part are a byte, some of which say that a set follows
// as a varint. Package noder transports the bytes and does not look at them.
// Whoever changes the format or what it means changes the version.
const exportVersion = 5

// export hands the summaries of the package to package noder. Closures are left
// out. They have an input that the signature does not show.
func (p *program) export() {
	for _, r := range p.order {
		if r.solved != nil && len(r.fn.ClosureVars) == 0 && r.fn.Sym().Pkg == types.LocalPkg && !p.special(r.fn.Sym()) {
			typecheck.Target.Lifetimes[r.fn] = encode(&r.solved.effect)
		}
	}
	for _, fn := range p.funcs {
		p.linked(fn)
	}
}

// special reports whether the body of a function of the runtime is not what
// callers have to know. The compiler replaces intrinsic functions where they are
// called. And abi.NoEscape hides its operand by way of an integer, which counts
// as keeping it. It is only a conversion, and importedSummary says that.
func (p *program) special(sym *types.Sym) bool {
	return p.apart && (ir.IsIntrinsicSym(sym) || base.Ctxt.Pkgpath == "internal/abi" && sym.Name == "NoEscape")
}

func encode(sum *summary) string {
	c := &coder{data: []byte{exportVersion}}
	c.summary(sum)
	return string(c.data)
}

var errMalformed = errors.New("malformed summary")

// decode returns the summary of a function with signature sig. It fails if
// data is not exactly what encode returns for such a function.
func decode(data string, sig *types.Type, l *layouts) (*summary, error) {
	if data == "" || data[0] != exportVersion {
		return nil, errors.New("summary of another version")
	}
	sum := new(summary)
	inputs, results := int32(0), int32(0)
	for _, f := range sig.RecvParams() {
		n := l.of(f.Type).len()
		sum.params = append(sum.params, n)
		inputs += n
	}
	for _, f := range sig.Results() {
		results += l.of(f.Type).len()
	}
	sum.inputs, sum.results = make([]inputEffect, inputs), make([]resultEffect, results)
	c := &coder{reading: true, data: []byte(data[1:])}
	c.summary(sum)
	if c.failed || encode(sum) != data {
		return nil, errMalformed
	}
	return sum, nil
}

// mustDecode returns the summary that the export data has for fn.
func mustDecode(fn *ir.Func, l *layouts) *summary {
	sum, err := decode(typecheck.Target.Lifetimes[fn], fn.Type(), l)
	if err != nil {
		base.Fatalf("%v: %v", fn, err)
	}
	return sum
}

// A coder writes a summary or reads one, so that both follow the same
// description of the format.
type coder struct {
	reading bool
	data    []byte // what is written, or left to read
	failed  bool   // what was read is not a summary
}

func (c *coder) summary(sum *summary) {
	inputs, results := wordSet(len(sum.inputs))|1<<unknownInput, wordSet(len(sum.results))
	opaque := sum.opaque != 0
	c.flags(&sum.meddles, &sum.recovers, &sum.untyped, &opaque, &sum.signals)
	c.causes(opaque, &sum.opaque)
	for i := range sum.inputs {
		for level := range sum.inputs[i] {
			e := &sum.inputs[i][level]
			causes, into, within := e.causes != 0, e.into != 0, e.within != 0
			c.flags(&e.written, &e.linked, &e.called, &e.opened, &causes, &into, &within)
			c.causes(causes, &e.causes)
			c.set(into, &e.into, inputs)
			c.set(within, &e.within, inputs)
		}
	}
	for i := range sum.results {
		r := &sum.results[i]
		with, from, keeps := r.with != 0, r.inputs != [2]uint64{}, r.keeps.inputs != [2]uint64{}
		c.flags(&r.fresh, &r.cyclic, &r.unplanned, &r.unknown, &r.keeps.unknown, &with, &from, &keeps)
		c.set(with, &r.with, results)
		for level := range r.inputs {
			c.set(from, &r.inputs[level], inputs)
		}
		for level := range r.keeps.inputs {
			c.set(keeps, &r.keeps.inputs[level], inputs)
		}
	}
}

// wordSet returns the set of all of n words, in the form of inputBit.
func wordSet(n int) uint64 { return 1<<min(n, lastInput+1) - 1 }

func (c *coder) flags(list ...*bool) {
	x := byte(0)
	if c.reading {
		if len(c.data) == 0 {
			c.failed = true
			return
		}
		x, c.data = c.data[0], c.data[1:]
		for i, p := range list {
			*p = x>>i&1 != 0
		}
		return
	}
	for i, p := range list {
		if *p {
			x |= 1 << i
		}
	}
	c.data = append(c.data, x)
}

func (c *coder) causes(there bool, x *cause) {
	y := uint64(*x)
	c.set(there, &y, 1<<numCauses-1)
	*x = cause(y)
}

// set writes or reads x, a subset of all, if it is there.
func (c *coder) set(there bool, x *uint64, all uint64) {
	if !there {
		return
	}
	if !c.reading {
		c.data = binary.AppendUvarint(c.data, *x)
		return
	}
	y, n := binary.Uvarint(c.data)
	if n <= 0 || y&^all != 0 {
		c.failed = true
		return
	}
	*x, c.data = y, c.data[n:]
}
