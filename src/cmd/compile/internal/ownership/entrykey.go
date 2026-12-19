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
