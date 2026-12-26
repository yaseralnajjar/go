// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"sync"
	"testing"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"cmd/internal/src"
	"cmd/internal/sys"
)

var initReleaseTestTypes = sync.OnceFunc(func() {
	types.PtrSize, types.RegSize, types.MaxWidth = 8, 8, 1<<50
	base.Ctxt = &obj.Link{Arch: &obj.LinkArch{Arch: &sys.Arch{Alignment: 1}}}
	typecheck.InitUniverse()
	ir.Pkgs.Runtime = types.NewPkg("runtime", "runtime")
})

func TestReleaseVerification(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	ptr := types.NewPtr(word)
	pkg := types.NewPkg("release.test", "release")
	function := func(name string, pkg *types.Pkg, params, results []*types.Field) *ir.Func {
		return ir.NewFunc(pos, pos, pkg.Lookup(name), types.NewSignature(nil, params, results))
	}
	field := func(typ *types.Type) *types.Field { return types.NewField(pos, nil, typ) }
	fn := function("check", pkg, nil, nil)
	fresh := function("fresh", pkg, nil, []*types.Field{field(ptr)})
	acquire := ir.NewCallExpr(pos, ir.OCALLFUNC, fresh.Nname, nil)
	acquire.SetType(ptr)
	p := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
	p.Class, p.Curfn = ir.PAUTO, fn
	birth := ir.NewAssignStmt(pos, p, acquire)
	p.Defn = birth
	birth.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, p)})
	free := function("ownershipFree", ir.Pkgs.Runtime, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil)
	drop := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{p, ir.NewUintptr(pos, 8)})
	ret := ir.NewReturnStmt(pos, nil)
	load := ir.NewStarExpr(pos, p)
	load.SetType(word)
	load.SetTypecheck(1)
	read := ir.NewAssignStmt(pos, ir.NewNameAt(pos, pkg.Lookup("v"), word), load)
	branch := func(yes, no ir.Nodes) *ir.IfStmt { return ir.NewIfStmt(pos, ir.NewBool(pos, true), yes, no) }
	block := func(list ...ir.Node) ir.Node { return ir.NewBlockStmt(pos, list) }

	for _, tc := range []struct {
		name            string
		source, lowered ir.Nodes
		exits           int
	}{
		{"unwind status", ir.Nodes{birth, ret}, ir.Nodes{birth, drop, ir.NewReturnStmt(pos, ir.Nodes{ir.NewBool(pos, true)})}, 1},
		{"straight return", ir.Nodes{birth, read, ret}, ir.Nodes{birth, read, block(drop, ret)}, 1},
		{"return before birth", ir.Nodes{branch(ir.Nodes{ret}, nil), birth, ret}, ir.Nodes{branch(ir.Nodes{ret}, nil), birth, block(drop, ret)}, 1},
		{"void fallthrough", ir.Nodes{birth, branch(ir.Nodes{ret}, nil)}, ir.Nodes{birth, branch(ir.Nodes{block(drop, ret)}, nil), drop}, 2},
		{"nested returns and dead tail", ir.Nodes{birth, branch(ir.Nodes{branch(ir.Nodes{ret}, nil), ret}, ir.Nodes{ret})},
			ir.Nodes{birth, branch(ir.Nodes{branch(ir.Nodes{block(drop, ret)}, nil), block(drop, ret)}, ir.Nodes{block(drop, ret)}), drop}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.source
			plan := planRelease(fn)
			if plan == nil {
				t.Fatal("source owner did not enter verification")
			}
			a := releaseAudit{releasePlan: plan, lowered: true}
			a.body(tc.lowered)
			if a.problem != "" || a.exits != tc.exits {
				t.Errorf("verified %d exits, want %d: %s", a.exits, tc.exits, a.problem)
			}
		})
	}
	t.Run("scalar if initializer and evaluated result", func(t *testing.T) {
		check := function("value", pkg, nil, []*types.Field{field(word)})
		p.Curfn = check
		t.Cleanup(func() { p.Curfn = fn })
		tmp := ir.NewNameAt(pos, pkg.Lookup("tmp"), word)
		tmp.SetAutoTemp(true)
		tmp.Class = ir.PAUTO
		save := ir.NewAssignStmt(pos, tmp, load)
		sourceReturn := ir.NewReturnStmt(pos, ir.Nodes{load})
		loweredReturn := ir.NewReturnStmt(pos, ir.Nodes{tmp})
		sourceIf := branch(ir.Nodes{sourceReturn}, ir.Nodes{sourceReturn})
		sourceIf.SetInit(ir.Nodes{read})
		check.Body = ir.Nodes{birth, sourceIf}
		plan := planRelease(check)
		if plan == nil {
			t.Fatal("source owner did not enter verification")
		}
		arm := block(save, drop, loweredReturn)
		loweredIf := block(read, branch(ir.Nodes{arm}, ir.Nodes{arm}))
		for _, deadTail := range []ir.Nodes{nil, {drop}, {read, drop, drop}} {
			a := releaseAudit{releasePlan: plan, lowered: true}
			a.body(append(ir.Nodes{birth, loweredIf}, deadTail...))
			if a.problem != "" || a.exits != 2 {
				t.Errorf("verified %d exits: %s", a.exits, a.problem)
			}
		}
	})
	fn.Body = ir.Nodes{birth, read, ret}
	plan := planRelease(fn)
	if plan == nil {
		t.Fatal("missing source owner")
	}
	t.Run("fault before store", func(t *testing.T) {
		check := function("checked", pkg, nil, []*types.Field{field(word), field(types.Types[types.TBOOL])})
		p.Curfn = check
		t.Cleanup(func() { p.Curfn = fn })
		fail := func(value ir.Node, flag bool) *ir.ReturnStmt {
			return ir.NewReturnStmt(pos, ir.Nodes{value, ir.NewBool(pos, flag)})
		}
		zero := ir.NewZero(pos, word)
		exit := fail(zero, true)
		for _, tc := range []struct {
			name    string
			body    ir.Nodes
			problem string
		}{
			{"checked", ir.Nodes{drop, exit}, ""},
			{"missing", ir.Nodes{exit}, "missing release"},
			{"duplicate", ir.Nodes{drop, drop, exit}, "duplicate release"},
			{"post-release load", ir.Nodes{drop, fail(load, true)}, "return value evaluated after release"},
			{"nonzero", ir.Nodes{drop, fail(ir.NewInt(pos, 1), true)}, "return value evaluated after release"},
			{"wrong type", ir.Nodes{drop, fail(ir.NewBool(pos, false), true)}, "return value evaluated after release"},
			{"false status", ir.Nodes{drop, fail(zero, false)}, "return value evaluated after release"},
			{"falls through", ir.Nodes{drop}, "unsupported statement initializer"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				guard := branch(tc.body, nil)
				stmt := ir.NewAssignStmt(pos, read.X, load)
				stmt.SetInit(ir.Nodes{guard})
				a := releaseAudit{releasePlan: plan, lowered: true, signals: unwindPlan{check: guard}}
				a.body(ir.Nodes{birth, stmt, drop, exit})
				if a.problem != tc.problem || a.problem == "" && a.exits != 2 {
					t.Errorf("verified %d exits: %q, want %q", a.exits, a.problem, tc.problem)
				}
			})
		}
	})
	t.Run("scheduler guard", func(t *testing.T) {
		flag := types.Types[types.TBOOL]
		deadline := types.Types[types.TUINT64]
		sleep := function("ownershipSleep", ir.Pkgs.Runtime, []*types.Field{field(word), field(deadline)}, []*types.Field{field(flag)})
		other := function("other", ir.Pkgs.Runtime, []*types.Field{field(word)}, []*types.Field{field(flag)})
		for _, tc := range []struct{ name, problem string }{
			{"checked", ""},
			{"unrecorded", "unexpected call"},
			{"other caller", "unexpected call"},
			{"other runtime call", "unexpected call"},
			{"missing release", "missing release"},
			{"early argument", "read without a live owner"},
			{"duplicate release", "duplicate release"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, sleep.Nname, ir.Nodes{load, ir.NewZero(pos, deadline)})
				call.SetType(flag)
				guard := ir.NewIfStmt(pos, call, ir.Nodes{drop, ret}, nil)
				edge := cancelEdge{fn, call, sleep, guard.Body}
				body := ir.Nodes{birth, guard, drop}
				switch tc.name {
				case "other caller":
					edge.caller = fresh
				case "other runtime call":
					call.Fun, edge.target = other.Nname, other
				case "missing release":
					guard.Body = ir.Nodes{ret}
				case "early argument":
					body[0], body[1] = guard, birth
					guard.Body = ir.Nodes{ret}
				case "duplicate release":
					guard.Body = ir.Nodes{drop, drop, ret}
				}
				a := releaseAudit{releasePlan: plan, lowered: true}
				if tc.name != "unrecorded" {
					a.cancellation = cancellationProof{guard: edge}
				}
				a.body(body)
				if a.problem != tc.problem || tc.problem == "" && a.exits != 2 {
					t.Errorf("verified %d exits, got %q, want %q", a.exits, a.problem, tc.problem)
				}
			})
		}
	})
	t.Run("word output", func(t *testing.T) {
		write := ir.NewCallExpr(pos, ir.OPRINTLN, nil, ir.Nodes{ir.NewString(pos, "value"), load})
		bad := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{p})
		hidden := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{load})
		hidden.KeepAlive = []*ir.Name{p}
		fn.Body = ir.Nodes{birth, write, ret}
		plan := planRelease(fn)
		if plan == nil {
			t.Fatal("output excluded from source proof")
		}
		for _, tc := range []struct {
			name    string
			body    ir.Nodes
			problem string
		}{
			{"live", ir.Nodes{birth, write, drop, ret}, ""},
			{"before", ir.Nodes{write, birth, drop, ret}, "read without a live owner"},
			{"after", ir.Nodes{birth, drop, write, ret}, "release before exit"},
			{"pointer", ir.Nodes{birth, bad, drop, ret}, "unexpected print operand"},
			{"hidden", ir.Nodes{birth, hidden, drop, ret}, "unexpected print metadata"},
		} {
			a := releaseAudit{releasePlan: plan, lowered: true}
			a.body(tc.body)
			if a.problem != tc.problem {
				t.Errorf("%s: got %q, want %q", tc.name, a.problem, tc.problem)
			}
		}
	})
	t.Run("staged tuple", func(t *testing.T) {
		x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
		y := ir.NewNameAt(pos, pkg.Lookup("y"), word)
		for _, tmp := range []*ir.Name{x, y} {
			tmp.SetAutoTemp(true)
			tmp.Class = ir.PAUTO
		}
		save := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{load, load})
		for _, results := range []ir.Nodes{{x, y}, {y, x}, {x, x}, {x}} {
			a := releaseAudit{releasePlan: plan, lowered: true}
			a.body(ir.Nodes{birth, save, drop, ir.NewReturnStmt(pos, results)})
			valid := len(results) == 2 && results[0] == x && results[1] == y
			if valid && a.problem != "" || !valid && a.problem != "return does not match staged values" {
				t.Fatalf("results %v: %s", results, a.problem)
			}
		}
	})
	badSize := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{p, ir.NewUintptr(pos, 7)})
	dynamicSize := ir.NewNameAt(pos, pkg.Lookup("size"), types.Types[types.TUINTPTR])
	dynamicFree := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{p, dynamicSize})
	q := ir.NewNameAt(pos, pkg.Lookup("q"), ptr)
	wrongArg := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{q, ir.NewUintptr(pos, 8)})
	wrongType := function("ownershipFree", ir.Pkgs.Runtime, []*types.Field{field(types.NewPtr(types.Types[types.TBOOL])), field(types.Types[types.TUINTPTR])}, nil)
	wrongSig := ir.NewCallExpr(pos, ir.OCALLFUNC, wrongType.Nname, drop.Args)
	for _, tc := range []struct {
		name    string
		body    ir.Nodes
		problem string
	}{
		{"missing", ir.Nodes{birth, ret}, "missing release"},
		{"missing fallthrough", ir.Nodes{birth, branch(ir.Nodes{block(drop, ret)}, nil)}, "missing release"},
		{"crossed", ir.Nodes{birth, branch(ir.Nodes{ret}, nil), drop, drop, ret}, "missing release"},
		{"duplicate", ir.Nodes{birth, drop, drop, ret}, "duplicate release"},
		{"early", ir.Nodes{birth, drop, read, ret}, "release before exit"},
		{"before birth", ir.Nodes{branch(ir.Nodes{drop, ret}, nil), birth, drop}, "release without a live owner"},
		{"guarded", ir.Nodes{birth, branch(ir.Nodes{drop}, nil), ret}, "release before exit"},
		{"size", ir.Nodes{birth, badSize, ret}, "invalid release call"},
		{"dynamic size", ir.Nodes{birth, dynamicFree, ret}, "invalid release call"},
		{"argument", ir.Nodes{birth, wrongArg, ret}, "invalid release call"},
		{"signature", ir.Nodes{birth, wrongSig, ret}, "invalid release call"},
		{"removed birth", ir.Nodes{ret}, "missing or repeated top-level acquisition"},
		{"duplicate birth", ir.Nodes{birth, birth, drop, ret}, "missing or repeated top-level acquisition"},
		{"stranded birth", ir.Nodes{ret, birth, drop}, "no reachable exit after acquisition"},
		{"delayed read", ir.Nodes{birth, drop, ir.NewReturnStmt(pos, ir.Nodes{load})}, "return value evaluated after release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := releaseAudit{releasePlan: plan, lowered: true}
			a.body(tc.body)
			if a.problem != tc.problem {
				t.Errorf("got %q, want %q", a.problem, tc.problem)
			}
		})
	}
	birth.Y = ir.NewCallExpr(pos, ir.OCALLFUNC, fresh.Nname, nil)
	a := releaseAudit{releasePlan: plan, lowered: true}
	a.body(ir.Nodes{birth, drop, ret})
	if a.problem != "changed acquisition" {
		t.Errorf("replaced factory: %q", a.problem)
	}
	birth.Y = acquire
	addr := ir.NewAddrExpr(pos, load)
	addr.SetType(ptr)
	use := function("use", pkg, []*types.Field{field(ptr)}, []*types.Field{field(word)})
	callUse := func(arg ir.Node) ir.Node {
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, use.Nname, ir.Nodes{arg})
		call.SetType(word)
		return ir.NewAssignStmt(pos, read.X, call)
	}
	compare := ir.NewBinaryExpr(pos, ir.OEQ, p, ir.NewNilExpr(pos, ptr))
	compare.SetType(types.Types[types.TBOOL])
	scoped := branch(ir.Nodes{read}, nil)
	scoped.SetInit(ir.Nodes{birth})
	for _, tc := range []struct {
		name string
		body ir.Nodes
	}{
		{"move", ir.Nodes{birth, ir.NewAssignStmt(pos, q, p), ret}},
		{"borrow", ir.Nodes{birth, callUse(p), ret}},
		{"borrow projection", ir.Nodes{birth, callUse(addr), ret}},
		{"nil comparison", ir.Nodes{birth, ir.NewIfStmt(pos, compare, ir.Nodes{ret}, nil)}},
		{"if init owner", ir.Nodes{scoped, ret}},
		{"dead birth", ir.Nodes{ret, birth}},
		{"loop", ir.Nodes{birth, ir.NewForStmt(pos, nil, nil, nil, nil, false)}},
	} {
		fn.Body = tc.body
		if planRelease(fn) != nil {
			t.Errorf("%s unexpectedly enrolled", tc.name)
		}
	}
}
