// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A direct make is the one-field case of an inline packet. The
// channel fixes both dimensions: no length word has to accompany
// the allocation. A zero-capacity slice needs a different encoding.
func slicePacket(m *ir.MakeExpr) *packetLayout {
	if m.Op() != ir.OMAKESLICE || !fixedSlice(m.Type()) || !scalar(m.Type().Elem()) {
		return nil
	}
	length, capacity, ok := fixedDimensions(m)
	if !ok {
		return nil
	}
	array := types.NewField(m.Pos(), typecheck.Lookup(".buffer"), types.NewArray(m.Type().Elem(), capacity))
	row := types.NewStruct([]*types.Field{array})
	types.CalcSize(row)
	return &packetLayout{ptr: types.NewPtr(row), array: array, length: length}
}

func (layout *packetLayout) matches(other *packetLayout) bool {
	return layout != nil && other != nil && layout.factory == other.factory && layout.length == other.length && types.Identical(layout.ptr, other.ptr)
}

func (layout *packetLayout) validSlice(t *types.Type) bool {
	row := layout.ptr.Elem()
	a := layout.array.Type
	return fixedSlice(t) && scalar(t.Elem()) && row.IsStruct() && row.NumFields() == 1 && row.Field(0) == layout.array &&
		a.IsArray() && types.Identical(t.Elem(), a.Elem()) && layout.length >= 0 && layout.length <= a.NumElem() &&
		validFixedSize(uint64(a.NumElem()), uint64(t.Elem().Size()))
}

// The send consumes the owner, even in a select. The declaration and
// the receive also need the owner name. All ordinary slice operations
// use the header whose lifetime is checked separately.
func (p *packetPlan) sliceUse(x *ir.Name, parent ir.Node) ir.Node {
	layout := p.owners[x]
	if layout == nil || layout.factory != nil || parent == x.Defn {
		return x
	}
	if in := p.inputs[x]; in != nil && parent == in.def {
		return x
	}
	switch parent.Op() {
	case ir.ODCL, ir.OSEND:
		return x
	}
	return p.headers[x]
}
