// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The signature selects candidate templates. Recheck the mapping from
// parameters to fields in the imported body before using it.
func recordInputs(ptr *types.Type, params []*types.Field) bool {
	headers := borrowedHeaders(ptr)
	if headers == 0 {
		return false
	}
	used := classifyHeaders(params)
	return used != 0 && used&^headers == 0
}

func recordFactorySignature(fn *ir.Func) bool {
	sig := fn.Type()
	return sig.Recv() == nil && !sig.IsVariadic() && !sig.HasShape() && sig.NumResults() == 1 &&
		(recordInputs(sig.Result(0).Type, sig.Params()) || bundleInputs(sig)) && fn.Sym().Linkname == "" &&
		fn.Pragma&^ir.Noinline == 0 && !ir.IsIntrinsicSym(fn.Sym())
}

func recordFactory(fn *ir.Func) *recordInit {
	if !concreteBody(fn) || !recordFactorySignature(fn) || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	addr, ok := ret.Results[0].(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || len(addr.Init()) != 0 || addr.Type() != fn.Type().Result(0).Type {
		return nil
	}
	return recordInitializer(addr.X, addr.Type(), fn.Type().Params())
}

// Each argument initializes exactly one field. A separate index for
// each argument preserves the distinction between same-typed headers.
type recordInit struct {
	lit   *ir.CompLitExpr
	slots []int // argument index to literal element
}

func recordInitializer(value ir.Node, ptr *types.Type, params []*types.Field) *recordInit {
	lit, ok := value.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || lit.Type() != ptr.Elem() ||
		len(params) > len(lit.List) || lit.Prealloc != nil {
		return nil
	}
	inputs := make(map[*ir.Name]int, len(params))
	for i, p := range params {
		name, _ := p.Nname.(*ir.Name)
		if name == nil || ir.IsBlank(name) {
			return nil
		}
		inputs[name] = i
	}
	slots := make([]int, len(params))
	for i, elt := range lit.List {
		k, ok := elt.(*ir.StructKeyExpr)
		if !ok || k.Field == nil || k.Value == nil || len(k.Init()) != 0 || len(k.Value.Init()) != 0 || k.Field.Type != k.Value.Type() {
			return nil
		}
		if scalar(k.Field.Type) && k.Value.Op() == ir.OLITERAL {
			continue
		}
		name, ok := k.Value.(*ir.Name)
		arg, found := inputs[name]
		if !ok || !found {
			return nil
		}
		slots[arg] = i
		delete(inputs, name)
	}
	if len(inputs) != 0 {
		return nil
	}
	return &recordInit{lit: lit, slots: slots}
}

// Reordering stable names and constants is harmless. A substring can
// evaluate bounds or panic, so require source order for such calls.
func (plan *recordInit) accepts(fn *ir.Func, call *ir.CallExpr, args ir.Nodes) bool {
	if len(call.Init()) != 0 || len(args) != len(plan.slots) || call.GoDefer || call.IsDDD ||
		call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 {
		return false
	}
	ordered := slices.IsSorted(plan.slots)
	for _, arg := range args {
		if !constructorInput(fn, arg) || !ordered && arg.Op() == ir.OSLICESTR {
			return false
		}
	}
	return true
}

func (plan *recordInit) bind(call *ir.CallExpr, args ir.Nodes) *ir.CompLitExpr {
	value := ir.DeepCopy(call.Pos(), plan.lit).(*ir.CompLitExpr)
	for i, slot := range plan.slots {
		value.List[slot].(*ir.StructKeyExpr).Value = args[i]
	}
	return value
}

// Materialize each constructor in the caller's frame. A stored value
// needs a distinct local. A temporary lives through the consuming call.
func lowerBorrowedFactories(pkg *ir.Package) {
	var factories map[*ir.Func]*recordInit
	for _, fn := range pkg.Funcs {
		if plan := recordFactory(fn); plan != nil {
			if factories == nil {
				factories = make(map[*ir.Func]*recordInit)
			}
			factories[fn] = plan
			markTemplate(pkg, fn)
		}
	}
	if len(factories) == 0 {
		return
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if factories[fn] != nil {
			fn.Body = nil
			return true
		}
		expand := func(slot *ir.Node) {
			target := directTarget(*slot)
			plan := factories[target]
			if plan == nil {
				return
			}
			call := (*slot).(*ir.CallExpr)
			if call.Fun != target.Nname || !plan.accepts(fn, call, call.Args) {
				return
			}
			*slot = typecheck.Expr(ir.NewAddrExpr(call.Pos(), plan.bind(call, call.Args)))
		}
		ir.Visit(fn, func(n ir.Node) {
			switch n := n.(type) {
			case *ir.AssignStmt:
				if n.Def {
					expand(&n.Y)
				}
			case *ir.ConvExpr:
				// A stored interface keeps the literal at the original
				// evaluation point in its private receiver slot.
				if n.Op() == ir.OCONVIFACE {
					expand(&n.X)
				}
			case *ir.CallExpr:
				if n.Op() != ir.OCALLFUNC || n.GoDefer {
					return
				}
				for i := range n.Args {
					expand(&n.Args[i])
				}
			}
		})
		return false
	})
}

func constructorInput(fn *ir.Func, n ir.Node) bool {
	if scalar(n.Type()) && len(n.Init()) == 0 {
		x, ok := n.(*ir.Name)
		return n.Op() == ir.OLITERAL || ok && x.Curfn == fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) &&
			!x.IsClosureVar() && !x.Addrtaken() && !ir.Reassigned(x)
	}
	if view(n.Type()) {
		return nilBuffer(n) || bufferSource(fn, n) != nil
	}
	return textInput(fn, n)
}
