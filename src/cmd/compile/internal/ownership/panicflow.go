// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Each exceptional exit has an origin. A failure returned by another
// function refers to all of its escaping exits. The zero value supplies
// no evidence, even if the failure bit itself is known.
type panicOrigin struct {
	callee   *ir.Func
	payload  *types.Type
	fault    byte
	sentinel *ir.Name
}

// These codes are part of the ownership export format. Only a runtime
// fault common to every escaping path can cross a package boundary.
// Different runtime faults still agree on the runtime.Error interface.
const (
	faultUnknown byte = iota
	faultRuntime
	faultDivide
	faultOverflow
	faultShift
	faultNil
	faultLength
)

// Match runtime.errorString.Error and the corresponding panic sites
// in runtime/panic.go and runtime/slice.go.
var faultMessages = [...]string{
	faultDivide:   "runtime error: integer divide by zero",
	faultOverflow: "runtime error: integer overflow",
	faultShift:    "runtime error: negative shift amount",
	faultNil:      "runtime error: invalid memory address or nil pointer dereference",
	faultLength:   "runtime error: makeslice: len out of range",
}

// Several eager operands can share a guard. All their implicit panics
// implement runtime.Error, but a shared edge need not have one message.
func guardedPanic(sites expressionFaults) panicOrigin {
	var common byte
	for _, n := range sites {
		k := faultRuntime
		switch n.Op() {
		case ir.ODIV, ir.OMOD:
			k = faultDivide
		case ir.OLSH, ir.ORSH:
			k = faultShift
		case ir.ODEREF:
			k = faultNil
		case ir.OMAKESLICE:
			if n.(*ir.MakeExpr).Cap == nil {
				k = faultLength
			}
		}
		if common != faultUnknown && common != k {
			return panicOrigin{fault: faultRuntime}
		}
		common = k
	}
	return panicOrigin{fault: common}
}

// Keep the failure bit ABI. Only exported functions and handlers that
// inspect a dynamic type require information about escaping panics.
// Build it from the emitted exits so that a guard proved unnecessary
// never forces its caller to account for an impossible panic.
type panicObservations struct {
	runtimeError bool
	bounds       map[ir.Node]bool
	assertions   map[*ir.Func]*recoveryAssertion
	escaping     map[*ir.Func][]panicOrigin
	inputs       map[*ir.CallExpr][]panicOrigin
}

func (p *panicObservations) add(fn *ir.Func, a *recoveryAssertion) {
	if p.assertions == nil {
		p.assertions = make(map[*ir.Func]*recoveryAssertion)
		p.inputs = make(map[*ir.CallExpr][]panicOrigin)
	}
	p.assertions[fn] = a
	p.runtimeError = p.runtimeError || runtimeErrorType(a.target)
}

type panicProjection struct {
	matches bool
	message string
}

// Resolve a whole connected set, including cycles. A single runtime
// failure bit cannot distinguish different observations at one join.
// Imported or synthetic failures with no local origin stay unproven.
func (p *panicObservations) resolve(a *recoveryAssertion, inputs []panicOrigin) (panicProjection, bool) {
	var result panicProjection
	seen := make(map[*ir.Func]bool)
	work := slices.Clone(inputs)
	found := false
	for len(work) != 0 {
		last := len(work) - 1
		origin := work[last]
		work = work[:last]
		if fn := origin.callee; fn != nil {
			if seen[fn] {
				continue
			}
			seen[fn] = true
			if len(p.escaping[fn]) == 0 {
				return panicProjection{}, false
			}
			work = append(work, p.escaping[fn]...)
			continue
		}
		var next panicProjection
		switch {
		case origin.fault != faultUnknown:
			if int(origin.fault) >= len(faultMessages) {
				return panicProjection{}, false
			}
			switch {
			case a.target == types.ErrorType || runtimeErrorType(a.target) || a.target.IsEmptyInterface():
				next.matches = true
			case !scalar(a.target) && !a.target.IsString():
				return panicProjection{}, false
			}
		case origin.sentinel != nil:
			switch {
			case a.target == types.ErrorType || a.target.IsEmptyInterface():
				next.matches = true
			case runtimeErrorType(a.target):
			case !scalar(a.target) && !a.target.IsString():
				return panicProjection{}, false
			}
		case origin.payload != nil:
			if a.target.IsInterface() {
				next.matches = typecheck.Implements(origin.payload, a.target)
			} else {
				next.matches = types.Identical(origin.payload, a.target)
			}
		default:
			return panicProjection{}, false
		}
		if next.matches && len(a.messages) != 0 {
			if origin.sentinel != nil {
				fact, ok := typecheck.Target.OwnershipSentinels[origin.sentinel]
				if !ok {
					return panicProjection{}, false
				}
				next.message = fact.Text
			} else if origin.fault != 0 && faultMessages[origin.fault] != "" {
				next.message = faultMessages[origin.fault]
			} else {
				return panicProjection{}, false
			}
		}
		if found && next != result {
			return panicProjection{}, false
		}
		found = true
		result = next
	}
	return result, found || len(inputs) == 0
}

// Specialize only direct handler calls that replay recorded. Ordinary
// exits keep zero arguments. The pending bit still decides whether the
// recovered value exists, including after a conditional registration.
func (p *panicObservations) bind(n ir.Node) {
	if p == nil || p.assertions == nil {
		return
	}
	fn := directTarget(n)
	a := p.assertions[fn]
	if a == nil {
		return
	}
	call := n.(*ir.CallExpr)
	inputs, ok := p.inputs[call]
	if !ok || call.Fun != fn.Nname || call.GoDefer || len(call.Args) != fn.Type().NumParams() ||
		len(call.Args) < 2 || call.Args[0].Type() != types.Types[types.TBOOL] ||
		call.Args[1].Type() != types.Types[types.TBOOL] ||
		len(a.messages) != 0 && (len(call.Args) < 3 || call.Args[2].Type() != types.Types[types.TSTRING]) {
		reject(call, "missing recovery observation edge")
		return
	}
	result, ok := p.resolve(a, inputs)
	if !ok {
		reject(call, "cannot establish a single recovered type test or error message on this failure path")
		return
	}
	call.Args[1] = ir.NewBasicLit(call.Pos(), types.Types[types.TBOOL], constant.MakeBool(result.matches))
	if len(a.messages) != 0 {
		call.Args[2] = ir.NewBasicLit(call.Pos(), types.Types[types.TSTRING], constant.MakeString(result.message))
	}
}

// summarize propagates runtime fault kinds along the reverse call graph.
// An edge can change from unseen to one kind, then to any runtime fault,
// then to unknown. Cycles without a concrete source prove nothing.
func (p *panicObservations) summarize(pkg *ir.Package, signals unwindPlan) {
	if len(signals) == 0 {
		return
	}
	callers := make(map[*ir.Func][]*ir.Func)
	kinds := make(map[*ir.Func]byte)
	var work []*ir.Func
	join := func(fn *ir.Func, k byte) {
		if old, ok := kinds[fn]; ok {
			if old == k || old == faultUnknown {
				return
			}
			if k != faultUnknown {
				if old == faultRuntime {
					return
				}
				k = faultRuntime
			}
		}
		kinds[fn] = k
		work = append(work, fn)
	}
	for fn := range signals {
		if k := pkg.OwnershipSummaries[fn].RuntimeFault; k != 0 {
			p.escaping[fn] = []panicOrigin{{fault: k}}
		}
		if len(p.escaping[fn]) == 0 {
			join(fn, faultUnknown)
		}
		for _, src := range p.escaping[fn] {
			if src.callee != nil && signals[src.callee] != nil {
				callers[src.callee] = append(callers[src.callee], fn)
			} else {
				join(fn, src.fault)
			}
		}
	}
	for len(work) != 0 {
		i := len(work) - 1
		fn := work[i]
		work = work[:i]
		for _, caller := range callers[fn] {
			join(caller, kinds[fn])
		}
	}
	for fn, k := range kinds {
		if k != faultUnknown {
			fact := pkg.OwnershipSummaries[fn]
			if fact.Unwinds && fact.RuntimeFault != k {
				fact.RuntimeFault = k
				saveSummary(pkg, fn, fact)
			}
		}
	}
}
