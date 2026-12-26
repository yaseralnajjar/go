// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package lifetime determines, for each place in a package that creates
// storage, who could be responsible for releasing it and when.
//
// The analysis only reports. Nothing in the compiler depends on it.
//
// Each function is translated into a Graph, which makes the order of
// evaluation and the paths taken by a panic explicit. A solver then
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
// Functions are analyzed as written. A conversion between string and []byte
// that a function returns makes a copy, but that can change if the function
// is inlined, because later passes then see the use of the result. A
// compiler that releases storage as reported must not inline such a
// function first.
package lifetime

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A program holds what is shared by the analyses of all functions of a
// package.
type program struct {
	funcs   []*ir.Func
	layouts *layouts
	uses    map[*ir.Name]varUse
	results map[*ir.Func]*result
	order   []*result
}

// A result is the outcome for one function: a solution, or the reason
// why there is none.
type result struct {
	fn     *ir.Func
	solved *solver
	failed *unsupported
}

// analyze runs the analysis on fns, the functions of a package.
func analyze(fns []*ir.Func) *program {
	p := &program{
		funcs:   fns,
		layouts: newLayouts(),
		uses:    variableUses(fns),
		results: make(map[*ir.Func]*result),
	}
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
	return p
}

func (p *program) function(fn *ir.Func) {
	if len(fn.Body) == 0 {
		return
	}
	r := &result{fn: fn}
	g, fail := build(fn, p.layouts, p.uses)
	if fail == nil {
		if n := g.undefined(); n != nil {
			fail = &unsupported{n, "use of a variable outside its scope"}
		} else if r.solved = solve(g, g.liveness(), p.resolve); r.solved == nil {
			fail = &unsupported{fn, "too large"}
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
	case fn.Sym().Pkg != types.LocalPkg:
		return importedSummary(fn, p.layouts), 0
	case fn.Pragma&ir.Noescape != 0:
		return noescapeSummary(fn, p.layouts), 0
	}
	return nil, causeNoBody
}

// A varUse says how the functions of a package use a variable.
type varUse uint8

const (
	// It is assigned after it first has a value. Package escape has the
	// same notion, and a closure refers to such a variable itself.
	useAssigned varUse = 1 << iota
	useCaptured        // by a closure
)

func variableUses(fns []*ir.Func) map[*ir.Name]varUse {
	uses := make(map[*ir.Name]varUse)
	// The assignment def, if not nil, may be the one that defines them.
	assign := func(def ir.Node, lhs ...ir.Node) {
		for _, x := range lhs {
			if x == nil {
				continue
			}
			n, ok := ir.OuterValue(x).(*ir.Name)
			if ok && (def == nil || n.Defn != def || n.IsClosureVar()) {
				uses[n.Canonical()] |= useAssigned
			}
		}
	}
	visit := func(n ir.Node) {
		switch n := n.(type) {
		case *ir.AssignStmt:
			if x, ok := n.X.(*ir.Name); ok && n.Y == nil && x.Defn == nil {
				break // the declaration of a variable without a value
			}
			assign(n, n.X)
		case *ir.AssignListStmt:
			assign(n, n.Lhs...)
		case *ir.AssignOpStmt:
			assign(nil, n.X)
		case *ir.RangeStmt:
			// Every iteration assigns. That could be to new variables, but
			// the compiler makes no difference.
			assign(nil, n.Key, n.Value)
		}
	}
	for _, fn := range fns {
		if !fn.IsClosure() {
			ir.VisitFuncAndClosures(fn, visit)
		}
		for _, cv := range fn.ClosureVars {
			uses[cv.Canonical()] |= useCaptured
		}
	}
	return uses
}
