// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math/bits"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare the recorded sites and the post-lowering check with an
// independent mask of all arguments requiring a read-only contract.
// Check the same calls as exclusive entry borrows. Unlike a shared
// read, an individual binding can be valid even when the callee writes.
// The separate argument group check rejects overlapping writers.
func FuzzSharedRead(f *testing.F) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("sharedread.test", "read")
	pkg.Direct = true
	ptr := types.NewPtr(types.Types[types.TINT])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), ptr)
	var fields []*types.Field
	var params []*ir.Name
	for i := range 8 {
		sym := pkg.Lookup(string(rune('a' + i)))
		p := ir.NewNameAt(pos, sym, ptr)
		p.Class = ir.PPARAM
		param := types.NewField(pos, sym, ptr)
		param.Nname = p
		fields = append(fields, param)
		params = append(params, p)
	}
	sig := types.NewSignature(nil, fields, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Read"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("Other"), sig)
	for _, p := range params {
		p.Curfn = fn
	}
	const changes = 12
	for change := range changes {
		for _, imported := range []bool{false, true} {
			f.Add(byte(0xa5), byte(0xff), byte(0x5a), imported, byte(change))
		}
	}
	f.Fuzz(func(t *testing.T, shared, observed, writers byte, imported bool, change byte) {
		if shared == 0 {
			return
		}
		typecheck.Target = ir.NewPackage(true)
		args := make(ir.Nodes, len(params))
		writes := map[*ir.Name]bool{nil: true}
		for i, p := range params {
			args[i] = y
			if shared&(1<<i) != 0 {
				args[i] = x
			}
			writes[p] = writers&(1<<i) != 0
		}
		if imported {
			saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{^writers}})
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		sites := addBorrowSites(nil, call, x)
		sites = addBorrowSites(sites, call, x)
		if len(sites) != bits.OnesCount8(shared) {
			t.Fatal("missing or duplicate read")
		}
		e := effects{required: sites, bindings: make(map[borrowSite]argumentProof)}
		entries := effects{entryArgs: sites, bindings: make(map[borrowSite]argumentProof)}
		change %= changes
		for i, p := range params {
			if observed&(1<<i) == 0 {
				continue
			}
			arg := argument{at: args[i], param: p}
			if imported {
				arg.param = nil
				arg.readOnly = !writes[p]
			}
			e.bindBorrow(call, fn, i, arg, false)
			arg.root = args[i].(*ir.Name)
			if change == 11 {
				arg.root = y
			}
			entries.bindBorrow(call, fn, i, arg, false)
		}
		i := bits.TrailingZeros8(shared)

		switch change {
		case 1:
			call.Args[i] = y
		case 2:
			call.Fun = other.Nname
		case 3:
			call.GoDefer = true
		case 4:
			call.Args = call.Args[:i]
		case 5:
			delete(typecheck.Target.OwnershipSummaries, fn)
		case 6:
			site := borrowSite{call, x, i}
			wrong := argumentProof{fn, params[(i+1)%len(params)]}
			e.bindings[site], entries.bindings[site] = wrong, wrong
		case 7:
			call.KeepAlive = []*ir.Name{x}
		case 8:
			call.RType = x
		case 9:
			call.Args = append(call.Args, x)
		case 10:
			call.DeferAt = x
		}
		got, bound := true, true
		for site := range sites {
			if !site.bound(entries.bindings[site]) {
				bound = false
			}
			if !site.readOnly(e.bindings[site], writes) {
				got = false
			}
		}
		unchanged := change == 0 || change == 5 && !imported
		if want := shared&^observed == 0 && unchanged; bound != want {
			t.Fatalf("bound=%v, want %v for sites %08b, observed %08b, imported %v, change %d", bound, want, shared, observed, imported, change)
		}
		want := shared&^observed == 0 && shared&writers == 0 && (unchanged || change == 11)
		if got != want {
			t.Fatalf("read=%v, want %v for shared %08b, observed %08b, writers %08b, imported %v, change %d", got, want, shared, observed, writers, imported, change)
		}
	})
}
