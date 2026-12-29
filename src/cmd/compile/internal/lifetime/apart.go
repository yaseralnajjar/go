// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
)

// Summarize puts fns, the functions of a package of the runtime, in the order of
// evaluation and analyzes them, only for the export data. The code of such a
// package is not made from fns, but from functions with the same bodies that
// were compiled with all optimizations.
func Summarize(fns []*ir.Func) {
	order(fns)
	p := newProgram(fns)
	p.apart = true
	p.analyze()
	p.export()
	if base.Debug.Lifetime != 0 {
		p.report()
	}
}

// loosen takes back what the summary says too much if the code of the function
// was compiled apart.
//
// Package ssa may put several variables of one function into a single object
// there, which the caller cannot release for one of them. And while a function of
// the runtime reads a variable again and again, another thread may do anything:
// the operations of internal/runtime/atomic do not all look different from an
// ordinary load. Such a change is not part of an outline, so there is none.
func (v *solver) loosen() {
	for id, site := range v.Sites {
		if site.Kind == siteVariable {
			for _, w := range v.facts[id].returned {
				v.effect.results[w].unplanned = true
			}
		}
	}
	v.effect.meddles = true
	v.effect.out = nil
}
