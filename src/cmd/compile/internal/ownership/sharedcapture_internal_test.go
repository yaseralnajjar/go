// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strings"
	"testing"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Construct a lowered scheduler trace independently of the source
// analysis. Each launch and receive must appear once on the original
// channel, between the two plain accesses. In a two-worker group the
// first receive is required even when the final receive is intact.
func FuzzSharedTransfers(f *testing.F) {
	initReleaseTestTypes()
	old := base.Ctxt.Pkgpath
	base.Ctxt.Pkgpath = "main"
	defer func() { base.Ctxt.Pkgpath = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.share", "main")
	sig := types.NewSignature(nil, nil, nil)
	makeChan := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSharedChan"), sig)
	spawn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawn"), sig)
	exchange := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipExchange"), sig)
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	f.Add("psra", byte(0))
	for _, seq := range []string{"2pstqra", "2ptsqra", "2pstra", "2pstqa", "2pstqqra", "2pstcra", "2psqtra", "2pstxqra", "2psqrta"} {
		f.Add(seq, byte(0))
	}
	for _, s := range []string{"", "psca", "psla", "psxra", "spra", "prsa", "prra", "psar", "pssra", "psrra", "pasr", "pra", "psa", "ppsr", "psraa"} {
		f.Add(s, byte(0))
	}
	for i := range 8 {
		f.Add("psra", byte(1<<i))
	}
	f.Fuzz(func(t *testing.T, seq string, edit byte) {
		if len(seq) > 32 {
			return
		}
		main := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
		channel := ir.NewNameAt(pos, pkg.Lookup("done"), typ)
		channel.Class, channel.Curfn = ir.PAUTO, main
		args := ir.Nodes{ir.NewUintptr(pos, 0), ir.NewUintptr(pos, 1), ir.NewUintptr(pos, 2), ir.NewUintptr(pos, 0)}
		makeCall := ir.NewCallExpr(pos, ir.OCALLFUNC, makeChan.Nname, args)
		decl := ir.NewAssignStmt(pos, channel, ir.NewConvExpr(pos, ir.OCONVNOP, typ, makeCall))
		decl.Def, channel.Defn = true, decl
		main.Body = ir.Nodes{decl}
		x := ir.NewNameAt(pos, pkg.Lookup("x"), types.Types[types.TINT])
		x.Class, x.Curfn = ir.PAUTO, main
		cell := ir.NewNameAt(pos, pkg.Lookup("cell"), x.Type())
		cell.Class = ir.PEXTERN
		publish, acquire := ir.NewAssignStmt(pos, cell, x), ir.NewAssignStmt(pos, x, cell)
		start := ir.NewCallExpr(pos, ir.OCALLFUNC, spawn.Nname, ir.Nodes{ir.NewBool(pos, true), ir.NewInt(pos, 1), ir.NewInt(pos, 1)})
		conv := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], channel)
		receive := ir.NewCallExpr(pos, ir.OCALLFUNC, exchange.Nname, ir.Nodes{conv, ir.NewUintptr(pos, 0), ir.NewBool(pos, edit&1 != 0)})
		join := ir.OwnershipJoin{Launches: []ir.OwnershipEvent{{Op: start}}, Receives: []ir.OwnershipEvent{{Op: receive}}, Channel: channel}
		if edit&2 != 0 {
			join.Channel = x
		}
		if edit&4 != 0 {
			start.GoDefer = true
		}
		if edit&8 != 0 {
			receive.Args = receive.Args[:2]
		}
		if edit&16 != 0 {
			publish.Y = cell
		}
		if edit&32 != 0 {
			acquire.X = cell
		}
		if edit&64 != 0 {
			channel.SetAddrtaken(true)
		}
		if edit&128 != 0 {
			x.SetAddrtaken(true)
		}
		s := &ir.OwnershipShare{Local: x, Cell: cell, Publish: publish, Acquire: acquire, Joins: []ir.OwnershipJoin{join}}
		trace := ""
		nodes := map[rune]ir.Node{
			's': start, 'r': receive, 'p': publish, 'a': acquire, 'x': x,
			'c': ir.NewIfStmt(pos, ir.NewBool(pos, false), ir.Nodes{receive}, nil),
			'l': ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), ir.Nodes{receive}, false),
		}
		two := strings.HasPrefix(seq, "2")
		if two {
			launch := ir.NewCallExpr(pos, ir.OCALLFUNC, spawn.Nname, start.Args)
			drain := ir.NewCallExpr(pos, ir.OCALLFUNC, exchange.Nname, ir.Nodes{conv, ir.NewUintptr(pos, 0), ir.NewBool(pos, false)})
			group := &s.Joins[0]
			group.Launches = append(group.Launches, ir.OwnershipEvent{Op: launch})
			group.Receives = []ir.OwnershipEvent{{Op: drain}, {Op: receive}}
			nodes['t'], nodes['q'] = launch, drain
			nodes['c'] = ir.NewIfStmt(pos, ir.NewBool(pos, false), ir.Nodes{drain}, nil)
		}
		for _, ch := range seq {
			n := nodes[ch]
			if n != nil {
				main.Body = append(main.Body, n)
				trace += string(ch)
			}
		}
		ordered := strings.Trim(trace, "x")
		valid := ordered == "psra"
		if two {
			valid = ordered == "pstqra" || ordered == "ptsqra"
		}
		check := func(scope string, want bool) {
			t.Helper()
			a := newMutexAudit(map[*ir.Name][]ir.OwnershipGuard{cell: {whole(cell).guard(cell)}})
			a.transfers(main, []*ir.OwnershipShare{s})
			ir.Visit(main, func(n ir.Node) {
				if n == cell {
					a.uses[cell]++
				}
			})
			if got := a.valid(); got != want {
				t.Fatalf("%s trace %q edit %08b: got %v want %v", scope, trace, edit, got, want)
			}
		}
		check("single", valid && edit == 0)
		loop := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 4), main.Body[1:], false)
		s.Loop = loop
		main.Body = ir.Nodes{decl, ir.NewBlockStmt(pos, ir.Nodes{loop})}
		check("repeated", valid && edit == 0)
		if valid && edit == 0 {
			main.Body = ir.Nodes{decl}
			check("detached", false)
			main.Body = ir.Nodes{decl, loop, receive}
			check("extra drain", false)
			main.Body = ir.Nodes{decl, ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{loop}, nil)}
			check("conditional", false)
			main.Body = ir.Nodes{decl, loop}
			loop.Body = ir.Nodes{publish, start, ir.NewBranchStmt(pos, ir.OCONTINUE, nil), receive, acquire}
			check("early backedge", false)
		}
	})
}

// A pointer channel cannot use the word ABI, even when its handle and
// direction match. Check the payload, nil argument and transfer mode.
func TestJoinReceive(t *testing.T) {
	initReleaseTestTypes()
	old := base.Ctxt.Pkgpath
	base.Ctxt.Pkgpath = "main"
	defer func() { base.Ctxt.Pkgpath = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership."+t.Name(), "main")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
	shared := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSharedChan"), sig)
	exchange := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipExchangePointer"), sig)
	word := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipExchange"), sig)
	elem := types.NewPtr(types.Types[types.TINT])
	typ := types.NewChan(elem, types.Cboth)
	ch := ir.NewNameAt(pos, pkg.Lookup("results"), typ)
	ch.Class, ch.Curfn = ir.PAUTO, fn
	width := ir.NewUintptr(pos, elem.Elem().Size())
	handle := ir.NewCallExpr(pos, ir.OCALLFUNC, shared.Nname, ir.Nodes{ir.NewUintptr(pos, 0), ir.NewUintptr(pos, 1), ir.NewUintptr(pos, 4), width})
	as := ir.NewAssignStmt(pos, ch, ir.NewConvExpr(pos, ir.OCONVNOP, typ, handle))
	as.Def, ch.Defn = true, as
	fn.Body = ir.Nodes{as}
	arg := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], ch)
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, exchange.Nname, ir.Nodes{arg, ir.NewNilExpr(pos, elem), ir.NewBool(pos, false)})
	if !joinReceive(fn, call, ch) || frameChannel(fn, arg) != nil {
		t.Fatal("lost distinction between pointer and word exchanges")
	}
	check := func(name string) {
		t.Helper()
		if joinReceive(fn, call, ch) {
			t.Fatalf("accepted %s", name)
		}
	}
	handle.Args[3] = ir.NewUintptr(pos, 0)
	check("wrong payload size")
	handle.Args[3] = width
	call.Args[2] = ir.NewBool(pos, true)
	check("send")
	call.Args[2] = ir.NewBool(pos, false)
	call.Args[1] = ir.NewNilExpr(pos, types.NewPtr(types.Types[types.TBOOL]))
	check("wrong pointer type")
	call.Args[1] = ir.NewNameAt(pos, pkg.Lookup("owner"), elem)
	check("non-nil payload")
	call.Args[1] = ir.NewNilExpr(pos, elem)
	call.Fun = word.Nname
	check("word exchange")
}
