// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssagen

import (
	"testing"

	"cmd/compile/internal/ssa"
)

func TestOwnershipAlignLoop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		align bool
	}{
		{"rotated", true}, {"fallthrough", false}, {"profile", false}, {"cold", false},
		{"conditional", false}, {"entry", false}, {"bodyCall", false}, {"testCall", false},
		{"long", false}, {"missingExit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := new(ssa.Func)
			body := &ssa.Block{Func: f, Kind: ssa.BlockPlain, Hotness: ssa.HotInitialNotFlowIn}
			test := &ssa.Block{Func: f, Kind: ssa.BlockIf}
			other := &ssa.Block{Func: f, Kind: ssa.BlockPlain}
			body.AddEdgeTo(test)
			test.AddEdgeTo(body)
			test.AddEdgeTo(other)
			call := &ssa.Value{Op: ssa.OpAMD64CALLstatic}
			switch tc.name {
			case "fallthrough":
				body.Hotness = ssa.HotInitial
			case "profile":
				body.Hotness = ssa.HotPgoInitialNotFLowIn
			case "cold":
				body.Hotness = ssa.HotNot
			case "conditional":
				body.Kind = ssa.BlockIf
				body.AddEdgeTo(other)
			case "entry":
				other.AddEdgeTo(body)
			case "bodyCall":
				body.Values = []*ssa.Value{call}
			case "testCall":
				test.Values = []*ssa.Value{call}
			case "long":
				body.Preds = nil
				other.AddEdgeTo(body)
			case "missingExit":
				test.Succs = test.Succs[:1]
			}
			if got := ownershipAlignLoop(body); got != tc.align {
				t.Fatalf("align = %t, want %t", got, tc.align)
			}
		})
	}
}
