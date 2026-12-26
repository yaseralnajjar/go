// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A closed family may have links in both directions between different
// records, including an inline record used as a sentinel. A path that
// returns to its starting type through a different struct distinguishes
// these from the homogeneous chains handled by lowerChains.
func graphFamily(t *types.Type) bool {
	if t == nil || !t.IsStruct() || t.Sym() == nil || t.HasShape() || t.IsFullyInstantiated() || !t.HasPointers() {
		return false
	}
	seen := map[*types.Type]bool{t: true}
	pending := []*types.Type{t}
	cyclic := false
	for len(pending) != 0 {
		v := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, f := range v.Fields() {
			u := f.Type
			if scalar(u) || u.IsEmptyInterface() {
				continue
			}
			if u.IsPtr() && u.Sym() == nil {
				u = u.Elem()
			}
			if !u.IsStruct() || u.Sym() == nil || u.HasShape() || u.IsFullyInstantiated() {
				return false
			}
			if u == t && v != t {
				cyclic = true
			}
			if !seen[u] {
				seen[u] = true
				pending = append(pending, u)
			}
		}
	}
	return cyclic
}

// Graph bodies have no callable ABI. The consumer must establish a
// closed set of objects and check every executed operation itself.
func graphSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.IsVariadic() || sig.HasShape() || sig.NumResults() > 1 || fn.Wrapper() || fn.ABIWrapper() || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	found := false
	for _, group := range [][]*types.Field{sig.RecvParams(), sig.Results()} {
		for _, arg := range group {
			t := arg.Type
			if scalar(t) || t.IsEmptyInterface() {
				continue
			}
			if !t.IsPtr() || t.Sym() != nil || !graphFamily(t.Elem()) {
				return false
			}
			found = true
		}
	}
	return found
}

// GraphTemplate reports whether a call requires projection into a
// caller's graph before specializing its interface payloads.
func GraphTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && graphSignature(fn)
}

func graphBody(fn *ir.Func) bool {
	return concreteDeclaration(fn) && fn.Pragma&^ir.Noinline == 0 && !ir.Any(fn, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OCLOSURE, ir.OGO, ir.ODEFER, ir.OGOTO, ir.OLABEL:
			return true
		}
		return false
	})
}

type graphBodies struct {
	pkg    *ir.Package
	read   func(*ir.Package, *ir.Func) *ir.Func
	local  map[*ir.Func]bool
	bodies map[*ir.Func]*ir.Func
}

func (b *graphBodies) body(target *ir.Func) *ir.Func {
	if b.local[target] {
		return target
	}
	if fn, ok := b.bodies[target]; ok {
		return fn
	}
	if !GraphTemplate(b.pkg, target) {
		return nil
	}
	fn := readFrame(b.pkg, target, b.read)
	if fn == nil || !graphBody(fn) {
		return nil
	}
	b.bodies[target] = fn
	return fn
}

func placeGraphs(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	if base.Ctxt.Pkgpath != "main" && base.Flag.Cfg.OwnershipRoots == nil {
		return
	}
	b := graphBodies{pkg: pkg, read: read, local: make(map[*ir.Func]bool), bodies: make(map[*ir.Func]*ir.Func)}
	for _, fn := range pkg.Funcs {
		if graphSignature(fn) && graphBody(fn) {
			b.local[fn] = true
			markTemplate(pkg, fn)
		}
	}
	if len(pkg.OwnershipTemplates) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if b.local[fn] || !concreteDeclaration(fn) {
			continue
		}
		ir.WithFunc(fn, func() { b.project(fn) })
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !b.local[fn] {
			return false
		}
		fn.Body = nil
		return true
	})
}
