// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"testing"
)

// The reference model follows each arm forward with a single bit saying
// whether the current head still names the saved node. Two iterations
// suffice: a stale read can use a change from the current or any prior
// iteration. The compiler instead walks predecessors from each read.
func FuzzChainBorrow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("chain.borrow", "chainborrow")
	ptr := types.NewPtr(types.Types[types.TINT])
	sig := types.NewSignature(nil, nil, nil)
	f.Add(byte(0), []byte{0, 1, 3, 4})
	f.Add(byte(1), []byte{0, 3})
	f.Add(byte(3), []byte{0, 3})
	f.Add(byte(7), []byte{1, 5, 4, 0})
	f.Fuzz(func(t *testing.T, flags byte, data []byte) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
		local := func(sym string) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(sym), ptr)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		head, p, q, dst := local("head"), local("p"), local("q"), local("dst")
		bind := func(x, y *ir.Name) *ir.AssignStmt {
			as := ir.NewAssignStmt(pos, x, y)
			as.Def = true
			x.Defn = as
			as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
			return as
		}
		loop, inside, stale := flags&1 != 0, flags&2 != 0, flags&4 != 0
		defs := ir.Nodes{bind(p, head)}
		if stale {
			defs.Append(ir.NewAssignStmt(pos, head, ir.NewNilExpr(pos, ptr)))
		}
		defs.Append(bind(q, p))
		var parts [3]ir.Nodes
		var reads []*ir.AssignStmt
		for _, b := range data[:min(32, len(data))] {
			i := int(b>>1) % 3
			if b&1 == 0 {
				read := ir.NewAssignStmt(pos, dst, q)
				parts[i].Append(read)
				reads = append(reads, read)
			} else {
				parts[i].Append(ir.NewAssignStmt(pos, head, ir.NewNilExpr(pos, ptr)))
			}
		}
		if len(reads) == 0 {
			return
		}
		body := ir.Nodes{ir.NewIfStmt(pos, ir.NewBool(pos, true), parts[0], parts[1])}
		body.Append(parts[2]...)
		if loop {
			if inside {
				body = append(defs, body...)
				defs = nil
			}
			body = ir.Nodes{ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, body, false)}
		}
		fn.Body = append(defs, body...)
		want := true
		for _, first := range parts[:2] {
			for _, second := range parts[:2] {
				changed := stale
				for i, arm := range []ir.Nodes{first, second} {
					if i != 0 && (!loop || inside) {
						break
					}
					for _, list := range []ir.Nodes{arm, parts[2]} {
						for _, stmt := range list {
							if stmt.(*ir.AssignStmt).X == head {
								changed = true
							} else if changed {
								want = false
							}
						}
					}
				}
			}
		}
		foldChainAliases(fn, map[*ir.Name]*chain{head: {head: head}})
		for _, read := range reads {
			if got := read.Y == head; got != want {
				t.Fatalf("folded %v, want %v for flags %d, events %v", got, want, flags, data)
			}
		}
	})
}
