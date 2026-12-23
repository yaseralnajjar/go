// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A target is a place, possibly selected by earlier control flow.
// Resolve the address of each operand separately. Splitting the whole
// assignment would enumerate the product of unrelated decisions.
type recordTarget struct {
	place recordPlace
	test  *recordTest
	arms  [2]*recordTarget
}

func (b *recordBranch) target(v recordProjection, x ir.Node, store bool) *recordTarget {
	base, _ := recordStep(x)
	if base == nil {
		if name, ok := x.(*ir.Name); ok {
			return &recordTarget{place: recordPlace{root: name}}
		}
		return nil
	}
	test := v.choiceOperand(base)
	if test == nil {
		if store && !base.Type().IsPtr() && base.Op() != ir.ONAME {
			return b.inlineTarget(v, x)
		}
		p := v.place(x)
		if p.parent == nil {
			return nil
		}
		return &recordTarget{place: p}
	}
	b.budget--
	if b.budget < 0 {
		return nil
	}
	if v.choices == nil {
		v.choices = make(map[*recordTest]bool)
	}
	t := &recordTarget{test: test}
	for i := range t.arms {
		v.choices[test] = i == 0
		t.arms[i] = b.target(v, x, store)
		delete(v.choices, test)
		if t.arms[i] == nil {
			return nil
		}
	}
	if yes, no := t.arms[0], t.arms[1]; yes.test == nil && no.test == nil && yes.place == no.place {
		return yes
	}
	return t
}

// A value copy initially shares its inline descendants with the source.
// Give each written path its own identities before recording any stores.
// All arms use the same identities, so writes through pointer aliases
// meet at the same place. Only pointer links vary between arms. Copied
// prefixes still contain the original links until the join commits.
func (b *recordBranch) inlineTarget(v recordProjection, x ir.Node) *recordTarget {
	a, ok := v.address(x)
	if !ok || len(a.path) == 0 {
		return nil
	}
	parent := a.object
	if a.root != nil {
		parent = v.roots[a.root]
	}
	for i := len(a.path) - 1; i > 0; i-- {
		p := recordPlace{parent: parent, key: a.path[i]}
		child := v.inline[p]
		if child == nil {
			original := v.roots.get(p)
			if original == nil || original.choice != nil {
				return nil
			}
			b.budget -= 1 + len(original.fields) + len(original.children)
			if b.budget < 0 {
				return nil
			}
			child = original.snapshot()
			v.inline[p] = child
			b.note(p, x)
		}
		parent = child
	}
	return &recordTarget{place: recordPlace{parent: parent, key: a.path[0]}}
}

func selectRecord(test *recordTest, yes, no *localRecord) *localRecord {
	// A previous selection on the same test is already decided.
	if c := yes.choice; c != nil && c.test == test {
		yes = c.yes
	}
	if c := no.choice; c != nil && c.test == test {
		no = c.no
	}
	if yes == no {
		return yes
	}
	return &localRecord{choice: &recordChoice{test: test, yes: yes, no: no}}
}

func (t *recordTarget) load(v recordProjection) *localRecord {
	if t.test == nil {
		return v.value(t.place)
	}
	yes, no := t.arms[0].load(v), t.arms[1].load(v)
	if yes == nil || no == nil {
		return nil
	}
	return selectRecord(t.test, yes, no)
}

// An unselected address retains the value left by preceding stores,
// including writes through other names. Only the path to this address
// can affect the update. Charge each conditional link before building it.
type recordGuard struct {
	test *recordTest
	yes  bool
	prev *recordGuard
}

type recordWrite struct {
	target  *recordTarget
	next    *localRecord
	dst     ir.Node
	declare bool
}

func (b *recordBranch) store(v *recordProjection, w recordWrite, guard *recordGuard) bool {
	t := w.target
	if t.test != nil {
		for i, arm := range t.arms {
			g := recordGuard{t.test, i == 0, guard}
			w.target = arm
			if !b.store(v, w, &g) {
				return false
			}
		}
		return true
	}
	p := t.place
	old := v.value(p)
	if old == nil && (guard != nil || p.root == nil || !w.declare || p.root.Addrtaken()) {
		return false
	}
	next := w.next
	for ; guard != nil; guard = guard.prev {
		b.budget--
		if b.budget < 0 {
			return false
		}
		if guard.yes {
			next = selectRecord(guard.test, next, old)
		} else {
			next = selectRecord(guard.test, old, next)
		}
	}
	b.note(p, w.dst)
	v.writes[p] = next
	return true
}
