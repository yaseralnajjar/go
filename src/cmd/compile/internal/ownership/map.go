// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// ScalarMapType reports whether the map has copyable keys and single-word or empty
// values. None of the checked representations reads a runtime descriptor.
func ScalarMapType(t *types.Type) bool {
	return t.IsMap() && mapKey(t.Key()) && wordValue(t.Elem())
}

// Packed keys must compare equal precisely when their words match.
// PackWord omits padding and masks each field. IsReflexive excludes
// floating-point leaves, including negative zero and NaN.
func mapKey(t *types.Type) bool {
	return wordScalar(t) || t.IsString() || aggregateWord(t) && types.IsReflexive(t)
}

// BorrowableMapType reports whether a caller can lend the table to a
// checked function. A pointer key is an identity, never a source of
// pointers. Each insertion needs a proof extending to the owner.
func BorrowableMapType(t *types.Type) bool {
	return ScalarMapType(t) || identityMap(t)
}

func identityMap(t *types.Type) bool {
	return t.IsMap() && !t.HasShape() && pointer(t.Key()) && t.Key().Elem().Size() > 0 && wordValue(t.Elem())
}

func localMapType(t *types.Type) bool {
	if identityMap(t) {
		return true
	}
	if t.IsMap() && !t.HasShape() && mapKey(t.Key()) && pointer(t.Elem()) {
		return validOwnedBytes(t.Elem().Elem().Size())
	}
	if !ScalarMapType(t) {
		return false
	}
	return !t.HasShape() || t.IsShape() || t.Sym() == nil &&
		(!t.Key().HasShape() || t.Key().IsShape() || aggregateWord(t.Key())) &&
		(!t.Elem().HasShape() || t.Elem().IsShape() || aggregateWord(t.Elem()))
}

// A shaped map carries its type descriptor in the hidden dictionary. The
// map operations need only the scalar representations. Discard the metadata
// operand once we prove it reads this local's own, immutable dictionary slot.
func (c *checker) mapMetadata(p ir.Node, rtype *ir.Node) {
	m, ok := p.(*ir.Name)
	if !ok || !m.Type().HasShape() {
		return
	}
	if m.DictIndex == 0 {
		reject(p, "missing local map dictionary index")
		return
	}
	rt := *rtype
	if rt != nil && !ir.Any(rt, func(n ir.Node) bool { return len(n.Init()) != 0 }) &&
		c.mapDictSlot(rt, int64(m.DictIndex)-1) {
		*rtype = nil
		return
	}
	reject(p, "unsupported local map type descriptor")
}

func (c *checker) mapDictSlot(rt ir.Node, slot int64) bool {
	conv, ok := rt.(*ir.ConvExpr)
	if !ok || !conv.OwnershipMapRType() {
		return false
	}
	return c.dictionaryBase(conv.X, slot) != nil
}

// A typed nil can be wrapped in explicit, representation-preserving
// conversions. Never discard an initializer while recognizing one.
func nilMapValue(v ir.Node) bool {
	for v != nil && len(v.Init()) == 0 {
		if ir.IsNil(v) {
			return true
		}
		conv, ok := v.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OCONVNOP || !conv.Type().IsMap() {
			break
		}
		v = conv.X
	}
	return false
}

// A defining make creates a distinct map on every entry to its block.
// All operations and borrows use its defining name. The header stays local.
func (c *checker) makeLocalMap(as *ir.AssignStmt, allowOwner bool) {
	p, ok := as.X.(*ir.Name)
	if !ok || !allowOwner || !localMapType(p.Type()) || p.Class != ir.PAUTO || p.Curfn != c.fn ||
		p.IsClosureVar() || p.Addrtaken() || c.live[p] != 0 || p.Defn != as && p.Defn != nil {
		reject(as, "map requires a fresh local make with supported key and value types")
		return
	}
	if BorrowableMapType(p.Type()) && (as.Y == nil || nilMapValue(as.Y)) {
		as.Y = nil
		c.declare(p)
		c.registerNilMap(p)
		return
	}
	mk, made := as.Y.(*ir.MakeExpr)
	if p.Defn != as || !made || mk.Op() != ir.OMAKEMAP || len(mk.Init()) != 0 || mk.Len == nil || len(mk.Len.Init()) != 0 || !mk.Len.Type().IsInteger() {
		reject(as, "map requires a fresh local make with supported key and value types")
		return
	}
	// A map hint does not constrain its length. Evaluate it exactly once
	// before initializing our private storage, including any side effects.
	if !ir.IsZero(mk.Len) {
		c.value(mk.Len)
		eval := typecheck.Stmt(ir.NewAssignStmt(mk.Len.Pos(), ir.BlankNode, mk.Len))
		as.PtrInit().Append(eval)
		mk.Len = ir.NewInt(mk.Len.Pos(), 0)
	}
	c.mapMetadata(p, &mk.RType)
	c.declare(p)
	if !p.Type().Key().IsBoolean() || p.Type().Elem().IsPtr() {
		c.heap = append(c.heap, p)
	}
	c.registerMap(p)
}

func (c *checker) registerNilMap(p *ir.Name) {
	pkg := typecheck.Target
	if pkg.OwnershipNilMaps == nil {
		pkg.OwnershipNilMaps = make(map[*ir.Name]bool)
	}
	pkg.OwnershipNilMaps[p] = true
	c.registerMap(p)
}

// A nil local can be cleared or have a key deleted. A store would
// panic, and an indirect write may include an insertion.
func (c *checker) mapStore(idx *ir.IndexExpr) {
	m := idx.X
	if p, ok := m.(*ir.Name); ok && identityMap(p.Type()) {
		c.effects.keyStores = append(c.effects.keyStores, keyStore{p, idx.Index})
	}
	if p, ok := m.(*ir.Name); ok && typecheck.Target.OwnershipNilMaps[p] {
		reject(p, "cannot store into a nil map")
		return
	}
	c.mapMutation(m)
}

func (c *checker) registerMap(p *ir.Name) {
	pkg := typecheck.Target
	if pkg.OwnershipMaps == nil {
		pkg.OwnershipMaps = make(map[*ir.Func][]*ir.Name)
	}
	pkg.OwnershipMaps[c.fn] = append(pkg.OwnershipMaps[c.fn], p)
}

func (c *checker) localMap(v ir.Node) {
	p, ok := v.(*ir.Name)
	if ok && p.Curfn == c.fn && !p.IsClosureVar() && localMapType(p.Type()) {
		if p.Class == ir.PAUTO && c.live[p] > 0 || p.Class == ir.PPARAM && c.live[p] == -1 && BorrowableMapType(p.Type()) {
			return
		}
	}
	reject(v, "expected an initialized local map")
}

func (c *checker) mapIndex(idx *ir.IndexExpr) {
	if len(idx.Init()) != 0 {
		reject(idx, "unsupported map index initializer")
		return
	}
	c.localMap(idx.X)
	c.mapMetadata(idx.X, &idx.RType)
	c.checkMapKey(idx.X, idx.Index)
}

// A map loan is always attached to one named, unaliased parameter
// in a synchronous function. The caller retains the release obligation.
func mapFormal(fn *ir.Func, f *types.Field) *ir.Name {
	p, ok := f.Nname.(*ir.Name)
	if !ok || p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || p.IsClosureVar() ||
		!BorrowableMapType(f.Type) || !localMapType(f.Type) || !types.Identical(p.Type(), f.Type) ||
		!borrowFormal(f) || fn.Type().Recv() != nil {
		return nil
	}
	return p
}

// A map parameter lends the table for this call only. A callee never
// registers the backing storage for cleanup. Write effects determine
// whether another argument may borrow the same table. A registered
// recovery literal becomes a direct entry after lifting its captures.
// Only its explicit parameters can borrow a map.
func (c *checker) mapParameter(f *types.Field) {
	p := mapFormal(c.fn, f)
	if p == nil ||
		c.fn.OClosure != nil && (!c.handlers.entries[c.fn] || len(c.fn.ClosureVars) != 0) {
		reject(c.fn, "expected a named map parameter")
		return
	}
	c.registerMap(p)
	c.live[p] = -1
}

func (c *checker) mapArgument(call *ir.CallExpr, fn *ir.Func, i int, deferred bool) loan {
	arg := call.Args[i]
	sig := fn.Type()
	if call.GoDefer || directTarget(call) != fn || sig.Recv() != nil ||
		i >= sig.NumParams() || !BorrowableMapType(sig.Param(i).Type) {
		reject(arg, "map requires a synchronous direct call")
		return loan{}
	}
	p, ok := arg.(*ir.Name)
	if nilMapValue(arg) {
		// Use a separate loan for each nil literal. No storage needs
		// initialization because walk substitutes the zero descriptor.
		p = typecheck.TempAt(arg.Pos(), c.fn, arg.Type())
		call.Args[i] = p
		c.registerNilMap(p)
	} else {
		if !ok || !BorrowableMapType(p.Type()) || !types.Identical(p.Type(), sig.Param(i).Type) {
			reject(arg, "expected a direct map argument")
			return loan{}
		}
		c.localMap(p)
		if deferred && c.live[p] != 1 && c.live[p] != -1 {
			reject(arg, "deferred map borrow must outlive the function body")
			return loan{}
		}
	}
	pkg := typecheck.Target
	if pkg.OwnershipMapArgs == nil {
		pkg.OwnershipMapArgs = make(map[*ir.CallExpr][]ir.OwnershipMapArg)
	}
	pkg.OwnershipMapArgs[call] = append(pkg.OwnershipMapArgs[call], ir.OwnershipMapArg{Target: fn.Nname, Map: p, Index: i})
	return whole(p)
}

// ValidMapArgument checks that ordering preserved the exact call edge
// used to infer the map's write effects. A map argument must still be
// the original name, even when another operand has the same layout.
func ValidMapArgument(fn *ir.Func, call *ir.CallExpr, arg ir.OwnershipMapArg) bool {
	i, p := arg.Index, arg.Map
	if p == nil || p.Curfn != fn || p.IsClosureVar() || p.Addrtaken() || p.Class != ir.PAUTO && p.Class != ir.PPARAM ||
		call.GoDefer || arg.Target == nil || call.Fun != arg.Target || directTarget(call) == nil ||
		i < 0 || i >= len(call.Args) || call.Args[i] != p {
		return false
	}
	sig := arg.Target.Type()
	return sig.Recv() == nil && i < sig.NumParams() && BorrowableMapType(p.Type()) &&
		types.Identical(p.Type(), sig.Param(i).Type) && validRetainedArgs(call, arg)
}
