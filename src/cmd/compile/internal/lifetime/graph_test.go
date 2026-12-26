// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import "testing"

// TestGraph compares the graphs of the functions in testdata/forms.go.
// The differential test covers the meaning of other forms.
func TestGraph(t *testing.T) {
	p := analyze(load(t))
	graphs := make(map[string]string)
	for _, r := range p.order {
		if r.failed == nil {
			graphs[r.fn.Sym().Name] = r.solved.Graph.String()
		} else {
			graphs[r.fn.Sym().Name] = r.failed.why
		}
	}
	for _, test := range []struct{ fn, want string }{
		// The condition is a bool, which is assigned in two places.
		{"and", `
b0: entry
	goto b6 b7
b1: fail
	unwind
	goto
b2:
	return
	goto
b3:
	~r0 = copy q
	goto b2
b4:
	goto b5
b5:
	~r0 = copy p
	goto b2
b6:
	t5 = load *p+0 !
	end t5
	goto b8
b7:
	goto b8
b8:
	goto b3 b4
`},
		// The call runs both on return and after a panic.
		{"cleanup", `
b0: entry
	t2 = defer f weak
	call f !
	goto b2
b1: fail
	goto b6
b2:
	goto b3
b3:
	dispatch b4 b5
b4:
	call t2 !
	goto b3
b5:
	return
	goto
b6:
	dispatch b7 b8
b7:
	call t2 !
	goto b6
b8:
	goto b9 b10
b9:
	unwind
	goto
b10:
	return
	goto
`},
		{"grow", `
b0: entry
	check !
	t5 = alloc
	t6 = load *s+0
	store *t5+0 t6 weak
	t7 = copy s
	t7 = copy t5 maybe
	store *t7+0 p weak
	.autotmp_3 = copy t7
	end t5 t6 t7
	~r0 = copy .autotmp_3
	goto b2
b1: fail
	unwind
	goto
b2:
	return
	goto
`},
		{"overFunc-range1", "\ndefer in the body of a range over a function"},
	} {
		if got := "\n" + graphs[test.fn]; got != test.want {
			t.Errorf("%s: got\n%s\nwant\n%s", test.fn, got, test.want)
		}
	}
}
