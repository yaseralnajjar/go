// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// An error adapter in the last result position has no continuation.
// Expose its branches to the caller's existing error and cleanup graph.
// This keeps the original error binding, including the distinction
// between a message, a matching cause and a presence-only result.
func expandErrorTails(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	if read == nil {
		return
	}
	adapters := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		sig := fn.Type()
		if sig.Recv() == nil && sig.NumResults() == 1 && sig.Result(0).Type == types.ErrorType &&
			sig.Result(0).Sym == nil && !sig.IsVariadic() && !sig.HasShape() && !types.IsExported(fn.Sym().Name) &&
			fn.Pragma == 0 && concreteBody(fn) && !fn.Nname.Addrtaken() && !pkg.OwnershipTemplates[fn] &&
			slices.ContainsFunc(sig.Params(), func(f *types.Field) bool { return f.Type == types.ErrorType }) &&
			tailFrame(fn) && frameParameters(fn) {
			adapters[fn] = true
		}
	}
	if len(adapters) == 0 {
		return
	}
	// Expand only leaves, even when two adapters call each other.
	leaf := make(map[*ir.Func]bool)
	for fn := range adapters {
		leaf[fn] = !ir.Any(fn, func(n ir.Node) bool { return adapters[directTarget(n)] })
	}
	for _, caller := range pkg.Funcs {
		if adapters[caller] || !errorCallSignature(caller.Type()) || !tailFrame(caller) {
			continue
		}
		ir.WithFunc(caller, func() {
			rewriteStatements(caller, func(n ir.Node) ir.Nodes {
				ret, ok := n.(*ir.ReturnStmt)
				if !ok || len(ret.Init()) != 0 || len(ret.Results) == 0 || len(ret.Results) != caller.Type().NumResults() {
					return nil
				}
				last := len(ret.Results) - 1
				target := directTarget(ret.Results[last])
				if !leaf[target] {
					return nil
				}
				call := ret.Results[last].(*ir.CallExpr)
				prefix := ret.Results[:last]
				if !errorTailInputs(caller, prefix, call, target) {
					return nil
				}
				return bindErrorTail(caller, readFrame(pkg, target, read), call, prefix)
			})
		})
	}
	discardUnreferenced(pkg, func(fn *ir.Func) bool { return leaf[fn] })
}

// Keep error inputs as the caller's own bindings. Give the adapter
// independent scalar and string slots, so assignments to its parameters
// cannot change either the original argument or an earlier result.
func bindErrorTail(caller, fn *ir.Func, call *ir.CallExpr, prefix ir.Nodes) ir.Nodes {
	if fn == nil || !frameParameters(fn) || !tailFrame(fn) {
		reject(call, "error adapter requires a self-contained body")
		return nil
	}
	copies := make(map[*ir.Name]*ir.Name)
	for i, f := range fn.Type().Params() {
		if f.Type == types.ErrorType {
			x := f.Nname.(*ir.Name)
			if ir.Reassigned(x) {
				reject(call, "error adapter must preserve its incoming binding")
				return nil
			}
			copies[x] = call.Args[i].(*ir.Name)
		}
	}
	adoptFrameLocals(caller, fn)
	body := bindFrame(caller, fn, call, fn.Body, copies)
	ir.VisitList(body, func(n ir.Node) {
		if r, ok := n.(*ir.ReturnStmt); ok {
			r.Results = append(slices.Clone(prefix), r.Results...)
		}
	})
	return body
}

// The prefix is evaluated before the call in Go. Delay only reads
// whose value cannot change as a result of executing the callee.
func errorTailInputs(caller *ir.Func, prefix ir.Nodes, call *ir.CallExpr, target *ir.Func) bool {
	stable := func(v ir.Node) bool {
		if len(v.Init()) != 0 {
			return false
		}
		if v.Op() == ir.OLITERAL {
			return true
		}
		x, ok := v.(*ir.Name)
		return ok && x.Curfn == caller && stableInput(x)
	}
	if !directErrorCall(call) || len(call.Fun.Init()) != 0 || call.RType != nil || len(call.Args) != target.Type().NumParams() {
		return false
	}
	for _, v := range prefix {
		if !scalar(v.Type()) || !stable(v) {
			return false
		}
	}
	for i, v := range call.Args {
		t := target.Type().Param(i).Type
		if !types.IdenticalStrict(t, v.Type()) || !stable(v) || !scalar(t) && !t.IsString() && t != types.ErrorType {
			return false
		}
		if t == types.ErrorType && v.Op() != ir.ONAME {
			return false
		}
	}
	return true
}
