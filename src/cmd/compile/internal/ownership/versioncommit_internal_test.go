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

// Compare the graph proof against all concrete paths after a successful
// exchange. The other operand can have either value on every evaluation.
// When it short-circuits before the exchange, no identity is published.
func TestVersionCommitFlow(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.commit", "commit")
	boolean := types.Types[types.TBOOL]
	target := ir.NewFunc(pos, pos, pkg.Lookup("exchange"), types.NewSignature(nil, nil, nil))
	for form := range 6 {
		for yes := range 4 {
			for no := range 4 {
				arg := ir.NewInt(pos, 1)
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{arg})
				call.SetType(boolean)
				gate := ir.NewNameAt(pos, pkg.Lookup("gate"), boolean)
				gate.Class = ir.PAUTO
				var test ir.Node = call
				switch form {
				case 1:
					test = ir.NewUnaryExpr(pos, ir.ONOT, call)
				case 2:
					test = ir.NewLogicalExpr(pos, ir.OANDAND, call, gate)
				case 3:
					test = ir.NewLogicalExpr(pos, ir.OOROR, call, gate)
				case 4:
					test = ir.NewLogicalExpr(pos, ir.OANDAND, gate, call)
				case 5:
					test = ir.NewLogicalExpr(pos, ir.OOROR, gate, call)
				}
				test.SetType(boolean)
				body := func(branch int) ir.Nodes {
					switch branch {
					case 0:
						return nil
					case 1:
						return ir.Nodes{ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}
					case 2:
						return ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}
					default:
						return ir.Nodes{ir.NewReturnStmt(pos, nil)}
					}
				}
				cond := ir.NewIfStmt(pos, test, body(yes), body(no))
				loop := ir.NewForStmt(pos, nil, nil, nil, ir.Nodes{cond}, false)
				op := &publicationOp{method: "CompareAndSwap", inputs: []versionInput{{}, {source: arg}}}
				p := publicationPlan{ops: map[*ir.CallExpr]*publicationOp{call: op}, ids: map[ir.Node]childIndex{arg: {}}}
				got := p.singleCommits(loop)
				once := true
				for _, other := range []bool{false, true} {
					if form == 4 && !other || form == 5 && other {
						continue
					}
					branch := yes
					if form == 1 || form == 2 && !other {
						branch = no
					}
					if branch < 2 {
						once = false
					}
				}
				if (len(got) == 1) != once || len(got) != 0 && got[0] != arg {
					t.Fatalf("form %d, true %d, false %d: got %d reservations, single commitment %v", form, yes, no, len(got), once)
				}
				// An independent alias can survive a failed exchange.
				op.inputs[1].slot = new(versionSlot)
				if len(p.singleCommits(loop)) != 0 {
					t.Fatal("reserved identity for an aliased replacement")
				}
			}
		}
	}
}
