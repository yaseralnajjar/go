// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A shared implementation can construct either an owned value or a
// replacement buffer. When constant arguments select one result,
// give that path the ordinary one-result calling convention. The
// resulting body still needs all the usual borrow and release proofs.
type resultPath struct {
	target *ir.Func
	index  int
	inputs string
}

type resultPaths struct {
	pkg       *ir.Package
	read      func(*ir.Package, *ir.Func) *ir.Func
	costs     map[*ir.Func]int
	used      map[*ir.Func]bool
	instances map[resultPath]*ir.Func
	private   map[*ir.Name]bool
	budget    int
}

func pathSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumResults() < 2 || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || fn.Wrapper() || fn.ABIWrapper() {
		return false
	}
	var buf, text bool
	for _, r := range sig.Results() {
		buf = buf || fixedSlice(r.Type)
		text = text || r.Type.IsString()
	}
	return buf && text && slices.ContainsFunc(sig.Params(), func(p *types.Field) bool { return p.Type.IsBoolean() })
}

// ResultPathTemplate requires a caller to select and verify a body.
// It has no callable tuple ABI.
func ResultPathTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && pathSignature(fn)
}

func selectResultPaths(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func, private map[*ir.Name]bool) {
	p := resultPaths{pkg: pkg, read: read, private: private, costs: make(map[*ir.Func]int), used: make(map[*ir.Func]bool), instances: make(map[resultPath]*ir.Func)}
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if concreteBody(fn) && pathSignature(fn) && fn.Pragma == 0 && !fn.Nname.Addrtaken() && tailFrame(fn) {
				p.costs[fn] = recordCost(fn)
				p.budget += 8 * p.costs[fn]
			}
		}
	})
	if p.budget == 0 && len(pkg.OwnershipTemplates) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if concreteDeclaration(fn) && p.costs[fn] == 0 {
			ir.WithFunc(fn, func() { rewriteStatements(fn, func(n ir.Node) ir.Nodes { return p.project(fn, n) }) })
		}
	}
	if base.Ctxt.Pkgpath != "main" && base.Flag.Cfg.OwnershipRoots != nil {
		pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
			if p.costs[fn] == 0 || !types.IsExported(fn.Sym().Name) {
				return false
			}
			markTemplate(pkg, fn)
			fn.Body = nil
			return true
		})
	}
	discardUnreferenced(pkg, func(fn *ir.Func) bool { return p.used[fn] && !types.IsExported(fn.Sym().Name) })
}

// Check the complete tuple including the compiler's result temporaries.
// Exactly one destination survives. No lvalue evaluation is discarded.
func (p *resultPaths) project(caller *ir.Func, n ir.Node) ir.Nodes {
	as, ok := n.(*ir.AssignListStmt)
	if !ok || len(as.Rhs) < 2 {
		return nil
	}
	call := resultInvocation(as.Rhs)
	if call == nil {
		return nil
	}
	target := directTarget(call)
	if target == nil || p.costs[target] == 0 && !ResultPathTemplate(p.pkg, target) || directRecordCall(call, target) == nil || len(call.Fun.Init()) != 0 || len(as.Rhs) != target.Type().NumResults() {
		return nil
	}
	init := resultCallInit(as.Rhs[0])
	if init == nil || !recordResultBindings(caller, as) || !verifiedAssignmentTemps(caller, target.Type(), init, as) {
		return nil
	}
	key := resultPath{target: target, index: -1, inputs: pathInputs(call)}
	if key.inputs == "" {
		return nil
	}
	for i, dst := range as.Lhs {
		if ir.IsBlank(dst) {
			continue
		}
		if key.index >= 0 || !types.IdenticalStrict(dst.Type(), target.Type().Result(i).Type) {
			return nil
		}
		key.index = i
	}
	if key.index < 0 {
		return nil
	}
	dst := as.Lhs[key.index].(*ir.Name)
	if !dst.Type().IsString() && !fixedSlice(dst.Type()) {
		return nil
	}
	fn, found := p.instances[key]
	if !found {
		if p.costs[target] > p.budget {
			return nil
		}
		fn = readFrame(p.pkg, target, p.read)
		if fn == nil {
			return nil
		}
		if p.costs[target] == 0 {
			p.costs[target] = recordCost(fn)
			p.budget += 8 * p.costs[target]
		}
		p.budget -= p.costs[target]
		if !key.selectBody(fn) {
			p.instances[key] = nil
			return nil
		}
		if ResultPathTemplate(p.pkg, target) {
			recordTemplateCalls(p.pkg, fn)
		}
	} else if fn == nil {
		return nil
	}
	args := make(ir.Nodes, 0, fn.Type().NumParams())
	for i, arg := range call.Args {
		if key.inputs[i] != 'n' {
			args.Append(arg)
		}
	}
	p.used[target] = true
	call.Fun, call.Args = fn.Nname, args
	call.SetType(dst.Type())
	// Growth replaces the caller's header. Read a separate body for
	// every such call, and keep all capacity observations in its frame.
	if !found && !as.Def && len(as.Init()) == 0 && len(args) > 0 && args[0] == dst && pathGrowth(fn) {
		p.private[dst] = true
		placeSliceUpdate(caller, fn, call, dst)
		return fn.Body
	}
	if !found {
		p.pkg.Funcs = append(p.pkg.Funcs, fn)
		p.instances[key] = fn
	}
	set := ir.NewAssignStmt(as.Pos(), dst, call)
	set.Def = as.Def
	if as.Def {
		dst.Defn = set
	}
	set.SetInit(as.Init())
	return ir.Nodes{typecheck.Stmt(set)}
}

func pathGrowth(fn *ir.Func) bool {
	if !sliceUpdateSignature(fn) || !frameParameters(fn) || !recordReturns(fn.Body) {
		return false
	}
	dst := fn.Type().Param(0).Nname.(*ir.Name)
	// Until the return commits, the caller must still own its old header.
	if ir.Reassigned(dst) {
		return false
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.ReturnStmt:
			result := singleReturn(n)
			app, ok := result.(*ir.CallExpr)
			return result != dst && (!ok || !eagerAppend(dst, app))
		case *ir.SwitchStmt, *ir.RangeStmt, *ir.SelectStmt:
			return ir.Any(n, func(x ir.Node) bool { return x.Op() == ir.ORETURN })
		}
		return false
	})
}

// Only literal, effect-free inputs can choose a path. Keep the order of
// every evaluated argument, even for parameters that become unused.
func pathInputs(call *ir.CallExpr) string {
	key := make([]byte, len(call.Args))
	constantPath := false
	for i, arg := range call.Args {
		if len(arg.Init()) != 0 {
			continue
		}
		switch {
		case ir.IsConst(arg, constant.Bool):
			key[i] = 'f'
			if ir.BoolVal(arg) {
				key[i] = 't'
			}
			constantPath = true
		case arg.Op() == ir.ONIL:
			key[i] = 'n'
		}
	}
	if !constantPath {
		return ""
	}
	return string(key)
}

func (k resultPath) chooseBranches(fn *ir.Func) bool {
	if !tailFrame(fn) || fn.Type().NumParams() != len(k.inputs) || fn.Type().NumResults() != k.target.Type().NumResults() {
		return false
	}
	known := make(map[ir.Node]bool)
	for i, f := range fn.Type().Params() {
		x, ok := f.Nname.(*ir.Name)
		if !ok || x == nil || x.Addrtaken() || x.IsClosureVar() {
			return false
		}
		if (k.inputs[i] == 't' || k.inputs[i] == 'f') && !ir.Reassigned(x) {
			known[x] = k.inputs[i] == 't'
		}
	}
	// Discard only a pure branch test. Keep the original lexical scope.
	var simplify func(*ir.Nodes)
	simplify = func(list *ir.Nodes) {
		for i, n := range *list {
			if branch, ok := n.(*ir.IfStmt); ok && len(branch.Init()) == 0 {
				cond := branch.Cond
				neg := cond.Op() == ir.ONOT && len(cond.Init()) == 0
				if neg {
					cond = cond.(*ir.UnaryExpr).X
				}
				if val, found := known[cond]; found {
					taken := branch.Body
					if val == neg {
						taken = branch.Else
					}
					simplify(&taken)
					if len(taken) > 0 && taken[len(taken)-1].Op() == ir.ORETURN {
						*list = append((*list)[:i], taken...)
						return
					}
					(*list)[i] = typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), taken))
					continue
				}
			}
			statementLists(n, simplify)
		}
	}
	simplify(&fn.Body)
	return true
}

func (k resultPath) selectBody(fn *ir.Func) bool {
	if !k.chooseBranches(fn) {
		return false
	}
	sig := fn.Type()
	selected := sig.Result(k.index)
	// Normalize named assignments and explicit returns. A discarded
	// expression must be an inert literal, never an allocation or call.
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			body := *list
			if len(body) < 2 {
				return
			}
			r, ok := body[len(body)-1].(*ir.ReturnStmt)
			as, assign := body[len(body)-2].(*ir.AssignStmt)
			if !ok || !assign || len(r.Init()) != 0 || len(r.Results) != 0 || len(as.Init()) != 0 || as.X != selected.Nname || as.Y == nil || as.Def {
				return
			}
			r.Results = ir.Nodes{as.Y}
			body[len(body)-2] = r
			*list = body[:len(body)-1]
		})
	})
	if anyWithHidden(fn, func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.Name:
			return v.Class == ir.PPARAMOUT && v.Curfn == fn
		case *ir.ReturnStmt:
			if len(v.Results) == sig.NumResults() {
				for j, operand := range v.Results {
					if j != k.index && (len(operand.Init()) != 0 || operand.Op() != ir.OLITERAL && operand.Op() != ir.ONIL) {
						return true
					}
				}
				v.Results = ir.Nodes{v.Results[k.index]}
			}
			if len(v.Init()) != 0 || len(v.Results) != 1 || !types.IdenticalStrict(v.Results[0].Type(), selected.Type) {
				return true
			}
		}
		return false
	}) {
		return false
	}
	replaceResultTypes(fn, sig.NumResults(), selected.Type)
	return k.trimInputs(fn, sig)
}

// Drop a nil input only when no reference to it remains. The declaration
// order must still match the signature before removing any parameter.
func (k resultPath) trimInputs(fn *ir.Func, sig *types.Type) bool {
	var params []*types.Field
	for i, f := range sig.Params() {
		if k.inputs[i] == 'n' {
			if i >= len(fn.Dcl) || fn.Dcl[i] != f.Nname || anyWithHidden(fn, func(n ir.Node) bool { return n == f.Nname }) {
				return false
			}
		} else {
			params = append(params, f)
		}
	}
	for i := sig.NumParams() - 1; i >= 0; i-- {
		if k.inputs[i] == 'n' {
			fn.Dcl = slices.Delete(fn.Dcl, i, i+1)
		}
	}
	fn.Nname.SetType(types.NewSignature(nil, params, fn.Type().Results()))
	return true
}
