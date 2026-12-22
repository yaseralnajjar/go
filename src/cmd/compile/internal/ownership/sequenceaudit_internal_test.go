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

// Count publications by executing the dispatch schedule, independently
// of the compiler's capacity calculation. Keep each producer's identity
// even when an edit leaves the total number of stores unchanged.
func FuzzSequenceLaunches(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.writers", "writers")
	sig := types.NewSignature(nil, nil, nil)
	for edit := range 12 {
		f.Add(byte(3), byte(1), byte(edit))
	}
	f.Add(byte(0), byte(0), byte(0))
	f.Fuzz(func(t *testing.T, a, b, edit byte) {
		var plan workerPlan
		seq := new(ir.OwnershipSequence)
		var count int64
		for i, n := range []byte{a, b} {
			fn := ir.NewFunc(pos, pos, pkg.Lookup([]string{"left", "right"}[i]), sig)
			launch := ir.NewGoDeferStmt(pos, ir.OGO, nil)
			trips := int64(n%8) + 1
			w := ir.OwnershipWriter{Func: fn, Launch: launch, Trips: trips}
			for range 1 + int(n>>4)%3 {
				w.Stores = append(w.Stores, ir.NewAssignStmt(pos, nil, nil))
			}
			seq.Writers = append(seq.Writers, w)
			plan.sites = append(plan.sites, workerSite{stmt: launch, target: fn.Nname, count: trips})
			for range trips {
				for range w.Stores {
					count++
				}
			}
		}
		x, y := &plan.sites[0], &plan.sites[1]
		edit %= 12
		switch edit {
		case 1:
			count++
		case 2:
			count--
		case 3:
			x.stmt, y.stmt = y.stmt, x.stmt
		case 4:
			x.target = y.target
		case 5:
			x.count++
		case 6:
			x.dynamic = new(ir.RangeStmt)
		case 7:
			x.batch = new(taskBatch)
		case 8:
			x.group = true
		case 9:
			plan.sites = plan.sites[1:]
		case 10:
			plan.sites = append(plan.sites, *x)
		case 11:
			seq.Writers[0] = seq.Writers[1]
		}
		typ := types.NewArray(types.Types[types.TUINT8], count)
		seq.Local = ir.NewNameAt(pos, pkg.Lookup("local"), typ)
		seq.Cell = ir.NewNameAt(pos, pkg.Lookup("cell"), typ)
		if plan.validSequenceLaunches([]*ir.OwnershipSequence{seq}) != (edit == 0) {
			t.Fatalf("wrong decision for %d, %d, edit %d", a, b, edit)
		}
	})
}

// Change one operand at a time after the source analysis. A surviving
// bounds annotation alone cannot authorize a store.
func TestSequenceStoreProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("ownership.writeraudit", "audit")
	types.LocalPkg = pkg
	word := types.Types[types.TINT]
	mutex := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, types.NewPkg("sync", "sync").Lookup("RWMutex")))
	mutex.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("state"), word)}))
	mu := ir.NewNameAt(pos, pkg.Lookup("mu"), mutex)
	mu.Class = ir.PEXTERN
	mu.SetTypecheck(1)
	seq := &ir.OwnershipSequence{
		Cell:  ir.NewNameAt(pos, pkg.Lookup("cell"), types.NewArray(word, 4)),
		Count: ir.NewNameAt(pos, pkg.Lookup("count"), word),
	}
	for _, edit := range []string{"none", "base", "index", "annotation", "gap", "advance", "step", "direction", "missing", "guard", "duplicate"} {
		t.Run(edit, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("write"), types.NewSignature(nil, nil, nil))
			at := ir.NewIndexExpr(pos, seq.Cell, seq.Count)
			at.SetType(word)
			at.SetBounded(true)
			store := ir.NewAssignStmt(pos, at, ir.NewInt(pos, 2))
			add := ir.NewAssignOpStmt(pos, ir.OADD, seq.Count, ir.NewInt(pos, 1))
			fn.Body = ir.Nodes{testMutexCall(mu, "Lock"), store, add, testMutexCall(mu, "Unlock")}
			stores := []*ir.AssignStmt{store}
			switch edit {
			case "base":
				at.X = ir.NewNameAt(pos, pkg.Lookup("other"), seq.Cell.Type())
			case "index":
				at.Index = ir.NewInt(pos, 0)
			case "annotation":
				at.SetBounded(false)
			case "gap":
				fn.Body[2], fn.Body[3] = fn.Body[3], fn.Body[2]
			case "advance":
				add.X = ir.NewNameAt(pos, pkg.Lookup("otherCount"), word)
			case "step":
				add.Y = ir.NewInt(pos, 2)
			case "direction":
				add.AsOp = ir.OSUB
			case "missing":
				fn.Body = fn.Body[:2]
			case "guard":
				fn.Body = fn.Body[1:]
			case "duplicate":
				stores = append(stores, store)
				fn.Body = ir.Nodes{fn.Body[0], store, add, store, add, fn.Body[3]}
			}
			a := mutexAudit{fixed: true}
			if a.sequenceWriter(fn, seq, stores) != (edit == "none") {
				t.Fatal("unexpected store proof")
			}
		})
	}
}
