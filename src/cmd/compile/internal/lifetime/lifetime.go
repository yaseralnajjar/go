// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package lifetime determines, for each place in a package that creates
// storage, who could be responsible for releasing it and when.
//
// The analysis reports, and on request the functions are changed so that they
// release storage that has a single owner, see lowering.
//
// It works on functions that package walk has put in the order of evaluation.
// Each is translated into a Graph, which makes the paths taken by a panic
// explicit. A solver then
// computes at every point which slots and objects may refer to which
// storage and who owns it, and derives a summary for use by callers.
// Functions are visited callees first. A function with a form that the
// translation does not model is reported as not analyzed, and its
// callers assume the worst.
//
// The analysis relies on the following. The program has no data races, and
// it changes storage only in ways that the types show, except in functions
// that use package unsafe to convert a pointer and in callers that may get
// such a pointer from them. These follow the rules of that package. In
// particular a pointer stays within the object that it was made from,
// whatever the arithmetic, and an integer keeps nothing alive. A pointer is
// converted only to one whose target is no larger, and has pointers in the
// same places. It follows that reading a string through a *[16]byte, or
// going from a field to the struct around it, is not covered.
//
// To release a nil pointer has no effect, nor does it to release anything
// that is not in the heap, such as read-only data, the zero value that the
// runtime shares, or the address of all storage without a size. Releasing
// storage does not release what it refers to: the report names the
// container of storage that is held, but nothing here shows that the
// container is the only one.
//
// What escape analysis has decided is final here: storage that it leaves in
// the frame needs no release, and a conversion that makes a copy goes on doing
// so. Package ssa makes an exception for a string whose only use is as a key
// of a map operation. It then uses the []byte in place, which is no longer the
// case if something releases the string.
package lifetime

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A program holds what is shared by the analyses of all functions of a
// package.
type program struct {
	funcs   []*ir.Func
	layouts *layouts
	results map[*ir.Func]*result
	order   []*result
	imports map[*ir.Func]*summary // used so far
	apart   bool                  // the code of the package is not made from funcs, see Summarize
}

// A result is the outcome for one function: a solution, or the reason
// why there is none.
type result struct {
	fn     *ir.Func
	solved *solver
	failed *unsupported
}

// analyze runs the analysis on fns, the functions of a package. They have to
// be ordered, see Lower.
func analyze(fns []*ir.Func) *program {
	p := newProgram(fns)
	p.analyze()
	return p
}

func newProgram(fns []*ir.Func) *program {
	return &program{
		funcs:   fns,
		layouts: newLayouts(),
		results: make(map[*ir.Func]*result),
		imports: make(map[*ir.Func]*summary),
	}
}

func (p *program) analyze() {
	fns := p.funcs
	ir.VisitFuncsBottomUp(fns, func(list []*ir.Func, recursive bool) {
		// A closure is in the same list as the function that contains
		// it, after it. The outer function needs the closure's summary.
		for _, fn := range slices.Backward(list) {
			p.function(fn)
		}
	})
	// The visit reaches closures through the function that contains
	// them. Do not rely on that for completeness.
	for _, fn := range fns {
		if p.results[fn] == nil {
			p.function(fn)
		}
	}
}

func (p *program) function(fn *ir.Func) {
	if len(fn.Body) == 0 {
		return
	}
	r := &result{fn: fn}
	g, fail := build(fn, p.layouts)
	if fail == nil {
		if n := g.undefined(); n != nil {
			fail = &unsupported{n, "use of a variable outside its scope"}
		} else if r.solved = solve(g, g.liveness(), p.resolve); r.solved == nil {
			fail = &unsupported{fn, "too large"}
		} else if p.apart {
			r.solved.loosen()
		}
	}
	r.failed = fail
	p.results[fn] = r
	p.order = append(p.order, r)
}

// resolve returns the summary of fn for use at a call. If there is none
// it returns the reason why the arguments have to count as shared.
func (p *program) resolve(fn *ir.Func) (*summary, cause) {
	if fn == nil {
		return nil, causeDynamic
	}
	if r := p.results[fn]; r != nil {
		if r.solved == nil {
			return nil, causeNotAnalyzed
		}
		return &r.solved.effect, 0
	}
	switch {
	case len(fn.Body) != 0:
		// The function calls itself, perhaps through others.
		return nil, causeRecursive
	case fn.Sym().Pkg != types.LocalPkg, p.linked(fn) != nil:
		return p.imported(fn), 0
	case fn.Pragma&ir.Noescape != 0:
		return noescapeSummary(fn, p.layouts), 0
	}
	return nil, causeNoBody
}

// imported returns the summary of a function whose body is in another package.
// If that has none in its export data, the escape tags have to do.
func (p *program) imported(fn *ir.Func) *summary {
	sum := p.imports[fn]
	if sum != nil {
		return sum
	}
	if typecheck.Target.Lifetimes[fn] == "" {
		sum = importedSummary(fn, p.layouts)
	} else {
		sum = mustDecode(fn, p.layouts)
	}
	p.imports[fn] = sum
	return sum
}

// linked returns the summary of a function of this package whose body is in
// another one, or nil if there is none. It also adds the summary to the export
// data.
func (p *program) linked(fn *ir.Func) *summary {
	body := typecheck.Target.Linked[fn]
	if body == nil {
		return nil
	}
	if sum := p.imports[fn]; sum != nil {
		return sum
	}
	sum := linkedSummary(fn, body, p.layouts)
	if sum != nil {
		p.imports[fn] = sum
		typecheck.Target.Lifetimes[fn] = encode(sum)
	}
	return sum
}
