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

// Check both the local observation and the exported effect. A cycle is
// not a source of panic information. Its exits determine the observation.
func TestPanicOrigins(t *testing.T) {
	initReleaseTestTypes()
	for _, tc := range []struct {
		name           string
		exits          []panicOrigin
		want           byte
		match, message bool
	}{
		{"empty", nil, faultUnknown, false, false},
		{"same", []panicOrigin{{fault: faultDivide}, {fault: faultDivide}}, faultDivide, true, true},
		{"different", []panicOrigin{{fault: faultDivide}, {fault: faultShift}}, faultRuntime, true, false},
		{"unknown", []panicOrigin{{fault: faultDivide}, {}}, faultUnknown, false, false},
		{"payload", []panicOrigin{{fault: faultDivide}, {payload: types.Types[types.TINT]}}, faultUnknown, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := new(ir.Func), new(ir.Func)
			edge := ir.NewReturnStmt(src.NoXPos, nil)
			signals := unwindPlan{a: edge, b: edge}
			pkg := ir.NewPackage(true)
			for fn := range signals {
				saveSummary(pkg, fn, ir.OwnershipSummary{Unwinds: true})
			}
			p := panicObservations{escaping: map[*ir.Func][]panicOrigin{
				a: {{callee: b}},
				b: append([]panicOrigin{{callee: a}}, tc.exits...),
			}}
			p.summarize(pkg, signals)
			for fn := range signals {
				if k := pkg.OwnershipSummaries[fn].RuntimeFault; k != tc.want {
					t.Fatalf("got fault %d, want %d", k, tc.want)
				}
				input := []panicOrigin{{callee: fn}}
				test := &recoveryAssertion{target: types.ErrorType}
				if got, ok := p.resolve(test, input); ok != tc.match || ok && !got.matches {
					t.Errorf("assertion: %+v, %v", got, ok)
				}
				test.messages = map[ir.Node]bool{edge: true}
				if got, ok := p.resolve(test, input); ok != tc.message || ok && got.message != faultMessages[tc.want] {
					t.Errorf("message: %+v, %v", got, ok)
				}
			}
		})
	}
}
