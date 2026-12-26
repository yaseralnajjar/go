// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Vary the number of launches independently of other references. A
// hidden target use or a second use of a wrapper must prevent changing
// the callee signature, even when the other launches are all eligible.
func FuzzWorkerForward(f *testing.F) {
	initReleaseTestTypes()
	for i := range 5 {
		f.Add(uint8(i), uint8(i), uint8(i))
	}
	old := types.LocalPkg
	pkg := types.NewPkg("worker.forward", "main")
	types.LocalPkg = pkg
	f.Cleanup(func() { types.LocalPkg = old })
	pos := src.NoXPos
	ch := types.NewChan(types.Types[types.TINT], types.Cboth)
	function := func(name string, n int) *ir.Func {
		var params []*types.Field
		var decls []*ir.Name
		for i := range n {
			x := ir.NewNameAt(pos, pkg.LookupNum("ch", i), ch)
			p := types.NewField(pos, x.Sym(), ch)
			p.Nname = x
			params = append(params, p)
			decls = append(decls, x)
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup(name), types.NewSignature(nil, params, nil))
		fn.Dcl = decls
		for _, x := range decls {
			x.Class, x.Curfn = ir.PPARAM, fn
		}
		return fn
	}
	f.Fuzz(func(t *testing.T, count, which, extra uint8) {
		main, target := function("main", 0), function("produce", 1)
		target.Body = ir.Nodes{ir.NewSendStmt(pos, target.Dcl[0], ir.NewInt(pos, 1))}
		unit := ir.NewPackage(true)
		unit.Funcs = []*ir.Func{main, target}
		tasks := taskChecks{completion: make(map[*ir.Func]*ir.Name)}
		var sites []workerForwarder
		for i := 0; i <= int(count%5); i++ {
			fn := function(pkg.LookupNum("wrapper", i).Name, 2)
			fn.Body = ir.Nodes{ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{fn.Dcl[0]})}
			tasks.completion[fn] = fn.Dcl[1]
			unit.Funcs = append(unit.Funcs, fn)
			out := ir.NewNameAt(pos, pkg.LookupNum("out", i), ch)
			done := ir.NewNameAt(pos, pkg.LookupNum("done", i), types.NewChan(ch.Elem(), types.Cboth))
			out.Class, out.Curfn = ir.PAUTO, main
			done.Class, done.Curfn = ir.PAUTO, main
			launch := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{out, done})
			main.Body = append(main.Body, ir.NewGoDeferStmt(pos, ir.OGO, launch))
			site, ok := tasks.planForwarder(launch, fn)
			if !ok {
				t.Fatal("rejected direct call")
			}
			sites = append(sites, site)
		}
		site := sites[int(which)%len(sites)]
		switch extra % 5 {
		case 1:
			main.Body = append(main.Body, ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, nil))
		case 2:
			site.launch.RType = target.Nname
		case 3:
			site.launch.RType = site.wrapper.Nname
		case 4:
			x := ir.NewNameAt(pos, pkg.Lookup("global"), target.Type())
			x.Defn = ir.NewAssignStmt(pos, x, target.Nname)
			unit.Externs = []*ir.Name{x}
		}
		tasks.forwardWorkers(unit, sites)
		want := extra%5 == 0
		if (target.Type().NumParams() == 2) != want || (tasks.completion[target] != nil) != want {
			t.Fatal("wrong completion signature")
		}
		for _, s := range sites {
			if (s.launch.Fun == target.Nname) != want || s.launch.Args[1] != s.done {
				t.Fatal("wrong launch or completion channel")
			}
		}
	})
}
