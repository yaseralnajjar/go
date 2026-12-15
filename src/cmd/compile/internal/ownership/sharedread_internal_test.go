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
// The remaining arguments are unrelated and may write freely.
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
	for change := range 7 {
		for _, imported := range []bool{false, true} {
			f.Add(byte(0xa5), byte(0xff), byte(0x5a), imported, byte(change))
		}
	}
	f.Fuzz(func(t *testing.T, shared, observed, writers byte, imported bool, change byte) {
		if shared == 0 {
			return
		}
		typecheck.Target = &ir.Package{}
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
		sites := addReads(nil, call, x)
		sites = addReads(sites, call, x)
		if len(sites) != bits.OnesCount8(shared) {
			t.Fatal("missing or duplicate read")
		}
		e := effects{required: sites, reads: make(map[sharedRead]readProof)}
		for i, p := range params {
			if observed&(1<<i) == 0 {
				continue
			}
			arg := argument{at: args[i], param: p}
			if imported {
				arg.param = nil
				arg.readOnly = !writes[p]
			}
			e.bindRead(call, fn, i, arg, false)
		}
		i := bits.TrailingZeros8(shared)
		change %= 7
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
			e.reads[sharedRead{call, x, i}] = readProof{fn, params[(i+1)%len(params)]}
		}
		got := true
		for site := range sites {
			if !site.valid(e.reads[site], writes) {
				got = false
			}
		}
		want := shared&^observed == 0 && shared&writers == 0 && (change == 0 || change == 5 && !imported)
		if got != want {
			t.Fatalf("read=%v, want %v for shared %08b, observed %08b, writers %08b, imported %v, change %d", got, want, shared, observed, writers, imported, change)
		}
	})
}
