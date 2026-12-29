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

func TestMapArgumentProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("map.proof", "proof")
	word := types.Types[types.TINT]
	table := types.NewMap(word, word)
	sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, table)}, nil)
	caller := ir.NewFunc(pos, pos, pkg.Lookup("caller"), sig)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
	for _, name := range []string{"local", "forward", "move", "retarget", "defer", "capture", "address", "slot", "layout", "missing", "global", "extra argument"} {
		t.Run(name, func(t *testing.T) {
			p := ir.NewNameAt(pos, pkg.Lookup("m"), table)
			p.Class, p.Curfn = ir.PAUTO, caller
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{p})
			proof := ir.OwnershipMapArg{Target: fn.Nname, Map: p}
			switch name {
			case "forward":
				p.Class = ir.PPARAM
			case "move":
				call.Args[0] = ir.NewNameAt(pos, pkg.Lookup("other"), table)
			case "retarget":
				call.Fun = caller.Nname
			case "defer":
				call.GoDefer = true
			case "capture":
				p.Curfn = fn
			case "address":
				p.SetAddrtaken(true)
			case "slot":
				proof.Index = -1
			case "layout":
				p.SetType(types.NewMap(types.Types[types.TSTRING], word))
			case "missing":
				call.Args = nil
			case "global":
				p.Class = ir.PEXTERN
			case "extra argument":
				proof.Index = 1
				call.Args = append(call.Args, p)
			}
			if got := ValidMapArgument(caller, call, proof); got != (name == "local" || name == "forward") {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}

// Compare propagation through forwarding calls with transitive closure.
// A node that writes directly or reaches a writer needs exclusive access.
// Self-calls and cycles with no writer must stay read-only.
func FuzzMapBorrowEffects(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{1, 2, 0}, byte(4))
	f.Add([]byte{3, 4, 1}, byte(0))
	f.Add([]byte{2, 4, 8, 16, 32, 64, 128, 1}, byte(128))
	f.Add([]byte{0, 0, 0}, byte(255))
	table := types.NewMap(types.Types[types.TINT], types.Types[types.TINT])
	pkg := types.NewPkg("map.effects", "effects")
	var params [8]*ir.Name
	for i := range params {
		p := ir.NewNameAt(src.NoXPos, pkg.Lookup(string(rune('a'+i))), table)
		p.Class = ir.PPARAM
		params[i] = p
	}
	f.Fuzz(func(t *testing.T, graph []byte, writers byte) {
		if len(graph) > len(params) {
			return
		}
		e := effects{callers: make(map[*ir.Name][]*ir.Name)}
		var reach [8][8]bool
		for i, mask := range graph {
			if writers&(1<<i) != 0 {
				e.pass(params[i], nil)
			}
			reach[i][i] = true
			for j := range graph {
				if mask&(1<<j) != 0 {
					reach[i][j] = true
					e.pass(params[i], params[j])
				}
			}
		}
		for k := range graph {
			for i := range graph {
				for j := range graph {
					if reach[i][k] && reach[k][j] {
						reach[i][j] = true
					}
				}
			}
		}
		writes := e.check()
		for i := range graph {
			want := false
			for j := range graph {
				if reach[i][j] && writers&(1<<j) != 0 {
					want = true
				}
			}
			if got := writes[params[i]]; got != want {
				t.Fatalf("graph %x, writers %08b: parameter %d write=%v, want %v", graph, writers, i, got, want)
			}
		}
	})
}
