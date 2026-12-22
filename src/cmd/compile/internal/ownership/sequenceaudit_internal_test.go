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
	for edit := range 15 {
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
			w.PerCall = int64(len(w.Stores))
			seq.Writers = append(seq.Writers, w)
			plan.sites = append(plan.sites, workerSite{stmt: launch, target: fn.Nname, count: trips})
			for range trips {
				for range w.Stores {
					count++
				}
			}
		}
		x, y := &plan.sites[0], &plan.sites[1]
		edit %= 15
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
		case 12:
			seq.Writers[0].PerCall++
		case 13:
			seq.Writers[0].PerCall = 0
		case 14:
			seq.Writers[1].PerCall = -1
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
	// Independently enumerate a nested branch. The total site count is
	// deliberately unrelated to the expected number of stores per path.
	for left := range 3 {
		for middle := range 3 {
			for right := range 3 {
				for claimed := range 4 {
					fn := ir.NewFunc(pos, pos, pkg.Lookup("branch"), types.NewSignature(nil, nil, nil))
					w := ir.OwnershipWriter{Func: fn, PerCall: int64(claimed)}
					arm := func(n int) ir.Nodes {
						var body ir.Nodes
						for range n {
							at := ir.NewIndexExpr(pos, seq.Cell, seq.Count)
							at.SetType(word)
							at.SetBounded(true)
							store := ir.NewAssignStmt(pos, at, ir.NewInt(pos, 2))
							w.Stores = append(w.Stores, store)
							body.Append(store, ir.NewAssignOpStmt(pos, ir.OADD, seq.Count, ir.NewInt(pos, 1)))
						}
						return body
					}
					x, y, z := arm(left), arm(middle), arm(right)
					inner := ir.NewIfStmt(pos, ir.NewBool(pos, true), y, z)
					outer := ir.NewIfStmt(pos, ir.NewBool(pos, true), x, ir.Nodes{inner})
					fn.Body = ir.Nodes{testMutexCall(mu, "Lock"), outer, testMutexCall(mu, "Unlock")}
					for _, snapshot := range []*ir.AssignStmt{nil, ir.NewAssignStmt(pos, nil, nil)} {
						seq.Snapshot = snapshot
						a := mutexAudit{fixed: true}
						want := claimed > 0 && max(left, middle, right) == claimed &&
							(snapshot != nil || min(left, middle, right) == claimed)
						if a.sequenceWriter(fn, seq, w) != want {
							t.Fatalf("path counts %d, %d, %d with claim %d (snapshot %t): want %v", left, middle, right, claimed, snapshot != nil, want)
						}
					}
				}
			}
		}
	}
	seq.Snapshot = nil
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
			if a.sequenceWriter(fn, seq, ir.OwnershipWriter{Stores: stores, PerCall: int64(len(stores))}) != (edit == "none") {
				t.Fatal("unexpected store proof")
			}
		})
	}
}

// Enumerate the invocations instead of computing a product. The
// independent verifier must reject an ambiguous path even if its
// trip count happens to agree with the original launch.
func FuzzWriterOrigins(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.tree", "tree")
	sig := types.NewSignature(nil, nil, nil)
	for edit := range 12 {
		f.Add(byte(1), byte(2), byte(3), byte(edit))
	}
	f.Fuzz(func(t *testing.T, a, b, c, edit byte) {
		root := ir.NewFunc(pos, pos, pkg.Lookup("root"), sig)
		parent := ir.NewFunc(pos, pos, pkg.Lookup("parent"), sig)
		writer := ir.NewFunc(pos, pos, pkg.Lookup("writer"), sig)
		launch := ir.NewGoDeferStmt(pos, ir.OGO, nil)
		x, y, z := int64(a%4+1), int64(b%4+1), int64(c%4+1)
		plan := workerPlan{
			sites:    []workerSite{{stmt: launch, target: root.Nname, count: x}},
			children: make(map[*ir.Func]childLaunch),
		}
		first := childLaunch{signal: true, count: y * (1 + z), sites: []childSite{{target: parent.Nname}}, indices: []childIndex{{repeat: y}}}
		second := childLaunch{signal: true, count: z, sites: []childSite{{target: writer.Nname}}, indices: []childIndex{{repeat: z}}}
		var trips int64
		for range x {
			for range y {
				for range z {
					trips++
				}
			}
		}
		edit %= 12
		switch edit {
		case 1:
			first.signal = false
		case 2:
			second.signal = false
		case 3:
			first.indices[0].repeat++
		case 4:
			second.indices[0].repeat = 0
		case 5:
			second.indices[0].repeat = maxTasks + 1
		case 6:
			first.count = second.count
		case 7:
			plan.sites = append(plan.sites, workerSite{stmt: launch, target: parent.Nname, count: x * y})
		case 8:
			first.sites = append(first.sites, first.sites[0])
			first.indices = append(first.indices, first.indices[0])
		case 9:
			plan.sites[0].dynamic = new(ir.RangeStmt)
		case 10:
			plan.sites[0].group = true
		case 11:
			plan.sites[0].batch = new(taskBatch)
		}
		plan.children[root] = first
		plan.children[parent] = second
		got := plan.writerOrigins()[writer]
		if (got == (workerOrigin{launch, trips})) != (edit == 0) {
			t.Fatalf("incorrect origin for %d, %d, %d, mutation %d", x, y, z, edit)
		}
	})
}

func TestSequenceSnapshot(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.snapshot", "snapshot")
	word := types.Types[types.TINT]
	for _, edit := range []string{"none", "early", "changed cell", "other counter", "duplicate", "hidden", "overwrite", "alias", "before", "gap"} {
		t.Run(edit, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("main"), types.NewSignature(nil, nil, nil))
			size := ir.NewNameAt(pos, pkg.Lookup("length"), word)
			size.Class = ir.PAUTO
			size.Curfn = fn
			count := ir.NewNameAt(pos, pkg.Lookup("counter"), word)
			seq := &ir.OwnershipSequence{
				Cell:     ir.NewNameAt(pos, pkg.Lookup("cell"), types.NewArray(word, 3)),
				Local:    ir.NewNameAt(pos, pkg.Lookup("data"), types.NewArray(word, 3)),
				Count:    count,
				Snapshot: ir.NewAssignStmt(pos, size, count),
			}
			read := seq.Snapshot
			read.Def = true
			read.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, size))
			size.Defn = read
			acquire := ir.NewAssignStmt(pos, seq.Local, seq.Cell)
			share := &ir.OwnershipShare{Local: seq.Local, Cell: seq.Cell, Acquire: acquire}
			use := ir.NewAssignStmt(pos, ir.NewNameAt(pos, pkg.Lookup("x"), word), size)
			fn.Body = ir.Nodes{acquire, read, use}
			switch edit {
			case "early":
				fn.Body = ir.Nodes{read, acquire, use}
			case "changed cell":
				share.Cell = seq.Local
			case "other counter":
				read.Y = ir.NewNameAt(pos, pkg.Lookup("other"), word)
			case "duplicate":
				fn.Body.Append(read)
			case "hidden":
				read.PtrInit().Append(use)
			case "overwrite":
				fn.Body.Append(ir.NewAssignStmt(pos, size, ir.NewInt(pos, 0)))
			case "alias":
				size.SetAddrtaken(true)
			case "before":
				fn.Body = ir.Nodes{use, acquire, read}
			case "gap":
				fn.Body = ir.Nodes{acquire, ir.NewBlockStmt(pos, nil), read, use}
			}
			if seqSnapshot(fn, seq, []*ir.OwnershipShare{share}) != (edit == "none") {
				t.Fatalf("unexpected snapshot verdict for %s", edit)
			}
		})
	}
}
