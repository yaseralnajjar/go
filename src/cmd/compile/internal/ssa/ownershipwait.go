// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

import (
	"path/filepath"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// ownershipWaitLeaf recognizes the private specialization of a channel wait
// queue method. These queues only link statically allocated sudogs. Keep the
// normal barriers unless all pointer writes come from the expected method
// and the wrapper has no remaining calls.
func ownershipWaitLeaf(f *Func) bool {
	var method, file string
	switch f.Name {
	case "ownershipWaitPut":
		method, file = "(*waitq).enqueue", "chan.go"
	case "ownershipWaitTake":
		method, file = "(*waitq).dequeue", "chan.go"
	case "ownershipWaitRemove":
		method, file = "(*waitq).dequeueSudoG", "select.go"
	default:
		return false
	}
	fn := f.fe.Func()
	if base.Ctxt.Pkgpath != "runtime" || !base.Flag.Std || fn == nil || fn.Sym() == nil || fn.Sym().Linkname != "" ||
		fn.Pragma&(ir.Nosplit|ir.Noinline) != ir.Nosplit|ir.Noinline ||
		filepath.Base(base.Ctxt.PosTable.Pos(fn.Pos()).Filename()) != "ownership_handoff_linux_amd64.go" {
		return false
	}
	for _, param := range fn.Type().Params() {
		if param.Type.IsPtr() && !param.Type.Elem().NotInHeap() {
			return false
		}
	}
	// Verify where both operands of every pointer store come from. A
	// loaded link is static by induction: only static nodes enter these
	// queues, and the only writable slots are their four native links.
	proven := make(map[*Value]bool)
	var static func(*Value) bool
	static = func(v *Value) bool {
		if !v.Type.IsPtr() {
			return false
		}
		if ok, seen := proven[v]; seen {
			return ok
		}
		proven[v] = false // an unproved cycle is ineligible
		ok := false
		switch v.Op {
		case OpArg, OpArgIntReg:
			t := v.Type.Elem()
			ok = t.NotInHeap() && (runtimeWaitType(t, "ownershipNativeChannel") || runtimeWaitType(t, "ownershipWaitNode"))
		case OpNilCheck:
			ok = static(v.Args[0])
		case OpPhi:
			ok = len(v.Args) != 0 && !slices.ContainsFunc(v.Args, func(arg *Value) bool { return !static(arg) })
		case OpOffPtr:
			p := v.Args[0]
			ok = static(p) && nativeWaitField(p.Type.Elem(), v.AuxInt, v.Type.Elem())
		case OpLoad:
			ok = runtimeWaitType(v.Type.Elem(), "sudog") && static(v.Args[0])
		}
		proven[v] = ok
		return ok
	}
	var writes int
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op.IsCall() {
				return false
			}
			switch v.Op {
			case OpStore, OpMove, OpZero:
				t := v.Aux.(*types.Type)
				if !t.HasPointers() {
					continue
				}
				if v.Op != OpStore || !t.IsPtr() || !runtimeWaitType(t.Elem(), "sudog") ||
					!static(v.Args[0]) || v.Args[1].Op != OpConstNil && !static(v.Args[1]) {
					return false
				}
				pos := base.Ctxt.InnermostPos(v.Pos)
				index := pos.Base().InliningIndex()
				tree := &base.Ctxt.InlTree
				if index < 0 || tree.Parent(index) >= 0 || tree.InlinedFuncName(index) != method ||
					filepath.Base(pos.Filename()) != file {
					return false
				}
				writes++
			}
		}
	}
	return writes != 0
}

func runtimeWaitType(t *types.Type, name string) bool {
	return t.Sym() != nil && t.Sym().Pkg == types.LocalPkg && t.Sym().Name == name
}

// Recognize actual struct fields using the target's computed layout. SSA
// may have folded the offset of the wrapped hchan or sudog into the access.
func nativeWaitField(base *types.Type, offset int64, target *types.Type) bool {
	if !base.IsStruct() || offset < 0 {
		return false
	}
	for _, f := range base.Fields() {
		if f.Sym == nil {
			continue
		}
		name := f.Sym.Name
		if runtimeWaitType(base, "ownershipNativeChannel") && name == "channel" && runtimeWaitType(f.Type, "hchan") ||
			runtimeWaitType(base, "ownershipWaitNode") && name == "link" && runtimeWaitType(f.Type, "sudog") {
			return offset == f.Offset && target == f.Type || nativeWaitField(f.Type, offset-f.Offset, target)
		}
		if f.Offset != offset || target != f.Type {
			continue
		}
		return runtimeWaitType(base, "hchan") && (name == "sendq" || name == "recvq") ||
			runtimeWaitType(base, "waitq") && (name == "first" || name == "last") ||
			runtimeWaitType(base, "sudog") && (name == "next" || name == "prev")
	}
	return false
}
