// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"internal/abi/ownershipabi"
)

// The initializer runner may appear only at entry to main. It cannot
// borrow an operand or follow the acquisition of a frame owner.
func TestFrameInit(t *testing.T) {
	initReleaseTestTypes()
	old := base.Ctxt.Pkgpath
	base.Ctxt.Pkgpath = "main"
	defer func() { base.Ctxt.Pkgpath = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.init", "main")
	sig := types.NewSignature(nil, nil, nil)
	const name = "ownershipRunInits"
	runner := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), sig)
	for _, tc := range []string{"entry", "nested", "late", "argument", "deferred", "hidden", "other function", "duplicate"} {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, runner.Nname, nil)
		body := ir.Nodes{call}
		block := ir.NewBlockStmt(pos, nil)
		switch tc {
		case "nested":
			block.List = body
			body = ir.Nodes{block}
		case "late":
			body.Prepend(block)
		case "argument":
			call.Args = ir.Nodes{ir.NewInt(pos, 1)}
		case "deferred":
			call.GoDefer = true
		case "hidden":
			call.SetInit(ir.Nodes{block})
		case "other function":
			fn = ir.NewFunc(pos, pos, pkg.Lookup("helper"), sig)
		case "duplicate":
			body.Append(call)
		}
		fn.Body = body
		a := fixedAudit{viewCaller: fn}
		ok := a.registerStatements(fn, body) && a.frameWordCall(call, name, fn)
		if ok != (tc == "entry") {
			t.Errorf("%s: accepted=%t", tc, ok)
		}
	}
}

// Corrupt the assignment, channel, cancellation flag and successor
// independently. A matched send discards its payload result. A receive
// may discard it or save it in an unaliased compiler temporary.
func FuzzFrameExchange(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.exchange", "exchange")
	word, flag := types.Types[types.TUINT64], types.Types[types.TBOOL]
	sig := types.NewSignature(nil, nil, nil)
	target := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipWorkerExchange"), sig)
	for i := range 16 {
		f.Add(uint16(1)<<i, byte(0))
	}
	for i := range 16 {
		f.Add(uint16(0), byte(i))
	}
	f.Fuzz(func(t *testing.T, corrupt uint16, mode byte) {
		send, discard := mode&1 != 0, mode&2 != 0
		dir := types.ChanDir(mode >> 2 & 3)
		elem := word
		if corrupt&1 != 0 {
			elem = types.NewPtr(word)
		}
		typ := types.NewChan(elem, dir)
		ch := ir.NewNameAt(pos, pkg.Lookup("ch"), typ)
		field := types.NewField(pos, ch.Sym(), typ)
		field.Nname = ch
		fn := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, []*types.Field{field}, nil))
		ch.Class, ch.Curfn = ir.PPARAM, fn
		temp := func(s string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(s), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			x.SetAutoTemp(true)
			return x
		}
		conv := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], ch)
		args := ir.Nodes{conv, ir.NewZero(pos, word), ir.NewBool(pos, send)}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, args)
		payload := temp("payload", word)
		cancel := temp("cancel", flag)
		as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{payload, cancel}, ir.Nodes{call})
		if discard {
			as.Lhs[0] = ir.BlankNode
		}
		ret := ir.NewReturnStmt(pos, nil)
		guard := ir.NewIfStmt(pos, cancel, ir.Nodes{ret}, nil)
		if corrupt&2 != 0 {
			ch.Curfn = nil
		}
		if corrupt&4 != 0 {
			conv.SetOp(ir.OCONV)
		}
		if corrupt&8 != 0 {
			call.GoDefer = true
		}
		if corrupt&16 != 0 {
			call.Args[1] = ir.NewZero(pos, flag)
		}
		if corrupt&32 != 0 {
			call.Args[2] = cancel
		}
		if corrupt&64 != 0 {
			call.Args = call.Args[:2]
		}
		if corrupt&128 != 0 {
			cancel.SetAddrtaken(true)
		}
		if corrupt&256 != 0 {
			cancel.SetAutoTemp(false)
		}
		if corrupt&512 != 0 {
			guard.Cond = temp("other", flag)
		}
		if corrupt&1024 != 0 {
			guard.Else = ir.Nodes{ret}
		}
		if corrupt&2048 != 0 {
			ret.Results = ir.Nodes{cancel}
		}
		if corrupt&4096 != 0 {
			guard.Body = append(ir.Nodes{as}, guard.Body...)
		}
		if corrupt&8192 != 0 {
			guard.Body = nil
		}
		if corrupt&16384 != 0 {
			as.Lhs = as.Lhs[:1]
		}
		if corrupt&32768 != 0 {
			as.Rhs = nil
		}
		want := corrupt == 0 && (send && discard && dir.CanSend() || !send && dir.CanRecv())
		if frameExchange(fn, as, guard) != want {
			t.Fatalf("send %v discard %v direction %d edits %#x: want %t", send, discard, dir, corrupt, want)
		}
	})
}

// Build a word-only select with distinct ready and waiting paths.
// Change one obligation at a time, including the last registration.
func FuzzFrameWait(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.wait", "wait")
	word, flag := types.Types[types.TUINT64], types.Types[types.TBOOL]
	ptr := types.Types[types.TUNSAFEPTR]
	typ := types.NewChan(word, types.Cboth)
	ch := ir.NewNameAt(pos, pkg.Lookup("ch"), typ)
	field := types.NewField(pos, ch.Sym(), typ)
	field.Nname = ch
	gate := ir.NewNameAt(pos, pkg.Lookup("gate"), types.NewChan(types.NewStruct(nil), types.Cboth))
	signal := types.NewField(pos, gate.Sym(), gate.Type())
	signal.Nname = gate
	fn := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, []*types.Field{field, signal}, nil))
	gate.Class, gate.Curfn = ir.PPARAM, fn
	ch.Class, ch.Curfn = ir.PPARAM, fn
	temp := func(name string, t *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), t)
		x.Class, x.Curfn = ir.PAUTO, fn
		x.SetAutoTemp(true)
		return x
	}
	target := func(name string) *ir.Name {
		return ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), types.NewSignature(nil, nil, nil)).Nname
	}
	register, await, choose := target("ownershipRegister"), target("ownershipAwait"), target("ownershipChoose")
	const modes = 34
	for mode := range modes {
		f.Add(byte(1), byte(0), byte(mode))
		f.Add(byte(2), byte(1), byte(mode))
	}
	f.Add(byte(64), byte(63), byte(0))
	f.Add(byte(65), byte(64), byte(0))
	f.Fuzz(func(t *testing.T, n, index, mode byte) {
		count := 1 + int((n-1)%65)
		selected := int(index) % count
		mask, cancel, tag := temp("mask", word), temp("cancel", flag), temp("tag", types.Types[types.TINT])
		var ops ir.Nodes
		for i := range count {
			handle := ir.NewConvExpr(pos, ir.OCONVNOP, ptr, ch)
			args := ir.Nodes{handle, ir.NewInt(pos, int64(i)), ir.NewBool(pos, i%2 == 0), ir.NewZero(pos, word), ir.NewNilExpr(pos, ptr)}
			ops = append(ops, ir.NewCallExpr(pos, ir.OCALLFUNC, register, args))
		}
		call := ops[selected].(*ir.CallExpr)
		park := ir.NewCallExpr(pos, ir.OCALLFUNC, await, nil)
		as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{tag, cancel}, ir.Nodes{park})
		guard := ir.NewIfStmt(pos, cancel, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
		test := ir.NewBinaryExpr(pos, ir.OEQ, mask, ir.NewZero(pos, word))
		fast := ir.NewCallExpr(pos, ir.OCALLFUNC, choose, ir.Nodes{mask})
		pick := ir.NewAssignStmt(pos, tag, fast)
		branch := ir.NewIfStmt(pos, test, append(ops, as, guard), ir.Nodes{pick})
		other := temp("other", word)
		mode %= modes
		switch mode {
		case 1:
			call.Args[0] = ir.NewConvExpr(pos, ir.OCONVNOP, ptr, other)
		case 2:
			call.Args[1] = ir.NewInt(pos, int64(selected+1))
		case 3:
			call.Args[2] = cancel
		case 4:
			call.Args[3] = cancel
		case 5:
			call.Args[4] = call.Args[0]
		case 6:
			call.Args = call.Args[:4]
		case 7:
			call.GoDefer = true
		case 8:
			branch.Body[selected] = pick
		case 9:
			park.Args = ir.Nodes{mask}
		case 10:
			as.Lhs[0] = other
		case 11:
			tag.SetAddrtaken(true)
		case 12:
			guard.Cond = ir.NewBool(pos, false)
		case 13:
			guard.Body = nil
		case 14:
			branch.Else = nil
		case 15:
			test.SetOp(ir.ONE)
		case 16:
			pick.X = temp("different", types.Types[types.TINT])
		case 17:
			fast.Args[0] = other
		case 18:
			call.Args[2] = ir.NewBool(pos, false)
			call.Args[3] = other
		case 19:
			test.Y = other
		case 20:
			branch.Body = append(branch.Body, pick)
		case 21:
			cancel.SetAutoTemp(false)
		case 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33:
			call.Args[0] = ir.NewNilExpr(pos, ptr)
			call.Args[2] = ir.NewBool(pos, false)
			call.Args[3] = other
			// The second group uses the same deadline and mutations
			// but retains a borrowed parent as a second wake source.
			if mode >= 28 {
				call.Args[0] = ir.NewConvExpr(pos, ir.OCONVNOP, ptr, gate)
			}
			switch mode {
			case 23, 29:
				call.Args[2] = ir.NewBool(pos, true)
			case 24, 30:
				call.Args[4] = ir.NewConvExpr(pos, ir.OCONVNOP, ptr, ch)
			case 25, 31:
				other.SetAddrtaken(true)
			case 26, 32:
				call.Args[1] = ir.NewInt(pos, int64(selected+1))
			case 27, 33:
				call.Args[3] = cancel
			}
		}
		want := count <= 64 && (mode == 28 || count >= 2 && (mode == 0 || mode == 22))
		if (frameWait(fn, branch, branch.Body) == as) != want {
			t.Fatalf("registrations %d, changed %d, mode %d: want %v", count, selected, mode, want)
		}
	})
}

func TestFrameHandle(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	makeChan := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSharedChan"), types.NewSignature(nil, nil, nil))
	elem := types.Types[types.TUINT8]
	for _, tc := range []struct {
		name               string
		slot, count, width int64
		elem               *types.Type
		valid              bool
	}{
		{"first", 0, 2, 0, elem, true},
		{"last", 1, 2, 0, elem, true},
		{"empty", 0, 0, 0, elem, false},
		{"past end", 2, 2, 0, elem, false},
		{"maximum", ownershipabi.MaxChannels - 1, ownershipabi.MaxChannels, 0, elem, true},
		{"too large", 0, ownershipabi.MaxChannels + 1, 0, elem, false},
		{"pointer data", 0, 2, 1, elem, false},
		{"pointer channel", 0, 2, 0, types.NewPtr(elem), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := ir.Nodes{ir.NewUintptr(pos, tc.slot), ir.NewUintptr(pos, tc.count), ir.NewUintptr(pos, 7), ir.NewUintptr(pos, tc.width)}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, makeChan.Nname, args)
			v := ir.NewConvExpr(pos, ir.OCONVNOP, types.NewChan(tc.elem, types.Cboth), call)
			if frameHandle(v) != tc.valid {
				t.Fatal("unexpected channel handle verdict")
			}
			call.GoDefer = true
			if frameHandle(v) {
				t.Fatal("accepted deferred channel initializer")
			}
		})
	}
}

// Mutate lowered operations independently of the source checker. A
// channel operation inside a critical section must never wait for a
// worker batch or evaluate a hidden operand.
func FuzzGuardedChannel(f *testing.F) {
	initReleaseTestTypes()
	old := base.Ctxt.Pkgpath
	base.Ctxt.Pkgpath = "main"
	defer func() { base.Ctxt.Pkgpath = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.guarded", "main")
	sig := types.NewSignature(nil, nil, nil)
	makeChan := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSharedChan"), sig)
	closeChan := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipClose"), sig)
	for i := 0; i < 8; i++ {
		f.Add(byte(1<<i), byte(0))
		f.Add(byte(0), byte(1<<i))
	}
	f.Add(byte(0), byte(0))
	f.Fuzz(func(t *testing.T, creation, release byte) {
		name := "main"
		if creation&1 != 0 {
			name = "worker"
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup(name), sig)
		typ := types.NewChan(types.Types[types.TINT], types.Cboth)
		ch := ir.NewNameAt(pos, pkg.Lookup("changed"), typ)
		ch.Class, ch.Curfn = ir.PAUTO, fn
		ch.SetAddrtaken(creation&2 != 0)
		slot := ir.NewUintptr(pos, int64(creation>>2&1))
		capacity := ir.NewUintptr(pos, 0)
		if creation&8 != 0 {
			capacity = ir.InitExpr(ir.Nodes{ir.NewBlockStmt(pos, nil)}, capacity)
		}
		args := ir.Nodes{slot, ir.NewUintptr(pos, 1), capacity, ir.NewUintptr(pos, 0)}
		mk := ir.NewCallExpr(pos, ir.OCALLFUNC, makeChan.Nname, args)
		mk.GoDefer = creation&16 != 0
		decl := ir.NewAssignStmt(pos, ch, ir.NewConvExpr(pos, ir.OCONVNOP, typ, mk))
		decl.Def, ch.Defn = true, decl
		decl.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, ch)})
		handle := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], ch)
		if release&1 != 0 {
			handle.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, closeChan.Nname, ir.Nodes{handle, ir.NewBool(pos, release&2 != 0)})
		call.GoDefer = release&4 != 0
		if release&8 != 0 {
			call.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
		}
		fn.Body = ir.Nodes{decl, call}
		a := mutexAudit{fn: fn, fixed: true}
		valid := creation&31 == 0
		if a.channel(decl) != valid || a.channel(call) != (valid && release&15 == 0) {
			t.Fatalf("unexpected guarded channel verdict for make %#x close %#x", creation, release)
		}
	})
}

// Corrupt the lowered transfer independently of the source checker.
// Only a valid send can introduce a transfer point in the audit.
func TestSliceMessageAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.message", "message")
	elem := types.NewSlice(types.Types[types.TUINT16])
	target := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSendSlice"), types.NewSignature(nil, nil, nil))
	for _, mutation := range []string{"valid", "wrong direction", "second send", "different record", "escaped record", "width", "stack", "missing guard", "hidden effect", "no return"} {
		t.Run(mutation, func(t *testing.T) {
			dir := types.Csend
			if mutation == "wrong direction" {
				dir = types.Crecv
			}
			channel := types.NewChan(elem, dir)
			ch := ir.NewNameAt(pos, pkg.Lookup("ch"), channel)
			field := types.NewField(pos, ch.Sym(), channel)
			field.Nname = ch
			fn := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, []*types.Field{field}, nil))
			ch.Class, ch.Curfn = ir.PPARAM, fn
			handle := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], ch)
			p := ir.NewNameAt(pos, pkg.Lookup("data"), elem)
			rec := ir.NewNameAt(pos, pkg.Lookup("record"), types.NewStruct(nil))
			addr := ir.NewAddrExpr(pos, rec)
			def := ir.NewAssignStmt(pos, p, nil)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{handle, p, addr, ir.NewUintptr(pos, 2)})
			guard := ir.NewIfStmt(pos, call, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
			a := fixedAudit{
				viewCaller: fn,
				owners:     map[*ir.Name]frameOwner{p: {def: def}},
				defined:    map[*ir.Name]bool{p: true},
				storage:    map[*ir.Name]*ir.Name{p: rec},
				statements: map[ir.Node]ir.Node{def: fn, guard: fn},
			}
			switch mutation {
			case "second send":
				a.defined[p] = false
			case "different record":
				addr.X = ir.NewNameAt(pos, pkg.Lookup("other"), rec.Type())
			case "escaped record":
				rec.SetEsc(ir.EscHeap)
			case "width":
				call.Args[3] = ir.NewUintptr(pos, 1)
			case "stack":
				a.stackGrowth.Add(p)
			case "missing guard":
				delete(a.statements, guard)
			case "hidden effect":
				call.SetInit(ir.Nodes{def})
			case "no return":
				guard.Body = nil
			}
			before := a.defined[p]
			if ok := a.sliceMessage(call, guard, true); ok != (mutation == "valid") || a.defined[p] != before || (a.transfers[guard] == p) != ok {
				t.Fatalf("transfer accepted = %t, owner live = %t", ok, a.defined[p])
			}
		})
	}
}

func TestSliceReceiveFlags(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.receive", "receive")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("worker"), sig)
	target := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipReceiveSlice"), sig)
	flag := func(name string) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(name), types.Types[types.TBOOL])
		v.Class, v.Curfn = ir.PAUTO, fn
		v.SetAutoTemp(true)
		return v
	}
	for _, mutation := range []string{"valid", "aliased", "wrong guard", "no exit", "heap", "user flag", "missing status"} {
		t.Run(mutation, func(t *testing.T) {
			stop, ready := flag("stop"), flag("ready")
			args := ir.Nodes{ir.BlankNode, ir.BlankNode, ir.BlankNode, ir.NewAddrExpr(pos, stop), ir.NewAddrExpr(pos, ready)}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, args)
			guard := ir.NewIfStmt(pos, stop, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
			switch mutation {
			case "aliased":
				call.Args[4] = call.Args[3]
			case "wrong guard":
				guard.Cond = ready
			case "no exit":
				guard.Body = nil
			case "heap":
				ready.SetEsc(ir.EscHeap)
			case "user flag":
				stop.SetAutoTemp(false)
			case "missing status":
				call.Args = call.Args[:4]
			}
			if receivedSliceGuard(fn, call, guard) != (mutation == "valid") {
				t.Fatal("unexpected slice receive guard proof")
			}
		})
	}
}

// A successful wait can have moved the array before the sender wakes.
// A word case must not intercept that outcome, even in a mixed select.
func TestFrameSliceSelection(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.dispatch", "dispatch")
	word := types.Types[types.TUINT64]
	elem := types.NewSlice(types.Types[types.TUINT8])
	ptr := types.Types[types.TUNSAFEPTR]
	var fields []*types.Field
	channel := func(name string, elem *types.Type) *ir.Name {
		ch := ir.NewNameAt(pos, pkg.Lookup(name), types.NewChan(elem, types.Cboth))
		f := types.NewField(pos, ch.Sym(), ch.Type())
		f.Nname = ch
		fields = append(fields, f)
		return ch
	}
	w, a, b := channel("w", word), channel("a", elem), channel("b", elem)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, fields, nil))
	for _, ch := range []*ir.Name{w, a, b} {
		ch.Class, ch.Curfn = ir.PPARAM, fn
	}
	handle := func(ch *ir.Name) ir.Node { return ir.NewConvExpr(pos, ir.OCONVNOP, ptr, ch) }
	call := func(name string, args ...ir.Node) *ir.CallExpr {
		target := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), types.NewSignature(nil, nil, nil))
		return ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, args)
	}
	tag := ir.NewNameAt(pos, pkg.Lookup("tag"), types.Types[types.TINT])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), elem)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), elem)
	zero := ir.NewZero(pos, word)
	nilptr := ir.NewNilExpr(pos, ptr)
	reg := func(ch *ir.Name, i int64, payload ir.Node) ir.Node {
		return call("ownershipRegister", handle(ch), ir.NewInt(pos, i), ir.NewBool(pos, payload != nilptr), zero, payload)
	}
	offer := call("ownershipOfferSlice", handle(a), x, nilptr, zero)
	regs := ir.Nodes{reg(w, 0, nilptr), reg(a, 1, offer), reg(b, 2, nilptr)}
	for _, mutation := range []string{"valid", "wrong tag", "shadow", "missing default", "other owner", "other sender", "other receiver", "hidden send", "hidden receive", "before transfer", "missing arm", "compiled"} {
		t.Run(mutation, func(t *testing.T) {
			send := call("ownershipSendSlice", handle(a), x, nilptr, zero)
			recv := call("ownershipReceiveSlice", handle(b), nilptr, zero, nilptr, nilptr)
			ret := ir.NewReturnStmt(pos, nil)
			guard := ir.NewIfStmt(pos, send, ir.Nodes{ret}, nil)
			bind := ir.NewAssignStmt(pos, y, recv)
			record := ir.NewNameAt(pos, pkg.Lookup("record"), types.NewStruct(nil))
			reset := ir.NewAssignStmt(pos, record, nil)
			bind.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, y), reset})
			audit := fixedAudit{viewCaller: fn, storage: map[*ir.Name]*ir.Name{y: record}, records: map[*ir.Name]*ir.AssignStmt{record: reset}}
			sw := ir.NewSwitchStmt(pos, tag, []*ir.CaseClause{
				ir.NewCaseStmt(pos, ir.Nodes{ir.NewInt(pos, 0)}, ir.Nodes{ret}),
				ir.NewCaseStmt(pos, ir.Nodes{ir.NewInt(pos, 1)}, ir.Nodes{guard}),
				ir.NewCaseStmt(pos, nil, ir.Nodes{bind}),
			})
			switch mutation {
			case "wrong tag":
				sw.Tag = zero
			case "shadow":
				sw.Cases[0].List[0] = ir.NewInt(pos, 1)
			case "missing default":
				sw.Cases[2].List = ir.Nodes{ir.NewInt(pos, 2)}
			case "other owner":
				send.Args[1] = y
			case "other sender":
				send.Args[0] = handle(b)
			case "other receiver":
				recv.Args[0] = handle(a)
			case "hidden send":
				guard.SetInit(ir.Nodes{ret})
			case "hidden receive":
				bind.SetInit(ir.Nodes{ret})
			case "before transfer":
				sw.Cases[1].Body = ir.Nodes{ret, guard}
			case "missing arm":
				sw.Cases = sw.Cases[:2]
			case "compiled":
				sw.Compiled = ir.Nodes{ret}
			}
			if got := audit.frameSelection(regs, tag, ir.Nodes{sw}); got != (mutation == "valid") {
				t.Fatalf("frameSelection = %v", got)
			}
		})
	}
}
