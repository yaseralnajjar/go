// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"cmd/compile/internal/abi"
	"cmd/compile/internal/base"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"slices"
)

// This file makes objects members of families, so that cycles of them are freed. See
// ownfamily.go in package runtime.
//
// A path is a field of a type that says to which object an object of this type belongs.
// A function that makes an object with paths calls ownjoin before anybody else can see
// the object. From then on the runtime sees each store into it.
//
// It is always safe to do this for any field. A path that is of no use costs time.

// joinCalls are the functions that make their first argument a member.
var joinCalls = []string{"runtime.ownjoin", "runtime.ownjoinlate"}

// isContainer reports whether the runtime can have made the new memory at v a member.
func isContainer(v *Value) bool {
	if !reflectdata.HasOwnPaths() {
		return false
	}
	// The first argument is the type of the elements.
	if t := v.Args[0].Args[0]; t.Op == OpAddr {
		if sym, ok := t.Aux.(*obj.LSym); ok && sym.TypeInfo() != nil {
			typ := sym.TypeInfo().Type.(*types.Type)
			if typ.IsPtr() && base.Ctxt.Pkgpath == "internal/runtime/maps" {
				return true // a directory, see joinDirectory there
			}
			single := typ.IsStruct() && isSameCall(v.Args[0].Aux, "runtime.newobject")
			return !single && reflectdata.IsContainerElem(typ)
		}
	}
	return true
}

// joinFamilies inserts the calls of ownjoin.
func (c *claimer) joinFamilies() {
	if !reflectdata.HasOwnPaths() {
		return
	}
	type object struct {
		v     *Value
		paths []int64
		weak  uint64
	}
	var objects []object
	for _, b := range c.f.Blocks {
		for _, v := range b.Values {
			if isNewMemory(v) && isSameCall(v.Args[0].Aux, "runtime.newobject") && v.Type.IsPtr() {
				if paths, weak, member := reflectdata.OwnPathsOf(v.Type.Elem()); member {
					objects = append(objects, object{v, paths, weak})
				}
			}
		}
	}
	joins := map[*Value]bool{}
	for _, x := range objects {
		joins[x.v] = true
	}
	for _, x := range objects {
		c.join(x.v, x.paths, x.weak, joins)
	}
}

// join inserts the call for the new object v, whose paths are at the given offsets. It
// should come after as many of the stores into v as possible. For weak, see
// reflectdata.OwnPathsOf. joins has all objects that join in this function.
func (c *claimer) join(v *Value, paths []int64, weak uint64, joins map[*Value]bool) {
	// The memory operations of the function in their order.
	next := map[*Value]*Value{}
	for _, b := range c.f.Blocks {
		for _, u := range b.Values {
			if u.Op == OpPhi {
				continue
			}
			if u.Op == OpSelectN && u.Type.IsMemory() {
				next[u.Args[0]] = u
			} else if mem := u.MemoryArg(); mem != nil && (u.Type.IsMemory() || u.Type.IsTuple() || u.Type.IsResults()) {
				next[mem] = u
			}
		}
	}

	part := func(ptr *Value) bool {
		base, _, _ := slotBase(ptr)
		return base == v
	}
	// All values that are computed from v can have its address, such as a CondSelect.
	from := map[*Value]bool{v: true}
	for changed := true; changed; {
		changed = false
		for _, b := range c.f.Blocks {
			for _, u := range b.Values {
				if from[u] || u.Op == OpLoad || isCall(u) || u.Type.IsMemory() || u.Type.IsBoolean() || u.Type.IsFlags() {
					continue
				}
				if slices.ContainsFunc(u.Args, func(a *Value) bool { return from[a] }) {
					from[u] = true
					changed = true
				}
			}
		}
	}
	published := func(u *Value) bool {
		switch u.Op {
		case OpStore:
			// Also if it is into v itself. A later load can get it from there.
			return from[u.Args[1]]
		case OpMove, OpZero, OpVarDef, OpVarLive:
			return false
		}
		return slices.ContainsFunc(u.Args, func(a *Value) bool { return !a.Type.IsMemory() && from[a] })
	}
	// The results of a call that are in memory have to be read before the next call.
	inMemory := func(u *Value) bool {
		return isCall(u) && !isTailCall(u) && slices.ContainsFunc(u.Aux.(*AuxCall).ABIInfo().OutParams(), func(p abi.ABIParamAssignment) bool {
			return len(p.Registers) == 0 && p.Type.Size() != 0
		})
	}
	// started reports whether v is the closure of a go statement. Only the new goroutine has
	// it, so nothing refers back to it.
	started := func() (found bool) {
		for _, b := range c.f.Blocks {
			for _, u := range b.Values {
				if u.Op == OpStaticCall && isSameCall(u.Aux, "runtime.newproc") && part(u.Args[0]) {
					found = true
				} else if (u.Op != OpOffPtr || !part(u)) && published(u) {
					return false
				}
			}
		}
		return found
	}
	if started() {
		return
	}

	unset := slices.Clone(paths)
	write := func(ptr *Value, size int64) {
		if base, off, exact := slotBase(ptr); base == v && exact {
			unset = slices.DeleteFunc(unset, func(path int64) bool { return off <= path && path < off+size })
		}
	}

	mem := next[v.Args[0]]
	b := v.Block
	for u := mem; u != nil; u = next[u] {
		if u.Op == OpSelectN {
			mem = u
			continue
		}
		if u.Block != b {
			if b.Kind != BlockPlain || u.Block != b.Succs[0].b || len(u.Block.Preds) != 1 {
				break
			}
			b = u.Block
		}
		if published(u) || inMemory(u) {
			break
		}
		if (u.Op == OpStore || u.Op == OpMove || u.Op == OpZero) && isOutgoing(u.Args[0]) {
			break // no other call can come before the one that has this argument
		}
		switch u.Op {
		case OpStore:
			write(u.Args[0], u.Aux.(*types.Type).Size())
		case OpMove:
			write(u.Args[0], u.AuxInt)
		}
		if u.Type.IsMemory() {
			mem = u
		}
	}
	if c.f.pass.debug > 0 {
		c.f.Warnl(v.Pos, "claims: %v joins, paths %v, not set %v, weak %#x", v.Type.Elem(), paths, unset, weak)
	}

	bits := uint64(0)
	for _, path := range paths {
		bits |= 1 << (path / int64(types.PtrSize))
	}
	pos := v.Pos.WithNotStmt()
	fn := "ownjoin"
	args := []*Value{v, c.f.ConstInt64(types.Types[types.TUINTPTR], int64(bits)), c.f.ConstInt64(types.Types[types.TUINTPTR], int64(weak))}
	// An object that joins itself must not be known to the runtime before.
	if path, to := late(v, unset, mem, next); to != nil && !joins[to] {
		fn = "ownjoinlate"
		args = append(args, mem.Block.NewValue1I(pos, OpOffPtr, types.Types[types.TUNSAFEPTR].PtrTo(), path, v), to)
	}
	joined := wbcall(pos, mem.Block, c.f.fe.Syslook(fn), c.sp, mem, args...)
	for _, b := range c.f.Blocks {
		for _, u := range b.Values {
			for i, a := range u.Args {
				if a == mem && u != joined.Args[0] {
					u.SetArg(i, joined)
				}
			}
		}
		for i, a := range b.ControlValues() {
			if a == mem {
				b.ReplaceControl(i, joined)
			}
		}
	}
}

// late looks for one of the given paths of the new object v that the function sets
// directly after it has published v, which is after mem. It returns the offset of the
// path, and a pointer into the object to which it is going to refer, if that is known
// before.
//
// Others can have a claim on the object when the path is set, such as the neighbors of a
// new element of a list. The runtime would not know that they belong to the same family.
func late(v *Value, paths []int64, mem *Value, next map[*Value]*Value) (path int64, to *Value) {
	after := map[*Value]bool{}
	var known func(a *Value, depth int) bool
	known = func(a *Value, depth int) bool {
		if a.Block != mem.Block || a.Op == OpPhi {
			return true
		}
		if a.Type.IsMemory() {
			return !after[a]
		}
		if depth == 0 {
			return false
		}
		for _, b := range a.Args {
			if !known(b, depth-1) {
				return false
			}
		}
		return true
	}
	for u := next[mem]; u != nil && u.Block == mem.Block; u = next[u] {
		if u.Op != OpStore {
			break // anybody could look at v
		}
		after[u] = true
		if base, off, exact := slotBase(u.Args[0]); base == v && exact && slices.Contains(paths, off) {
			if to, _, _ := slotBase(u.Args[1]); to.Op != OpConstNil && known(to, 8) {
				return off, to
			}
			break
		}
	}
	return 0, nil
}
