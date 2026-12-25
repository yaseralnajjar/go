// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
)

// A worker cannot take a snapshot of a field whose binding may change
// after launch. A synchronous method, however, can use the caller's
// binding throughout. Expose those accesses before lifting immutable
// inputs, so channel identity, close and transfer proofs see one flow.
// Any access left in another frame still fails the immutability check.
func (in *receiverInputs) expandUpdates(p *syncMethods) {
	if len(in.mutable) == 0 {
		return
	}
	keys := make(map[*ir.Func]syncMethodKey)
	for key, fn := range p.instances {
		keys[fn] = key
	}
	var main *ir.Func
	cost := make(map[*ir.Func]int)
	budget := 0
	ir.VisitFuncsBottomUp(p.pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			key, ok := keys[fn]
			if frameMain(fn) {
				main = fn
			} else if !ok || key.method.Pragma != 0 || fn.Type().NumResults() != 0 || fn.Type().IsVariadic() {
				continue
			}
			size := 0
			needed := false
			ir.Visit(fn, func(n ir.Node) {
				size++
				if in.mutable.Has(in.field(n)) || cost[directTarget(n)] != 0 {
					needed = true
				}
			})
			if needed && ok {
				cost[fn] = size
			}
			budget += 8 * size // same growth limit as expandChannelCalls
		}
	})
	if main == nil || len(cost) == 0 {
		return
	}

	// Only splice into the entry sequence. A make in a loop or a
	// conditional is not a single unconditional channel creation.
	writes := indexOracle(main)
	ir.WithFunc(main, func() {
		var out, pending ir.Nodes
		push := func(body ir.Nodes) {
			for _, stmt := range slices.Backward(body) {
				pending = append(pending, stmt)
			}
		}
		push(main.Body)
		for len(pending) > 0 {
			i := len(pending) - 1
			stmt := pending[i]
			pending = pending[:i]
			target := directTarget(stmt)
			if cost[target] == 0 {
				out = append(out, stmt)
				continue
			}
			call := stmt.(*ir.CallExpr)
			budget -= cost[target]
			if budget < 0 {
				reject(call, "channel call graph exceeds the checked expansion budget")
				return
			}
			if !channelArguments(main, target, call, writes()) {
				reject(call, "channel update requires stable handles and scalar arguments")
				return
			}
			fn := p.boundFrame(keys[target])
			if fn != nil {
				lowerDeferredUnlock(fn)
			}
			if fn == nil || !channelBody(fn) {
				reject(call, "channel update requires a synchronous method with local control flow")
				return
			}
			adoptFrameLocals(main, fn)
			push(bindFrameArguments(main, fn, call, fn.Body))
		}
		main.Body = out
	})
	if base.Errors() == 0 {
		discardUnreferenced(p.pkg, func(fn *ir.Func) bool { return cost[fn] != 0 })
	}
}
