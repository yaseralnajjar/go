// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A full drain consumes every available slot. A tail consumes precisely
// the launches left over, including zero for an exact multiple.
func FuzzTaskBatch(f *testing.F) {
	initReleaseTestTypes()
	const width = ownershipabi.InlineWorkers
	for _, n := range []int64{-1, 0, 1, width, width + 1, 2*width - 1, 2 * width, 2*width + 1, math.MaxInt32, 1 << 31} {
		f.Add(n, n, int64(width), n%width)
		f.Add(n, n-1, int64(width), n%width)
		f.Add(n, n, int64(width+1), n%width)
		f.Add(n, n, int64(width), n%width+1)
	}
	pkg := types.NewPkg("task.batch.fuzz", "batchfuzz")
	done, i := pkg.Lookup("done"), pkg.Lookup("i")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	f.Fuzz(func(t *testing.T, plan, launch, full, tail int64) {
		c, outer, checks := testCycle(done, typ, plan, launch, width, tail)
		r := c.launches[0].(*ir.RangeStmt)
		r.Key = ir.NewNameAt(src.NoXPos, i, types.Types[types.TINT])
		site := workerSite{stmt: r.Body[0].(*ir.GoDeferStmt), index: r.Key, count: plan}
		b := taskBatch{done: c.done, limit: plan, full: ir.NewRangeStmt(src.NoXPos, nil, nil, ir.NewInt(src.NoXPos, full), c.wait.Body, false), tail: c.wait}
		want := launch == plan && plan > width && plan <= math.MaxInt32 && full == width && tail == plan%width
		if got := b.valid(r, c.wait, &site, &checks); got != want {
			t.Fatalf("plan=%d launch=%d full=%d tail=%d: got %t", plan, launch, full, tail, got)
		}
		checks.batches = map[*ir.RangeStmt]*taskBatch{r: &b}
		if got := (taskSchedule{c}).check(outer, &checks, &checker{}) != nil; got != want {
			t.Fatalf("cycle plan=%d launch=%d full=%d tail=%d: got %t", plan, launch, full, tail, got)
		}
	})
}

func TestTaskBatchAudit(t *testing.T) {
	initReleaseTestTypes()
	const width = ownershipabi.InlineWorkers
	pkg := types.NewPkg("task.batch.audit", "batchaudit")
	pos := src.NoXPos
	word := types.Types[types.TINT]
	void := types.NewSignature(nil, nil, nil)
	worker := ir.NewFunc(pos, pos, pkg.Lookup("worker"), void)
	spawn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawn"), void)
	field := types.NewField(pos, pkg.Lookup("arg"), types.NewArray(word, width))
	captures := ir.NewNameAt(pos, pkg.Lookup("args"), types.NewStruct([]*types.Field{field}))
	w := workerPlan{captures: captures}
	for _, change := range []string{"valid", "mask", "gate", "skip", "extra", "alternate", "before branch", "source", "overwrite", "subscript", "field", "spawn", "base", "entry", "missing store", "missing launch"} {
		t.Run(change, func(t *testing.T) {
			key := ir.NewNameAt(pos, pkg.Lookup("i"), word)
			slot := ir.NewNameAt(pos, pkg.Lookup("slot"), word)
			slot.SetAutoTemp(true)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, worker.Nname, ir.Nodes{ir.NewNilExpr(pos, types.NewChan(word, types.Cboth)), key})
			site := workerSite{stmt: ir.NewGoDeferStmt(pos, ir.OGO, call), index: key, base: 3, count: width, slots: []int{0}}
			mask := ir.NewBinaryExpr(pos, ir.OAND, key, ir.NewInt(pos, width-1))
			save := ir.NewAssignStmt(pos, slot, mask)
			sel := ir.NewSelectorExpr(pos, ir.ODOT, captures, field.Sym)
			sel.Selection = field
			sel.SetType(field.Type)
			dst := ir.NewIndexExpr(pos, sel, slot)
			dst.SetBounded(true)
			store := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{dst}, ir.Nodes{key})
			entry := ir.NewBinaryExpr(pos, ir.OADD, ir.NewInt(pos, 3), slot)
			start := ir.NewCallExpr(pos, ir.OCALLFUNC, spawn.Nname, ir.Nodes{ir.NewBool(pos, false), entry, ir.NewInt(pos, 1)})
			body := ir.NewBlockStmt(pos, ir.Nodes{save, store, start})
			full := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, width), nil, false)
			cond := ir.NewBinaryExpr(pos, ir.OEQ, slot, ir.NewInt(pos, width-1))
			gate := ir.NewIfStmt(pos, cond, ir.Nodes{full}, nil)
			loop := ir.NewRangeStmt(pos, key, nil, ir.NewInt(pos, width+1), ir.Nodes{body, gate}, true)
			b := taskBatch{loop: loop, gate: gate, slot: slot, full: full}
			switch change {
			case "mask":
				mask.Y = ir.NewInt(pos, width)
			case "gate":
				cond.X = key
			case "skip":
				cond.Y = ir.NewInt(pos, width)
			case "extra":
				gate.Body.Append(full)
			case "alternate":
				gate.Else = ir.Nodes{full}
			case "before branch":
				loop.Body = ir.Nodes{body, save, gate}
			case "source":
				mask.X = slot
			case "overwrite":
				body.List = ir.Nodes{save, store, save, start}
			case "subscript":
				dst.Index = key
			case "field":
				sel.Selection = nil
			case "spawn":
				start.Fun = worker.Nname
			case "base":
				entry.X = ir.NewInt(pos, 2)
			case "entry":
				entry.Y = key
			case "missing store":
				body.List = ir.Nodes{save, start}
			case "missing launch":
				body.List = body.List[:2]
			}
			if got := b.validSplit(&w, &site); got != (change == "valid") {
				t.Fatalf("accepted = %v", got)
			}
		})
	}
}
