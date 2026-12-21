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

// Propagate possible empty inputs forward independently of the proof.
// Every reachable zero-length header must block the optimization. Nil
// may be filtered only by an unconditional early return.
func FuzzBufferParams(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("buffer.test", "buffer")
	typ := types.NewSlice(types.Types[types.TUINT8])
	f.Add([]byte{1, 0, 0, 2, 1, 1, 0, 2, 2})
	f.Add([]byte{4, 0, 0, 8, 1, 0, 16, 2, 1})
	f.Add([]byte{3, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := len(data) / 3
		if n == 0 || n > 16 {
			return
		}
		plan := interfacePlan{entries: make(map[*ir.Func]*interfaceEntry)}
		m := ir.NewPackage(true)
		names := make([]*ir.Name, n)
		for i := range n {
			field := types.NewField(pos, pkg.Lookup("b"), typ)
			fn := ir.NewFunc(pos, pos, pkg.LookupNum("read", i), types.NewSignature(nil, []*types.Field{field}, nil))
			fn.DeclareParams(true)
			x := fn.Dcl[0]
			names[i] = x
			code := data[i*3]
			if code&1 != 0 {
				cond := ir.NewBinaryExpr(pos, ir.OEQ, x, ir.NewNilExpr(pos, typ))
				fn.Body = append(fn.Body, ir.NewIfStmt(pos, cond, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil))
			}
			if code&2 != 0 {
				fn.Body = append(fn.Body, ir.NewAssignStmt(pos, x, ir.NewNilExpr(pos, typ)))
			}
			m.Funcs = append(m.Funcs, fn)
		}
		bad := make([]bool, n)
		in := make([][]int, n)
		for i, fn := range m.Funcs {
			code := data[3*i]
			e := &interfaceEntry{params: make([]*interfaceParam, 1)}
			plan.entries[fn] = e
			call := func(arg ir.Node) {
				e.calls = append(e.calls, ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{arg}))
			}
			bad[i] = code&2 != 0
			switch code >> 2 & 3 {
			case 0:
				call(ir.NewNilExpr(pos, typ))
				bad[i] = bad[i] || code&1 == 0
			case 1:
				call(ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, 0), ir.NewInt(pos, 5)))
				bad[i] = true
			default:
				call(ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, 7), nil))
			}
			for _, edge := range data[3*i+1 : 3*i+3] {
				if edge != 0 {
					j := (int(edge) - 1) % n
					call(names[j])
					in[i] = append(in[i], j)
				}
			}
		}
		for range n {
			for i, deps := range in {
				for _, j := range deps {
					bad[i] = bad[i] || bad[j]
				}
			}
		}
		proved := plan.bufferParams(m)
		for i, x := range names {
			if bad[i] && proved[x] || len(in[i]) == 0 && !bad[i] && !proved[x] {
				t.Fatalf("inputs %x slot %d: bad=%t proved=%t", data, i, bad[i], proved[x])
			}
		}
	})
}
