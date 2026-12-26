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
		{"and", `
b0: entry
	goto b6 b4
b1: fail
	unwind
	goto
b2:
	return
	goto
b3:
	end t4
	~r0 = copy q
	goto b2
b4:
	end t4
	goto b5
b5:
	~r0 = copy p
	goto b2
b6:
	t4 = load *p+0 !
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
	t4 = alloc
	t5 = load *s+0
	store *t4+0 t5 weak
	t6 = copy s
	t6 = copy t4 maybe
	store *t6+0 p weak
	~r0 = copy t6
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
