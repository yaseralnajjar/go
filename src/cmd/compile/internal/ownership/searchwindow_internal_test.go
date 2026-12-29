// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Join two concrete executions at the same program point. Every
// admitted access must be safe for both original strings, including
// failed searches, distinct needles and hits at either boundary.
func FuzzSearchWindow(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("search.window", "window")
	pos := src.NoXPos
	fn := ir.NewFunc(pos, pos, pkg.Lookup("test"), types.NewSignature(nil, nil, nil))
	fn.Dcl = []*ir.Name{}
	text := fn.NewLocal(pos, pkg.Lookup("s"), types.Types[types.TSTRING])
	x := fn.NewLocal(pos, pkg.Lookup("i"), types.Types[types.TINT])
	w := searchWindow{&reachingValues{fn: fn}, text}
	zero, one := ir.NewInt(pos, 0), ir.NewInt(pos, 1)
	zero.SetType(x.Type())
	one.SetType(x.Type())
	next := ir.NewBinaryExpr(pos, ir.OADD, x, one)
	next.SetType(x.Type())
	found := ir.NewBinaryExpr(pos, ir.OGE, x, zero)
	more := ir.NewBinaryExpr(pos, ir.ONE, next, ir.NewUnaryExpr(pos, ir.OLEN, text))
	middle := ir.NewSliceExpr(pos, ir.OSLICESTR, text, one, x, nil)
	path := func(s string, c byte) searchPath {
		state := searchPath{x: {endpoint: true, index: true, match: int(c) + 1}}
		i := strings.IndexByte(s, c)
		state = w.branch(state, found, i >= 0)
		if len(s) > 0 {
			first := ir.NewIndexExpr(pos, text, zero)
			state = w.branch(state, ir.NewBinaryExpr(pos, ir.OEQ, first, ir.NewInt(pos, int64(s[0]))), true)
		}
		return w.branch(state, more, i+1 != len(s))
	}
	f.Add("a!", byte('!'), "a!b", byte('!'))
	f.Add("", byte(0), "a", byte('!'))
	f.Add("!", byte('!'), "a!", byte('!'))
	f.Add("a!b", byte('!'), "a!c", byte('!'))
	f.Fuzz(func(t *testing.T, a string, b byte, c string, d byte) {
		facts := path(a, b)
		facts.join(path(c, d), false)
		for _, sample := range []struct {
			s      string
			needle byte
		}{{a, b}, {c, d}} {
			s := sample.s
			i := strings.IndexByte(s, sample.needle)
			for _, v := range []struct {
				node  ir.Node
				value int
			}{{zero, 0}, {one, 1}, {x, i}, {next, i + 1}} {
				r := w.position(facts, v.node)
				n := v.value
				if r.nonnegative && n < 0 || r.positive && n <= 0 || r.index && n >= len(s) || r.endpoint && n > len(s) || r.room && n >= len(s)-1 {
					t.Fatalf("length %d, value %d violates %+v", len(s), n, r)
				}
			}
			if w.covers(facts, middle) && (i < 1 || i > len(s)) {
				t.Fatalf("invalid slice [1:%d] of length %d", i, len(s))
			}
		}
	})
}

func TestByteMatchSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("match.summary", "summary")
	for _, tc := range []struct {
		name, wire string
		valid      bool
	}{
		{"byte", "\x02\x01\x02", true},
		{"missing", "", false},
		{"zero", "\x00\x01\x02", false},
		{"outside", "\x03\x01\x02", false},
		{"wrong type", "\x01\x01\x02", false},
		{"inclusive", "\x02\x01\x00", false},
		{"overlong", "\x82\x00\x01\x02", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, pkg.Lookup("s"), types.Types[types.TSTRING]), types.NewField(pos, pkg.Lookup("c"), types.Types[types.TUINT8])}, []*types.Field{types.NewField(pos, nil, types.Types[types.TINT])})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Search"), sig)
			err := ReadSummary(strings.NewReader(matchMagic+tc.wire+trailer(2, 0, []byte{0})), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.valid || ok != tc.valid || ok && (fact.Length == nil || fact.Length.MatchByte != 2 || !fact.Length.Strict) {
				t.Fatalf("summary %+v: %v", fact, err)
			}
		})
	}
}
