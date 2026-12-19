// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Only the original allocation, passed in its original position to
// the checked target, may rely on the post-escape stack proof.
func FuzzCallTemp(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("calltemp.test", "calltemp")
	typ := types.Types[types.TINT]
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("G"), sig)
	for kind := range byte(3) {
		f.Add(kind, byte(0), byte(0))
		for bit := range 8 {
			f.Add(kind, byte(1<<bit), byte(3))
		}
	}
	f.Fuzz(func(t *testing.T, kind, change, index byte) {
		x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
		x.SetTypecheck(1)
		y := ir.NewNameAt(pos, pkg.Lookup("y"), typ)
		y.SetEsc(ir.EscNone)
		var arg, storage ir.Node
		switch kind % 3 {
		case 0:
			arg = ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(typ))
			storage = arg
		case 1:
			arg = ir.NewAddrExpr(pos, x)
			storage = x
		case 2:
			lit := ir.NewCompLitExpr(pos, ir.OARRAYLIT, types.NewArray(typ, 2), nil)
			lit.SetTypecheck(1)
			arg = ir.NewAddrExpr(pos, lit)
			storage = arg
		}
		storage.SetEsc(ir.EscNone)
		i := int(index % 8)
		args := make(ir.Nodes, 8)
		args[i] = arg
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		proof := ir.OwnershipCallTemp{Call: call, Target: fn, Index: i, Arg: arg, Storage: storage}
		if change&1 != 0 {
			storage.SetEsc(ir.EscHeap)
		}
		if change&2 != 0 {
			storage.SetEsc(ir.EscUnknown)
		}
		if change&4 != 0 {
			call.Fun = other.Nname
		}
		if change&8 != 0 {
			call.GoDefer = true
		}
		if change&16 != 0 {
			call.Args[i] = y
		}
		if change&32 != 0 {
			call.Args = call.Args[:i]
		}
		if change&64 != 0 {
			proof.Index = -1
		}
		if change&128 != 0 {
			if addr, ok := arg.(*ir.AddrExpr); ok {
				if addr.Op() == ir.OADDR {
					addr.X = y
				} else {
					addr.Prealloc = y
				}
			} else {
				proof.Storage = y
			}
		}
		if validCallTemp(proof) != (change == 0) {
			t.Fatalf("kind %d, change %#x, index %d", kind%3, change, i)
		}
	})
}

// Independently enumerate eager arguments up to the first barrier.
// A snapshot needs its own statement only if a later call or fault
// would otherwise pass it. Check the exact operand slots and order.
func FuzzCallTempOrder(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("temporder.test", "temporder")
	typ := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, nil))
	x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
	x.SetTypecheck(1)
	const (
		name byte = iota
		snapshot
		ordinary
		callInit
		faultInit
		division
		twoCalls
		partial
		zero
		hidden
		divideLoad
		nested
		indexCall
		kinds
	)
	f.Add([]byte{snapshot, ordinary, callInit, snapshot, name})
	f.Add([]byte{ordinary, snapshot, faultInit, division, twoCalls, callInit})
	f.Add([]byte{callInit, partial, snapshot, ordinary, name, twoCalls})
	f.Add([]byte{twoCalls, name, zero, hidden, snapshot})
	f.Add([]byte{division, snapshot, indexCall, twoCalls, nested})
	f.Add([]byte{ordinary, divideLoad, faultInit, partial})
	f.Add([]byte{indexCall, division, ordinary})
	f.Add([]byte{division, divideLoad, nested})
	f.Add([]byte{ordinary, division, partial})
	f.Add([]byte{division, name, division})
	f.Add([]byte{ordinary, twoCalls, name})
	f.Add([]byte{ordinary, twoCalls, partial})
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(len(data), 32)]
		args := make(ir.Nodes, len(data))
		// Map each argument to the slots the checker may have to
		// extract. Some arguments contain more than one call.
		slots := make([][]*ir.Node, len(data))
		late := make([][]*ir.Node, len(data))
		call := func() *ir.CallExpr {
			n := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			n.SetType(typ)
			return n
		}
		binary := func(op ir.Op, a, b ir.Node) *ir.BinaryExpr {
			n := ir.NewBinaryExpr(pos, op, a, b)
			n.SetType(typ)
			return n
		}
		for i, b := range data {
			switch k := b % kinds; k {
			case name:
				args[i] = x
			case snapshot, callInit, faultInit:
				tmp := ir.NewNameAt(pos, pkg.Lookup("tmp"), typ)
				tmp.Curfn, tmp.Class = fn, ir.PAUTO
				tmp.SetAutoTemp(true)
				tmp.SetTypecheck(1)
				as := ir.NewAssignStmt(pos, tmp, x)
				as.Def, tmp.Defn = true, as
				if k == callInit {
					as.Y = call()
				}
				if k == faultInit {
					as.Y = binary(ir.ODIV, x, x)
				}
				addr := ir.NewAddrExpr(pos, tmp)
				addr.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, tmp), as})
				args[i] = addr
				slots[i] = []*ir.Node{&as.Y}
			case ordinary:
				args[i] = call()
				slots[i] = []*ir.Node{&args[i]}
			case division:
				args[i] = binary(ir.ODIV, x, x)
				late[i] = []*ir.Node{&args[i]}
			case divideLoad:
				p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(typ))
				load := ir.NewStarExpr(pos, p)
				load.SetType(typ)
				n := binary(ir.OMOD, x, load)
				args[i] = n
				late[i] = []*ir.Node{&n.Y, &args[i]}
			case nested:
				n := binary(ir.ODIV, x, binary(ir.ODIV, x, x))
				args[i] = n
				late[i] = []*ir.Node{&n.Y, &args[i]}
			case indexCall:
				a := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(typ, 4))
				n := ir.NewIndexExpr(pos, a, call())
				n.SetType(typ)
				args[i] = n
				slots[i] = []*ir.Node{&n.Index}
				late[i] = []*ir.Node{&args[i]}
			case twoCalls:
				n := binary(ir.OADD, call(), call())
				args[i] = n
				slots[i] = []*ir.Node{&n.X, &n.Y}
			case partial:
				// Encounter a call before failing on the right child.
				bad := call()
				bad.GoDefer = true
				args[i] = binary(ir.OADD, call(), bad)
			case zero:
				n := ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(typ))
				n.SetType(types.NewPtr(typ))
				args[i] = n
			case hidden:
				n := call()
				n.SetInit(ir.Nodes{ir.NewAssignStmt(pos, x, x)})
				args[i] = n
			}
		}
		stop := 0
		fresh := false
		for stop < len(data) {
			k := data[stop] % kinds
			if k == partial || k == hidden {
				break
			}
			fresh = fresh || k == snapshot || k == callInit || k == faultInit || k == zero
			stop++
		}
		// All ordinary faults follow the last eager operation.
		// A barrier leaves every ordinary fault in the call.
		var delayed []*ir.Node
		if stop == len(data) {
			for _, s := range late {
				delayed = append(delayed, s...)
			}
		}
		// A scalar return and a parallel assignment must agree. Both
		// require a complete plan. Simple checks with no calls can stay
		// together unless a guard needs a computed input.
		var scalarWant []*ir.Node
		if !fresh && len(delayed) > 0 {
			for _, s := range slots {
				scalarWant = append(scalarWant, s...)
			}
			if len(scalarWant) > 0 || slices.ContainsFunc(data, func(b byte) bool { return b%kinds == divideLoad || b%kinds == nested }) {
				scalarWant = append(scalarWant, delayed...)
			}
		}
		lhs := make(ir.Nodes, len(args))
		for i := range lhs {
			lhs[i] = x
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, args)
		ret := ir.NewReturnStmt(pos, args)
		for _, stmt := range (ir.Nodes{as, ret}) {
			if got := scalarOperandsInOrder(stmt); !slices.Equal(got, scalarWant) {
				t.Fatalf("%v operands %v: got %v, want %v", stmt.Op(), data, got, scalarWant)
			}
		}
		if len(lhs) > 0 {
			lhs[0] = ir.NewStarExpr(pos, x)
			if got := scalarOperandsInOrder(as); len(got) != 0 {
				t.Fatalf("staged across indirect store: %v", data)
			}
		}
		if len(delayed) == 0 {
			for stop > 0 {
				if data[stop-1]%kinds != snapshot && len(slots[stop-1]) != 0 {
					break
				}
				stop--
			}
		}
		var want []*ir.Node
		if fresh || len(delayed) > 0 {
			for _, s := range slots[:stop] {
				want = append(want, s...)
			}
			want = append(want, delayed...)
		}
		// A factory with only scalar inputs needs all calls in the
		// verified prefix, even if no subsequent operation can trap.
		if !slices.ContainsFunc(args, func(n ir.Node) bool { return !scalar(n.Type()) }) {
			params := make([]*types.Field, len(args))
			for i, arg := range args {
				params[i] = types.NewField(pos, nil, arg.Type())
			}
			result := types.NewField(pos, nil, types.NewPtr(typ))
			factory := ir.NewFunc(pos, pos, pkg.Lookup("factory"), types.NewSignature(nil, params, []*types.Field{result}))
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, factory.Nname, args)
			var expected []*ir.Node
			for _, group := range slots[:stop] {
				expected = append(expected, group...)
			}
			expected = append(expected, delayed...)
			if got := tempOperands(fn, call); !slices.Equal(got, expected) {
				t.Fatalf("factory operands %v: got %v, want %v", data, got, expected)
			}
		}
		outer := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		if got := tempOperands(fn, outer); !slices.Equal(got, want) {
			t.Fatalf("operands %v: got %v, want %v", data, got, want)
		}
	})
}
