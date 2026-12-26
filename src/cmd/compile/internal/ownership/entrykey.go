// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Each live key owns a distinct payload. A pin preserves the address
// of an inline payload when an insertion can move the slot array.
// A constant distinguishes one key from another only after conversion
// to the exact key type. A range variable has no such proof.
func entryKey(table *ir.Name, key ir.Node) constant.Value {
	if key == nil || key.Op() != ir.OLITERAL || len(key.Init()) != 0 || !types.Identical(table.Type().Key(), key.Type()) {
		return nil
	}
	t := key.Type()
	if t.IsInteger() && ir.IsConst(key, constant.Int) || t.IsString() && ir.IsConst(key, constant.String) || t.IsBoolean() && ir.IsConst(key, constant.Bool) {
		return key.Val()
	}
	return nil
}

// Several operands at one evaluation point can touch the same table.
// Record each separately, without enlarging every flowAccess. Only
// entry checks need this index. An unrecorded access covers all keys.
type entryOperand struct {
	point *flowPoint
	index int
}
type entryAccess struct {
	key    constant.Value
	insert bool // a store may grow the slot array even at another key
}

type entryKeys map[entryOperand]entryAccess

func (g *flowGraph) keyedAccess(p *flowPoint, use flowAccess, key ir.Node, insert bool) {
	i := len(p.uses)
	g.access(p, use)
	if g.keys != nil && len(p.uses) > i {
		if k := entryKey(use.root, key); k != nil {
			g.keys[entryOperand{p, i}] = entryAccess{k, insert}
		}
	}
}

func (keys entryKeys) conflict(p *flowPoint, table *ir.Name, key constant.Value, stable bool) bool {
	for i, u := range p.uses {
		if u.root != table || u.read {
			continue
		}
		if key != nil {
			other := keys[entryOperand{p, i}]
			if (!other.insert || stable) && other.key != nil && other.key.Kind() == key.Kind() && constant.Compare(key, token.NEQ, other.key) {
				continue
			}
		}
		return true
	}
	return false
}

// foldEntryKeys propagates constants into the key operands of dynamic
// maps of owners. Leave the original assignment and its effects in
// place. In particular, do not turn a dynamic map into a set of local
// owner slots by changing its keys before lowerOwnerMaps.
//
// Collect the operands before consulting the oracle and finish all
// queries before changing the body it describes.
func foldEntryKeys(fn *ir.Func) {
	var keys []*ir.Node
	ir.VisitList(fn.Body, func(n ir.Node) {
		var table ir.Node
		var key *ir.Node
		switch n := n.(type) {
		case *ir.IndexExpr:
			if n.Op() != ir.OINDEXMAP {
				return
			}
			table, key = n.X, &n.Index
		case *ir.CallExpr:
			if n.Op() != ir.ODELETE || len(n.Args) != 2 {
				return
			}
			table, key = n.Args[0], &n.Args[1]
		default:
			return
		}
		x, ok := (*key).(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
			return
		}
		t := table.Type()
		if t.IsMap() && pointer(t.Elem()) && (wordScalar(t.Key()) || t.Key().IsString()) && types.Identical(t.Key(), x.Type()) {
			keys = append(keys, key)
		}
	})
	if len(keys) == 0 {
		return
	}
	var writes ir.ReassignOracle
	writes.Init(fn)
	values := make(map[ir.Node]ir.Node)
	for _, key := range keys {
		x := *key
		if _, seen := values[x]; !seen {
			values[x] = writes.StaticValue(x)
		}
	}
	for _, key := range keys {
		x := *key
		v := values[x]
		if v != nil && v.Op() == ir.OLITERAL && len(v.Init()) == 0 && types.Identical(v.Type(), x.Type()) {
			*key = ir.NewBasicLit(x.Pos(), x.Type(), v.Val())
		}
	}
}
