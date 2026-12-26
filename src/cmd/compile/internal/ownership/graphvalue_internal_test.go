// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare a sequence of record copies and pointer stores with actual
// Go assignments. Back edges stay bound to the original inline field.
func FuzzClosedGraphCopy(f *testing.F) {
	initReleaseTestTypes()
	p := types.NewPkg("ownership.closed", "closed")
	pos := src.NoXPos
	value := types.NewField(pos, p.Lookup("value"), types.Types[types.TINT])
	elem := types.NewStruct([]*types.Field{value})
	item := types.NewField(pos, p.Lookup("item"), elem)
	link := types.NewField(pos, p.Lookup("link"), types.NewPtr(elem))
	typ := types.NewStruct([]*types.Field{item, link})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6})
	f.Add([]byte{1, 3, 5, 0, 6, 7, 4})
	f.Fuzz(func(t *testing.T, ops []byte) {
		type record struct {
			item int
			link *int
		}
		var model [4]*record
		var roots [4]graphValue
		literal := func(n int) graphValue {
			return graphValue{typ: value.Type, leaf: ir.NewInt(pos, int64(n))}
		}
		zero := ir.NewInt(pos, 0)
		for i := range roots {
			r := graphZero(zero, typ)
			x := graphZero(zero, elem)
			x.object.fields[value] = literal(i)
			r.object.fields[item] = x
			r.object.fields[link] = graphValue{typ: link.Type, object: x.object}
			roots[i] = r
			model[i] = &record{item: i}
			model[i].link = &model[i].item
		}
		for k, op := range ops {
			a, b := op>>2&3, op>>4&3
			r := roots[a].object.fields
			s := roots[b].object.fields
			switch op & 3 {
			case 0:
				copy := *model[b]
				model[a] = &copy
				roots[a] = roots[b].copied(nil)
			case 1:
				model[a].link = &model[b].item
				r[link] = graphValue{typ: link.Type, object: s[item].object}
			case 2:
				*model[a].link = k
				r[link].object.fields[value] = literal(k)
			case 3:
				model[a].item = k
				r[item].object.fields[value] = literal(k)
			}
			for i, m := range model {
				fields := roots[i].object.fields
				read := func(field *types.Field) int { return int(ir.Int64Val(fields[field].object.fields[value].leaf)) }
				if read(item) != m.item || read(link) != *m.link {
					t.Fatalf("step %d, root %d: got %d/%d, want %d/%d", k, i, read(item), read(link), m.item, *m.link)
				}
			}
		}
	})
}
