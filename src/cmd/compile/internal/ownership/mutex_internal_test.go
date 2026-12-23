// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The oracle executes a lock protocol on two variables. Compare it with
// the compiler's structural check, keeping the association of each
// record with its lock fixed even when an entire lock pair disappears.
func FuzzMutexGuards(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("ownership.guards", "guards")
	types.LocalPkg = pkg
	syncPkg := types.NewPkg("sync", "sync")
	mutex := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, syncPkg.Lookup("RWMutex")))
	word := types.Types[types.TINT]
	mutex.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, syncPkg.Lookup("state"), word)}))
	global := func(name string, typ *types.Type) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		v.Class = ir.PEXTERN
		v.SetTypecheck(1)
		return v
	}
	locks := [2]*ir.Name{global("mu", mutex), global("other", mutex)}
	data := [2]*ir.Name{global("x", word), global("y", word)}
	guards := make(map[*ir.Name][]ir.OwnershipGuard)
	record := types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("field"), word)})
	types.CalcSize(record)
	records := [2]*ir.Name{global("left", record), global("right", record)}
	for i, v := range records {
		guards[data[i]] = []ir.OwnershipGuard{whole(data[i]).guard(locks[i])}
		guards[v] = []ir.OwnershipGuard{whole(v).guard(locks[i])}
	}
	snapshot := ir.NewNameAt(pos, pkg.Lookup("snapshot"), record)
	snapshot.Class = ir.PAUTO
	local := ir.NewNameAt(pos, pkg.Lookup("local"), word)
	local.Class = ir.PAUTO
	lit := ir.NewBasicLit(pos, word, constant.MakeInt64(1))
	cond := ir.NewBasicLit(pos, types.Types[types.TBOOL], constant.MakeBool(true))
	sig := types.NewSignature(nil, nil, nil)
	// The low bits choose acquire, release, or an access. Bit 3
	// selects the second variable. Bit 4 corrupts the generated IR.
	// Bit 5 copies a whole record under the same lock. Bit 6 adds a
	// parallel read, with bit 7 selecting a conflicting guard for it.
	for _, seed := range [][]byte{
		{}, {0, 4, 5, 2}, {1, 4, 3}, {8, 13, 10}, {0, 12, 2}, {1, 5, 3}, {4}, {5}, {0, 4}, {4, 2}, {0, 4, 3}, {0, 4, 10},
		{0, 6, 2}, {1, 7, 3}, {0, 6, 15, 2}, {0, 5, 2, 1, 4, 3}, {0, 4, 2, 4}, {0, 4, 0, 2, 2},
		{0, 8, 13, 10, 5, 2}, {1, 8, 13, 10, 4, 3}, {0, 9, 13, 11, 2}, {8, 0, 5, 2, 10}, {0, 8, 2, 10}, {0, 8, 5, 10, 2},
		{0, 37, 36, 2}, {1, 36, 3}, {1, 37, 3}, {0, 44, 2}, {0, 53, 2},
		{0, 68, 2}, {1, 100, 3}, {0, 103, 2}, {0, 196, 2}, {0, 8, 237, 10, 2},
		{16, 5, 2}, {0, 5, 18}, {0, 20, 2}, {1, 22, 3},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 48 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), sig)
		want := true
		// The verified order permits only lock 0 followed by lock 1.
		var held [2]bool
		var readers [2]bool
		nested := false
		for _, op := range ops {
			i := int(op >> 3 & 1)
			v := data[i]
			var n ir.Node
			switch op & 7 {
			case 0, 1:
				want = want && !held[i] && (i == 1 || !held[1])
				nested = nested || held[0] || held[1]
				read := op&1 != 0
				held[i], readers[i] = true, read
				name := "Lock"
				if read {
					name = "RLock"
				}
				n = testMutexCall(locks[i], name)
			case 2, 3:
				reader := op&1 != 0
				want = want && held[i] && (i == 1 || !held[1]) && readers[i] == reader
				held[i] = false
				name := "Unlock"
				if reader {
					name = "RUnlock"
				}
				n = testMutexCall(locks[i], name)
			default:
				write := op&1 != 0
				want = want && held[i] && (i == 1 || !held[1]) && (!write || !readers[i])
				dst, src := local, ir.Node(lit)
				if op&32 != 0 {
					v, dst, src = records[i], snapshot, snapshot
				}
				if write {
					n = ir.NewAssignStmt(pos, v, src)
				} else {
					n = ir.NewAssignStmt(pos, dst, v)
				}
				if op&64 != 0 {
					// The second operand reads under the very same innermost lock.
					// Holding both locks does not license a cross-guard access.
					j := i ^ int(op>>7)
					want = want && i == j
					as := n.(*ir.AssignStmt)
					n = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{as.X, local}, ir.Nodes{as.Y, data[j]})
				}
				if op&2 != 0 {
					n = ir.NewIfStmt(pos, cond, nil, ir.Nodes{n})
				}
			}
			if op&16 != 0 {
				want = false
				if c, ok := n.(*ir.CallExpr); ok {
					// Keep the apparent operation but replace the selected method.
					sel := c.Fun.(*ir.SelectorExpr)
					sel.Selection.Nname = testMutexCall(locks[i], "Other").Fun.(*ir.SelectorExpr).Selection.Nname
				} else {
					// An extra statement before the access can change lock state.
					n.(ir.InitNode).SetInit(ir.Nodes{testMutexCall(locks[i], "Unlock")})
				}
			}
			fn.Body = append(fn.Body, n)
		}
		want = want && !held[0] && !held[1]
		if got := verifyMutexes(fn, guards, nil); got != (want && !nested) {
			t.Fatalf("operations %v without lock ranks: valid = %v, want %v", ops, got, want && !nested)
		}
		ranks := map[*ir.Name]int{locks[0]: 1, locks[1]: 2}
		if got := verifyMutexes(fn, guards, ranks); got != want {
			t.Fatalf("operations %v: valid = %v, want %v", ops, got, want)
		}
		if len(guards) != 4 {
			t.Fatal("changed guard count")
		}
		for i, v := range records {
			for _, x := range []*ir.Name{v, data[i]} {
				if len(guards[x]) != 1 || guards[x][0] != whole(x).guard(locks[i]) {
					t.Fatal("changed inferred guards")
				}
			}
		}
	})
}

// Compare all directed graphs on four locks with an independent
// transitive closure, including self-edges and disconnected cycles.
func TestMutexOrder(t *testing.T) {
	const n = 4
	var locks [n]ir.Name
	for mask := 0; mask < 1<<(n*n); mask++ {
		var path [n][n]bool
		var edges []lockEdge
		for i := range n {
			for j := range n {
				if mask&(1<<(i*n+j)) != 0 {
					path[i][j] = true
					edges = append(edges, lockEdge{&locks[i], &locks[j], &locks[j]})
				}
			}
		}
		for k := range n {
			for i := range n {
				for j := range n {
					path[i][j] = path[i][j] || path[i][k] && path[k][j]
				}
			}
		}
		cycle := false
		for i := range n {
			cycle = cycle || path[i][i]
		}
		ranks, bad := lockRanks(edges)
		if cycle != (bad != nil) {
			t.Fatalf("graph %#x: rejection = %v, cycle = %v", mask, bad != nil, cycle)
		}
		if cycle {
			continue
		}
		for _, e := range edges {
			if ranks[e.outer] == 0 || ranks[e.inner] <= ranks[e.outer] {
				t.Fatalf("graph %#x: inconsistent ranks", mask)
			}
		}
	}
}

// The same order may be observed in many functions. Repeated edges
// must not change the ranks or consume the compiler's call stack.
func TestMutexOrderChain(t *testing.T) {
	locks := make([]ir.Name, 4096)
	edges := make([]lockEdge, 0, 2*len(locks))
	for i := len(locks) - 1; i > 0; i-- {
		edge := lockEdge{&locks[i-1], &locks[i], &locks[i]}
		edges = append(edges, edge, edge)
	}
	ranks, bad := lockRanks(edges)
	if bad != nil || ranks[&locks[len(locks)-1]] != len(locks) {
		t.Fatal("lost a repeated lock dependency")
	}
	edges = append(edges, lockEdge{&locks[len(locks)-1], &locks[0], &locks[0]})
	if _, bad := lockRanks(edges); bad == nil {
		t.Fatal("missed a long cycle")
	}
}

// Enumerate every possible byte key independently of indexIntervals.
// Neither an earlier bounds annotation nor a mask that discards all
// bits may hide a read guarded by a different lock.
func TestGuardedIndices(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("ownership.indices", "indices")
	types.LocalPkg = pkg
	keyType := types.Types[types.TUINT8]
	key := ir.NewNameAt(pos, pkg.Lookup("key"), keyType)
	key.Class = ir.PEXTERN
	mu := ir.NewNameAt(pos, pkg.Lookup("mu"), types.Types[types.TINT])
	mu.Class = ir.PEXTERN
	other := ir.NewNameAt(pos, pkg.Lookup("other"), mu.Type())
	other.Class = ir.PEXTERN
	for _, length := range []int64{1, 3, 4, 7, 16} {
		array := types.NewArray(keyType, length)
		types.CalcSize(array)
		table := ir.NewNameAt(pos, pkg.Lookup("table"), array)
		table.Class = ir.PAUTO
		for mask := range 256 {
			fits := true
			for i := range 256 {
				if int64(i&mask) >= length {
					fits = false
					break
				}
			}
			lit := ir.NewBasicLit(pos, keyType, constant.MakeInt64(int64(mask)))
			and := ir.NewBinaryExpr(pos, ir.OAND, key, lit)
			and.SetType(keyType)
			at := ir.NewIndexExpr(pos, table, and)
			at.SetType(keyType)
			at.SetBounded(true)
			for _, guard := range []*ir.Name{mu, other} {
				a := newMutexAudit(map[*ir.Name][]ir.OwnershipGuard{key: {whole(key).guard(guard)}})
				got := a.place(mu, at, true) == table
				if got != (fits && guard == mu) || got && a.uses[key] != -1 {
					t.Fatalf("length %d, mask %d, guard %v: admitted %t, key reads %d", length, mask, guard, got, -a.uses[key])
				}
			}
		}
	}
}

func testMutexCall(lock *ir.Name, op string) *ir.CallExpr {
	pos := src.NoXPos
	ptr := types.NewPtr(lock.Type())
	syncPkg := lock.Type().Sym().Pkg
	method := types.NewField(pos, types.LocalPkg.Lookup(op), types.NewSignature(types.NewField(pos, nil, ptr), nil, nil))
	method.Nname = ir.NewFunc(pos, pos, syncPkg.Lookup("(*RWMutex)."+op), method.Type).Nname
	sel := ir.NewSelectorExpr(pos, ir.OMETHEXPR, ir.TypeNode(ptr), method.Sym)
	sel.Selection = method
	addr := ir.NewAddrExpr(pos, lock)
	addr.SetType(ptr)
	return ir.NewCallExpr(pos, ir.OCALLFUNC, sel, ir.Nodes{addr})
}

// Enumerate individual bytes independently of the interval intersection
// algorithm. Columns of four two-byte records model indexed field loads.
// A fixed audit must never grant access to a gap or extend its input.
func TestGuardBytes(t *testing.T) {
	initReleaseTestTypes()
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	types.LocalPkg = types.NewPkg("ownership.regions", "regions")
	global := func(name string) *ir.Name {
		v := ir.NewNameAt(src.NoXPos, types.LocalPkg.Lookup(name), types.Types[types.TUINT64])
		v.Class = ir.PEXTERN
		return v
	}
	x, left, right := global("data"), global("left"), global("right")
	var regions []loan
	for lo := int64(0); lo < 8; lo++ {
		for hi := lo + 1; hi <= 8; hi++ {
			regions = append(regions, loan{root: x, lo: lo, hi: hi})
		}
	}
	for col := int64(0); col < 2; col++ {
		regions = append(regions, loan{root: x, lo: col, hi: col + 7, OwnershipPattern: ir.OwnershipPattern{Width: 1, Stride: 2}, ranged: true})
	}
	bytes := func(l loan) byte {
		var mask byte
		for i := l.lo; i < l.hi; i++ {
			if l.Stride == 0 || (i-l.lo)%int64(l.Stride) < int64(l.Width) {
				mask |= 1 << i
			}
		}
		return mask
	}
	for _, p := range regions {
		for _, q := range regions {
			a := newMutexAudit(nil)
			if !a.access(left, p) {
				t.Fatal("first guard rejected")
			}
			fixed := newMutexAudit(a.guards)
			if !fixed.access(left, p) || fixed.access(right, q) || fixed.access(left, q) && bytes(q)&^bytes(p) != 0 || len(a.guards[x]) != 1 {
				t.Fatalf("changed fixed guard %08b for %08b", bytes(p), bytes(q))
			}
			if got, want := a.access(right, q), bytes(p)&bytes(q) == 0; got != want {
				t.Fatalf("guards %08b and %08b: got %t, want %t", bytes(p), bytes(q), got, want)
			}
		}
	}
}
