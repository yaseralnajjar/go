// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/ir"
	"cmd/internal/src"
	"testing"
)

func TestSurvivingMapRType(t *testing.T) {
	rt := ir.NewConvExpr(src.NoXPos, ir.OCONVNOP, nil, nil)
	idx := ir.NewIndexExpr(src.NoXPos, nil, nil)
	idx.RType = rt
	fn := &ir.Func{Body: ir.Nodes{idx}}
	if got := survivingMapRType(fn); got != nil {
		t.Fatal("unexpected report on an ordinary descriptor")
	}
	rt.SetOwnershipMapRType()
	if got := survivingMapRType(fn); got != rt {
		t.Fatal("missed hidden map descriptor")
	}
	idx.RType = nil
	if got := survivingMapRType(fn); got != nil {
		t.Fatal("descriptor survived removal")
	}
}
