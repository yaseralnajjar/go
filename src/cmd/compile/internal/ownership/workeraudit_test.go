// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"internal/abi/ownershipabi"
	"testing"
)

func TestWorkerAdapterAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("worker.audit", "audit")
	word := types.Types[types.TINT]
	void := types.NewSignature(nil, nil, nil)
	channel := types.NewChan(word, types.Cboth)
	params := []*types.Field{types.NewField(pos, nil, channel), types.NewField(pos, nil, word)}
	target := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, params, nil))
	record := types.NewField(pos, pkg.Lookup("values"), types.NewArray(word, 4))
	captures := ir.NewNameAt(pos, pkg.Lookup("args"), types.NewStruct([]*types.Field{record}))
	captures.Class = ir.PEXTERN
	runtimeCall := func(name string, args ...ir.Node) *ir.CallExpr {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), void)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, args)
	}
	for _, change := range []string{"valid", "value first", "misordered", "extra handle", "signed", "limit", "inclusive", "base", "subscript", "size", "no guard", "wrong id", "channel", "count", "field", "missing return", "extra call", "missing trap", "child", "snapshot", "snapshot wrong slot", "snapshot hidden", "snapshot missing", "snapshot conflict", "child index", "child target", "child duplicated", "child parent id", "child depth", "child tag", "child conflict", "child shared", "child omitted", "group", "group wrong target", "group omitted", "group offset", "group parent", "group descendant", "group count"} {
		t.Run(change, func(t *testing.T) {
			adapter := ir.NewFunc(pos, pos, pkg.Lookup("adapter"), void)
			local := func(name string) *ir.Name {
				x := ir.NewNameAt(pos, pkg.Lookup(name), word)
				x.Class, x.Curfn = ir.PAUTO, adapter
				x.SetAutoTemp(true)
				return x
			}
			id := local("id")
			plan := workerPlan{captures: captures, sites: []workerSite{{slots: []int{257}, index: local("i"), count: 4, base: 1, stride: 1, target: target.Nname}}}
			offset := func(k int64) *ir.BinaryExpr {
				r := ir.NewBinaryExpr(pos, ir.OSUB, id, ir.NewInt(pos, k))
				r.SetType(word)
				return r
			}
			unsigned := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUINT], offset(1))
			test := ir.NewBinaryExpr(pos, ir.OLT, unsigned, ir.NewInt(pos, 4))
			handle := runtimeCall("ownershipSharedChan", ir.NewUintptr(pos, 257), ir.NewUintptr(pos, 0), ir.NewUintptr(pos, 0), ir.NewUintptr(pos, 0))
			ch := ir.NewConvExpr(pos, ir.OCONVNOP, channel, handle)
			field := ir.NewSelectorExpr(pos, ir.ODOT, captures, record.Sym)
			field.SetType(record.Type)
			field.Selection = record
			value := ir.NewIndexExpr(pos, field, offset(1))
			value.SetBounded(true)
			value.SetType(word)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{ch, value})
			arm := ir.NewIfStmt(pos, test, ir.Nodes{call, ir.NewReturnStmt(pos, nil)}, nil)
			load := ir.NewAssignStmt(pos, id, runtimeCall("ownershipWorkerID"))
			adapter.Body = ir.Nodes{load, arm, runtimeCall("ownershipFatal")}
			switch change {
			case "value first", "misordered", "extra handle":
				first := ir.NewFunc(pos, pos, pkg.Lookup("valueFirst"), types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, word), types.NewField(pos, nil, channel)}, nil))
				plan.sites[0].target = first.Nname
				call.Fun = first.Nname
				if change != "misordered" {
					call.Args = ir.Nodes{value, ch}
				}
				if change == "extra handle" {
					plan.sites[0].slots = append(plan.sites[0].slots, 258)
				}
			case "child", "snapshot", "snapshot wrong slot", "snapshot hidden", "snapshot missing", "snapshot conflict", "child index", "child target", "child duplicated", "child parent id", "child depth", "child tag", "child conflict", "child shared", "child omitted", "group", "group wrong target", "group omitted", "group offset", "group parent", "group descendant", "group count":
				const base = 1 + ownershipabi.ChildOffset
				child := ir.NewFunc(pos, pos, pkg.Lookup("child"), target.Type())
				plan.children = map[*ir.Func]childLaunch{target: {sites: []childSite{{target: child.Nname, tag: 1}}, count: 1}}
				index := ir.NewIndexExpr(pos, field, offset(base))
				index.SetBounded(true)
				index.SetType(word)
				op := ir.NewCallExpr(pos, ir.OCALLFUNC, child.Nname, ir.Nodes{ch, index})
				key := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUINT], offset(base))
				check := ir.NewBinaryExpr(pos, ir.OLT, key, ir.NewInt(pos, 4))
				branch := ir.NewIfStmt(pos, check, ir.Nodes{op, ir.NewReturnStmt(pos, nil)}, nil)
				if change != "child omitted" {
					adapter.Body = ir.Nodes{load, arm, branch, runtimeCall("ownershipFatal")}
				}
				switch change {
				case "snapshot", "snapshot wrong slot", "snapshot hidden", "snapshot missing", "snapshot conflict":
					plan.children[target].sites[0].snapshot = true
					read := runtimeCall("ownershipChildArg", ir.NewInt(pos, 0), ir.NewInt(pos, 1))
					read.Args[1].SetType(word)
					read.SetType(types.Types[types.TUINT64])
					op.Args[1] = ir.NewConvExpr(pos, ir.OCONVNOP, word, read)
					switch change {
					case "snapshot wrong slot":
						read.Args[0] = ir.NewInt(pos, 1)
					case "snapshot hidden":
						read.Args = append(read.Args, ir.NewInt(pos, 0))
					case "snapshot missing":
						op.Args[1] = index
					case "snapshot conflict":
						plan.children[target] = childLaunch{sites: []childSite{{target: child.Nname, tag: 1, snapshot: true}, {target: child.Nname, tag: 1}}, count: 2}
					}
					read.Args[0].SetType(word)
				case "group", "group wrong target", "group omitted", "group offset", "group parent", "group descendant", "group count":
					// Both arms invoke the same leaf. They must still have
					// distinct intervals over one immutable capture.
					plan.sites[0].group = true
					call.Fun = child.Nname
					group := childLaunch{group: true, count: 2, sites: []childSite{{target: child.Nname, tag: 1}, {target: child.Nname, tag: 1}}}
					switch change {
					case "group wrong target":
						op.Fun = target.Nname
					case "group omitted":
						adapter.Body = ir.Nodes{load, arm, runtimeCall("ownershipFatal")}
					case "group offset":
						index.Index = offset(1)
					case "group parent":
						call.Fun = target.Nname
					case "group descendant":
						plan.children[child] = childLaunch{sites: []childSite{{target: target.Nname, tag: 2}}, count: 1}
					case "group count":
						group.count++
					}
					plan.children[target] = group
				case "child index":
					index.Index = offset(1)
				case "child target":
					op.Fun = target.Nname
				case "child duplicated":
					adapter.Body = ir.Nodes{load, arm, branch, branch, runtimeCall("ownershipFatal")}
				case "child parent id":
					key.X = offset(1)
				case "child depth":
					plan.children[target] = childLaunch{sites: plan.children[target].sites, count: 2}
				case "child tag":
					plan.children[target].sites[0].tag = ownershipabi.MaxWorkerID
				case "child conflict", "child shared":
					other := child.Nname
					if change == "child conflict" {
						other = ir.NewFunc(pos, pos, pkg.Lookup("sibling"), target.Type()).Nname
					}
					plan.children[target] = childLaunch{sites: []childSite{{target: child.Nname, tag: 1}, {target: other, tag: 1}}, count: 2}
				}
			case "signed":
				unsigned.SetType(word)
			case "limit":
				test.Y = ir.NewInt(pos, 5)
			case "inclusive":
				test.SetOp(ir.OLE)
			case "base":
				unsigned.X = offset(2)
			case "subscript":
				value.Index = offset(0)
			case "size":
				field.SetType(types.NewArray(word, 3))
			case "no guard":
				arm.Cond = ir.NewBool(pos, true)
			case "wrong id":
				load.X = local("other")
			case "channel":
				handle.Args[0] = ir.NewUintptr(pos, 1)
			case "count":
				handle.Args[1] = ir.NewUintptr(pos, 258)
			case "field":
				field.Selection = record.Copy()
			case "missing return":
				arm.Body = arm.Body[:1]
			case "extra call":
				arm.Body = append(arm.Body, call)
			case "missing trap":
				adapter.Body = adapter.Body[:2]
			}
			if plan.validAdapter(adapter, id) != (change == "valid" || change == "snapshot" || change == "group" || change == "child" || change == "child shared" || change == "value first") {
				t.Fatal("incorrect dispatch proof")
			}
		})
	}
}

func TestChannelTableAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.audit", "audit")
	makeChan := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSharedChan"), types.NewSignature(nil, nil, nil))
	for _, change := range []string{"valid", "index", "count", "duplicate", "payload", "capacity", "deferred", "missing", "worker slot", "negative"} {
		t.Run(change, func(t *testing.T) {
			tbl := workerPlan{channels: make(map[*ir.Name]int), sites: []workerSite{{slots: []int{0, 1}}}}
			declare := func(id int64, elem *types.Type, width int64) (*ir.Name, *ir.CallExpr) {
				ch := ir.NewNameAt(pos, pkg.Lookup(string('a'+rune(id))), types.NewChan(elem, types.Cboth))
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, makeChan.Nname, ir.Nodes{ir.NewUintptr(pos, id), ir.NewUintptr(pos, 2), ir.NewUintptr(pos, 7), ir.NewUintptr(pos, width)})
				ch.Defn = ir.NewAssignStmt(pos, ch, ir.NewConvExpr(pos, ir.OCONVNOP, ch.Type(), call))
				tbl.channels[ch] = int(id)
				return ch, call
			}
			elem := types.Types[types.TUINT8]
			declare(0, elem, 0)
			ch, call := declare(1, types.NewPtr(elem), 1)
			switch change {
			case "index":
				call.Args[0] = ir.NewUintptr(pos, 0)
			case "count":
				call.Args[1] = ir.NewUintptr(pos, 1)
			case "duplicate":
				tbl.channels[ch] = 0
				call.Args[0] = ir.NewUintptr(pos, 0)
			case "payload":
				call.Args[3] = ir.NewUintptr(pos, 0)
			case "capacity":
				call.Args[2] = ir.NewInt(pos, -1)
			case "deferred":
				call.GoDefer = true
			case "missing":
				ch.Defn = nil
			case "worker slot":
				tbl.sites[0].slots[1] = 2
			case "negative":
				tbl.channels[ch] = -1
			}
			if tbl.validChannels() != (change == "valid") {
				t.Fatal("unexpected channel table verdict")
			}
		})
	}
}

// The first launch is conditional and the second is mandatory. A set
// bit names a source edge, not the number of workers launched so far.
func TestGroupMaskAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("worker.mask", "mask")
	word := types.Types[types.TINT]
	boolean := types.Types[types.TBOOL]
	param := types.NewField(pos, pkg.Lookup("n"), word)
	parent := ir.NewFunc(pos, pos, pkg.Lookup("parent"), types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, types.NewChan(word, types.Cboth)), param}, nil))
	n := ir.NewNameAt(pos, param.Sym, word)
	n.Class, n.Curfn = ir.PPARAM, parent
	param.Nname = n
	field := types.NewField(pos, pkg.Lookup("ns"), types.NewArray(word, 3))
	captures := ir.NewNameAt(pos, pkg.Lookup("args"), types.NewStruct([]*types.Field{field}))
	w := workerPlan{captures: captures}
	spawn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawn"), types.NewSignature(nil, nil, nil))
	for _, change := range []string{"valid", "fixed", "high", "missing", "repeat", "overflow", "inverted", "wrong constant", "side effect", "field", "index", "unbounded", "wrong bit", "alternate", "mask", "compute", "entry", "slot", "hidden", "address", "zero"} {
		t.Run(change, func(t *testing.T) {
			key := ir.NewNameAt(pos, pkg.Lookup("key"), word)
			mask := ir.NewNameAt(pos, pkg.Lookup("mask"), word)
			mask.SetAutoTemp(true)
			site := workerSite{base: 5, stride: 1, count: 3, target: parent.Nname, index: key, group: true}
			zero := ir.NewInt(pos, 0)
			zero.SetType(word)
			guard := ir.NewBinaryExpr(pos, ir.OLT, n, zero)
			guard.SetType(boolean)
			plan := childLaunch{sites: make([]childSite, 2), guards: ir.Nodes{guard, nil}, group: true, count: 2}
			first := ir.NewAssignStmt(pos, mask, ir.NewInt(pos, 2))
			sel := ir.NewSelectorExpr(pos, ir.ODOT, captures, field.Sym)
			sel.Selection = field
			sel.SetType(field.Type)
			load := ir.NewIndexExpr(pos, sel, key)
			load.SetBounded(true)
			load.SetType(word)
			test := ir.NewBinaryExpr(pos, ir.OLT, load, zero)
			test.SetType(boolean)
			bits := ir.NewBinaryExpr(pos, ir.OOR, mask, ir.NewInt(pos, 1))
			set := ir.NewAssignStmt(pos, mask, bits)
			branch := ir.NewIfStmt(pos, test, ir.Nodes{set}, nil)
			entry := ir.NewBinaryExpr(pos, ir.OADD, ir.NewInt(pos, 5), key)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, spawn.Nname, ir.Nodes{ir.NewBool(pos, false), entry, mask})
			body := ir.Nodes{first, branch, call}
			switch change {
			case "fixed":
				first.Y = ir.NewInt(pos, 3)
			case "high":
				first.Y = ir.NewInt(pos, 6)
			case "missing":
				body = ir.Nodes{first, call}
			case "repeat":
				body = ir.Nodes{first, branch, branch, call}
			case "overflow":
				plan.guards = make(ir.Nodes, 64)
				plan.sites = make([]childSite, 64)
			case "inverted":
				test.SetOp(ir.OGE)
			case "wrong constant":
				test.Y = ir.NewInt(pos, 1)
				test.Y.SetType(word)
			case "side effect":
				test.SetInit(ir.Nodes{set})
			case "field":
				sel.Selection = nil
			case "index":
				load.Index = mask
			case "unbounded":
				load.SetBounded(false)
			case "wrong bit":
				bits.Y = ir.NewInt(pos, 2)
			case "alternate":
				branch.Else = ir.Nodes{set}
			case "mask":
				call.Args[2] = key
			case "compute":
				call.Args[0] = ir.NewBool(pos, true)
			case "entry":
				entry.X = ir.NewInt(pos, 6)
			case "slot":
				entry.Y = mask
			case "hidden":
				call.KeepAlive = []*ir.Name{mask}
			case "address":
				mask.SetAddrtaken(true)
			case "zero":
				first.Y = ir.NewInt(pos, 0)
			}
			if got := w.validGroupMask(body, &site, key, plan); got != (change == "valid") {
				t.Fatalf("guarded group accepted: %v", got)
			}
		})
	}
}

// Replay each launch in execution order. The compiler builds its layout
// in source order, visiting a site once for all iterations. A change to
// one site's bounds must not let it reuse a sibling's capture or skip an ID.
func FuzzWorkerLayout(f *testing.F) {
	for i := range 6 {
		f.Add([]byte{0, 18, 65, 7}, uint8(i), uint8(i))
	}
	f.Fuzz(func(t *testing.T, runs []byte, pick, change uint8) {
		if len(runs) == 0 || len(runs) > 16 {
			return
		}
		var sites []workerSite
		next := int64(1)
		for _, b := range runs {
			width, count := int64(b&7)+1, int64(b>>3)+1
			start := len(sites)
			for range width {
				sites = append(sites, workerSite{base: next, stride: width, count: count, ordinal: len(sites) - start})
				next++
			}
			for iter := int64(1); iter < count; iter++ {
				for _, s := range sites[start:] {
					if s.base+s.stride*iter != next {
						t.Fatal("inconsistent replay")
					}
					next++
				}
			}
		}
		if !validWorkerLayout(sites) {
			t.Fatalf("rejected %x", runs)
		}
		s := &sites[int(pick)%len(sites)]
		switch change % 6 {
		case 0:
			s.base++
		case 1:
			s.stride++
		case 2:
			s.stride--
		case 3:
			s.count = ownershipabi.MaxWorkerID + 1
		case 4:
			s.count = 0
		case 5:
			if s.stride == 1 {
				return
			}
			s.index = new(ir.Name)
		}
		if validWorkerLayout(sites) {
			t.Fatalf("accepted %x after change %d at %d", runs, change%6, pick)
		}
	})
}

func TestWorkerStrideAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	id := new(ir.Name)
	id.SetType(types.Types[types.TINT])
	lit := func(v int64) ir.Node { return ir.NewInt(pos, v) }
	offset := ir.NewBinaryExpr(pos, ir.OSUB, id, lit(2))
	offset.SetType(id.Type())
	site := workerSite{base: 2, count: 5, stride: 3}
	index := ir.NewBinaryExpr(pos, ir.ODIV, offset, lit(3))
	span := ir.NewBinaryExpr(pos, ir.OLT, ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUINT], offset), lit(13))
	rem := ir.NewBinaryExpr(pos, ir.OMOD, offset, lit(3))
	eq := ir.NewBinaryExpr(pos, ir.OEQ, rem, lit(0))
	cond := ir.NewLogicalExpr(pos, ir.OANDAND, span, eq)
	product := ir.NewBinaryExpr(pos, ir.OMUL, id, lit(3))
	entry := ir.NewBinaryExpr(pos, ir.OADD, lit(2), product)
	accepts := func() bool {
		return workerInterval(cond, id, site.base, site.count, site.stride) && site.validIndex(index, id) && validWorkerEntry(entry, site.base, site.stride, id)
	}
	if !accepts() {
		t.Fatal("rejected valid layout")
	}
	for field, value := range map[*ir.Node]int64{&index.Y: 2, &span.Y: 14, &rem.Y: 4, &eq.Y: 1, &product.Y: 2, &entry.X: 3, &offset.Y: 1} {
		saved := *field
		*field = lit(value)
		if accepts() {
			t.Errorf("accepted changed operand %v to %d", saved, value)
		}
		*field = saved
	}
	if workerInterval(span, id, 2, 5, 3) || site.validIndex(offset, id) || validWorkerEntry(entry, 2, 1, id) {
		t.Fatal("accepted omitted stride check")
	}
}
