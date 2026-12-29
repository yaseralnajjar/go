// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package p

import "unsafe"
import "dep"

// These functions are compiled together with the random program, which
// declares node, outer, name, coin and small functions such as invoke.

// TestGraph has listings of the graphs of the following functions.

func and(p, q *node) *node {
	if p != nil && p.next != nil {
		return q
	}
	return p
}

func cleanup(f func()) {
	defer f()
	f()
}

func grow(s []*node, p *node) []*node {
	return append(s, p)
}

// The deferred call runs when overFunc returns, not the loop body.
func overFunc(seq func(yield func(int) bool), f func()) {
	for range seq {
		defer f()
	}
}

// The differential test runs the following functions like random ones.
// They are reduced from random functions that it found to have wrong
// plans.

// The new value of r refers to the old one.
func randomOverwrite(p, q *node) (r, s *node) {
	s = q
	defer func() { r.v = 1 }()
	for coin {
		x := &node{next: s, other: r}
		r = x
		_ = x
	}
	return
}

// When the solver visits the go statement again, q is already shared but
// has new contents.
func randomCapture(p, q *node) (r *node) {
	for coin {
		x := new(node)
		x.next = x
		q.v = 1
		q = x
		x.v = 1
	}
	for coin {
		go func() { _ = q.v }() // go
	}
	p = q
	return
}

// The variable p outlives the function because the node in it does, which is
// part of the result, and not only the other way around.
func randomInRing(p, q *node) (r *node) {
	p = new(node)
	p.any = func() *node { return p }
	return &node{next: p}
}

// The value is read before the key replaces it.
func randomKeyFirst(p, q *node) (r *node) {
	x := any(new(node))
	s := []any{x, nil}
	x = nil
	var y any
	for s[0], y = range s {
		break
	}
	r, _ = y.(*node)
	return
}

// The result that nobody uses refers to a part of the other one.
func randomUnusedPart(p, q *node) (r *node) {
	_, x := valueAndNode(q)
	if coin {
		_, x = valueAndNode(p)
	}
	return x.next
}

func valueAndNode(q *node) (*int, *node) {
	x := &node{next: q}
	return &x.v, x
}

// The analysis does not tell the fields of w apart, so that a copy of one may
// become the owner of x.
func randomWideField(p, q *node) (r *node) {
	var w wide
	x := new(node)
	w.tail.p = x
	x = nil
	q.v = w.tail.p.v
	return q
}

// The variable s outlives the function on one path only. On the others
// its contents end with it.
func randomOutlive(p, q *node) (r *node) {
	if !coin {
		var s node
		_ = s
		for q != nil {
			if coin {
				return &s
			}
			f := func() { r = p }
			invoke(f)
			q.next = new(node)
		}
		s.next = new(node)
	}
	r.v = 1
	return
}

// The result of wrap refers to q through a node that a closure creates.
func randomWrap(p, q *node) (r *node) {
	r = wrap(new(node))
	if coin {
		_ = r.other.v
	}
	return
}

func wrap(q *node) (r *node) {
	f := func() { r = &node{next: new(node), other: q} }
	invoke(f)
	return
}

// The result of ring refers to itself.
func randomRing(p, q *node) (r *node) {
	x := ring()
	r = &node{next: q, other: x.next}
	return
}

func ring() *node {
	n := new(node)
	n.next = n
	return n
}

// The parameters may be the same.
func randomAliased(p, q *node) (r *node) {
	p.next = nil
	q.next = global
	m := p.next
	z := new(node)
	m.next = z
	return
}

func randomCalleeWrites(p, q *node) (r *node) {
	p.next = nil
	setNext(p)
	m := p.next
	z := new(node)
	m.next = z
	return
}

func setNext(p *node) { p.next = global }

// The parameter p may be the node that relink changes.
func randomMeddled(p, q *node) (r *node) {
	p.next = nil
	relink()
	m := p.next
	z := new(node)
	m.next = z
	return
}

func relink() { global.next = global }

// Each result of twins refers to the other, and one to x.
func randomCyclicResults(p, q *node) (r *node) {
	x := new(node)
	a, b := twins(x)
	_ = b
	r = a
	return
}

// Only one result of partners refers to x, and only on one path.
func randomPartlyShared(p, q *node) (r *node) {
	x := new(node)
	a, c := partners(x)
	_ = a
	r = c
	return
}

func partners(x *node) (r, s *node) {
	a := new(node)
	c := a
	if coin {
		c = &node{other: x}
	}
	return a, c
}

// The compiled function reads x after the call.
func randomReturnOrder(p, q *node) (r, s *node) {
	var x *node
	y := new(node)
	return x, replace(&x, y)
}

func replace(pp **node, v *node) *node { *pp = v; return nil }

func randomArgumentOrder(p, q *node) (r *node) {
	x := &node{next: q}
	y := new(node)
	return first(x.next, x.link(y))
}

func first(p, q *node) *node { return p }

// The literal gets the value that q.next has after the call.
func randomLiteralOrder(p, q *node) (r *node) {
	return first(&node{next: q.next}, replace(&q.next, p))
}

// The key of the new element is the old value of k.
func randomKeyBefore(p, q *node, m map[string]*node) (r *node) {
	k := q.str
	k, m[k] = "x", p
	return m[k]
}

// If the type assertion fails, p.next has already changed.
func randomAssertion(p, q *node, s any) (r *node) {
	p.next, r = new(node), s.(*node)
	return
}

// Here the type assertion comes first, because the other assignment could
// change its operand.
func randomAssertionFirst(p, q *node) (r *node) {
	p.next, r = new(node), q.any.(*node)
	return
}

// The map has the new element even if q is nil.
func randomInsertion(p, q *node, m map[string]*node) (r *node) {
	m["xy"], r = q.next, new(node)
	return
}

// A deferred call can see the results.
func randomAssertionResult(p, q *node, s any) (r, t *node) {
	defer func() { recover() }()
	return q, s.(*node)
}

// The result is x if the other operand is empty.
func randomConcat(p, q *node) (r *node, s string) {
	x := string([]byte(p.str))
	s = x + q.str
	return
}

func randomConcatAssign(p, q *node) (r *node, s string) {
	s = string([]byte(p.str))
	s += q.str
	return
}

// A store to one element leaves the other alone.
func randomElement(p, q *node) (r *node) {
	var a [2]*node
	a[0] = new(node)
	e := &a[1]
	*e = new(node)
	return a[0]
}

func randomElementField(p, q *node) (r *node) {
	var n node
	n.pair[0] = new(node)
	e := &n.pair[1]
	*e = q
	return n.pair[0]
}

func randomMethodValue(p, q *node) (r *node) {
	x := new(node)
	f := x.expose
	f(nil)
	return
}

func randomMethodValuePassed(p, q *node) (r *node) {
	x := new(node)
	apply(x.expose, nil)
	return
}

// Others already have the function that the callee is given.
func randomPublicFunction(p, q *node) (r *node) {
	x, y := new(node), new(node)
	f := func(q *node) *node { x.next = q; return x }
	hook = f
	apply(f, y)
	return x.next
}

// The function that bind returns publishes nothing, but it gives x away.
func randomReturnedClosure(p, q *node) (r *node) {
	x := new(node)
	return bind(p, x)(nil)
}

func randomPublisher(p, q *node) (r *node) {
	x := new(node)
	publisher(x)()
	return
}

func publisher(x *node) func() { return func() { global = x } }

// The function that returns a plain function, or puts one into a new node, has
// to say that its result is not nil. Outlines do, but other packages have none.
func randomReturnedFunction(p, q *node) (r *node) {
	x, f := &node{}, forget
	if coin {
		f = publicist()
	}
	f(x)
	return nil
}

func publicist() func(*node) *node { return publish }

func randomFunctionInside(p, q *node) (r *node) {
	x, y := &node{}, &node{fun: forget}
	if coin {
		y = agent()
	}
	y.fun(x)
	return nil
}

func agent() *node { return &node{fun: publish} }

// The loop uses the map after m has given it up.
func randomMapRange(p, q *node) (r *node) {
	m := map[string]*node{"k": p, "xy": q}
	for range m {
		_ = m["k"]
		m = nil
	}
	return
}

// The elements come from the old array, even if there is a new one.
func randomAppendSelf(p, q *node) (r *node) {
	s := append([]*node(nil), p)
	t := append(s, s...)
	return t[1]
}

// The assignment ends the owner of the node, but the new value is the same node.
func randomSameValue(p, q *node) (r *node) {
	x := new(node)
	x = same(x)
	x.v = 1
	return
}

// The nodes are in a list, but one of them is also in the result.
func randomInResult(p, q *node) (r *node) {
	for coin {
		x := new(node)
		x.next = q
		q = x
	}
	return &node{next: p, other: q.next}
}

// If undecided panics, x may refer to the new node, or may be shared. The
// analysis does not tell these cases apart, and has no plan for the node.
func randomUndecided(p, q *node) (r *node) {
	x := undecided(global)
	x.v = 1
	return
}

func undecided(q *node) (r *node) {
	x := new(node)
	r = x
	x.v = 1
	x = q
	hook = func(p *node) *node { x = p; return p }
	x.v = 1
	return
}

// As far as the analysis knows, the second element of the literal may replace
// the new node. In fact only the assignment does, and until then the hidden
// slot has the node of the previous iteration.
func randomHiddenSlot(p, q *node) (r *node) {
	for range 3 {
		a := [2]*node{new(node), global}
		a[0] = r
	}
	return
}

// The function is responsible for the first result of double, which is also
// the second.
func randomDouble(p, q *node) (r *node) {
	q, _ = double()
	return
}

func double() (r, s *node) {
	x := new(node)
	return x, x
}

// The result of takeNext is new, but another object was responsible for it.
func randomTaken(p, q *node) (r *node) {
	x := takeNext()
	x.v = 1
	return
}

func takeNext() *node {
	x := &node{next: new(node)}
	return x.next
}

// The result of loop refers to itself through another node.
func randomLoop(p, q *node) (r *node) {
	x := loop()
	x.v = 1
	return
}

func loop() *node {
	a, b := new(node), new(node)
	a.next, b.next = b, a
	return b.next
}

// Only the callee knows whether the result is new.
func randomMixed(p, q *node) (r *node) {
	x := either(p)
	x.v = 1
	return
}

// The slice clears the variable that is responsible for x.
func randomClear(p, q *node) (r *node) {
	var a [2]*node
	a[0] = new(node)
	r = a[0]
	s := a[:]
	clear(s)
	return
}

// The bytes may be the storage of x.
func randomInPlace(p, q *node) (r *node, s string) {
	x := "x" + p.str
	b := []byte(x)
	r = &node{str: x}
	x = ""
	s = string(b)
	return
}

func randomInPlaceRange(p, q *node) (r *node) {
	x := "x" + p.str
	for _, c := range []byte(x) {
		_ = c
		if x == q.str {
			return
		}
		x = q.str
	}
	return
}

// The bytes end before the string that may be the same storage is used.
func randomInPlaceText(p, q *node) (r *node, t []byte) {
	b := []byte(p.str + "x")
	switch string(b) {
	case "x", "kx":
		b = nil
	}
	return p, b
}

// The lookup gets a copy of k, which is not the variable.
func randomStructKey(p, q *node) (r *node, s string) {
	m := map[name]*node{name{"k"}: p}
	k := name{q.str + "x"}
	r = m[k]
	s = k.s
	return
}

// The function gets o.node, not o.
func randomPromoted(p, q *node) (r *node) {
	o := outer{node: new(node)}
	r = (*outer).self(&o, nil)
	o.node = nil
	r.v = 1
	return
}

func randomPromotedValue(p, q *node) (r *node) {
	o := outer{node: new(node)}
	f := (*outer).self
	r = applyOuter(f, &o, nil)
	o.node = nil
	r.v = 1
	return
}

func randomDereferenced(p, q *node) (r *node) {
	n := node{next: new(node)}
	r = (*node).first(&n, nil)
	n.next = nil
	r.v = 1
	return
}

func randomInterfaceMethod(p, q *node) (r *node) {
	x := new(node)
	r = linker.self(x, nil)
	x = nil
	r.v = 1
	return
}

// An imported function keeps, returns or replaces a string that is several
// pointers away.
func randomKeep2(p, q *node) (r *node) {
	x := "x" + p.str
	y := &x
	dep.Keep2(&y)
	return
}

func randomKeep3(p, q *node) (r *node) {
	x := "x" + p.str
	y := &x
	z := &y
	dep.Keep3(&z)
	return
}

func randomNew3(p, q *node) (r *node, s string) {
	x := "x" + p.str
	y := &x
	z := &y
	t := dep.New3(&z)
	x = ""
	s = *t
	return
}

func randomSet3(p, q *node) (r *node, s string) {
	x := "x" + p.str
	s = x
	y := &x
	z := &y
	dep.Set3(&z)
	return
}

// The following functions store something in an object after others can
// reach it, or just before.

func randomAnnounce(p, q *node) (r *node) {
	x := announce(q)
	x.next = new(node)
	return x
}

func announce(q *node) *node {
	x := &node{next: q}
	global = x
	x.other = q
	return x
}

func randomComplete(p, q *node) (r *node) {
	x := complete(q)
	x.pair[0] = p
	global = x
	return x
}

func complete(q *node) *node {
	x := new(node)
	x.next = &node{next: x, other: q}
	return x
}

// The operands are the same, so the callee publishes what it changes.
func randomSameOperand(p, q *node) (r *node) {
	x := new(node)
	publishFirst(x, x)
	publishFirst(p, q)
	return x
}

func publishFirst(p, q *node) {
	global = p
	q.next = new(node)
}

// Only the caller knows that the first operand leads to the second.
func randomInsideOperand(p, q *node) (r *node) {
	x := new(node)
	publishFirst(&node{other: x}, x)
	return x
}

// Storing q in p makes it available if others have p.
func randomGiven(p, q *node) (r *node) {
	x, y := new(node), new(node)
	give(x, y)
	global = p
	give(p, x)
	return y
}

func give(p, q *node) {
	p.next = q
	q.other = new(node)
}

// The same for a new object.
func randomStow(p, q *node) (r *node) {
	global = p
	return stow(p, q)
}

func stow(p, q *node) *node {
	x := new(node)
	p.next = x
	x.other = q
	return x
}

// The callee replaces a whole variable, which to the caller is only one
// element of an array.
func randomResetElement(p, q *node) (r *node) {
	x := new(node)
	x.pair[0], x.pair[1] = new(node), new(node)
	reset(&x.pair[0])
	return x.pair[1]
}

func reset(pp **node) { *pp = nil }

// The callee returns what it finds behind an operand, which is not known.
func randomBehindGlobal(p, q *node) (r *node) {
	return global.link(q)
}

// The callee stores what it finds behind one operand in the other.
func randomFoundBehind(p, q *node) (r *node) {
	q.other = storeFound(p.pair[1], &node{next: p, other: new(node)})
	return
}

func storeFound(p, q *node) *node {
	if coin {
		return new(node)
	}
	return set(&p.pair[1], applyNode((*node).link, q, q))
}

// The callee distinguishes the types that an operand may have. Only the
// caller knows which one it has.
func randomTransfer(p, q *node) (r *node) {
	x, y := &node{next: p}, &outer{q, p}
	transfer(x, q)
	transfer(y, q)
	global = x
	transfer(x, new(node))
	return x
}

func randomTransferPrivate(p, q *node) (r *node) {
	x := &node{next: p}
	transfer(x, q)
	return x
}

func transfer(msg any, q *node) {
	switch m := msg.(type) {
	case *node:
		m.other = &node{next: m, other: q}
	case *outer:
		global = m.q
		m.node = q
	}
}

// The callee stores a new string or one that others have. The caller cannot
// know which.
func randomKeptText(p, q *node) (r *node) {
	keptText(q)
	return
}

func keptText(q *node) {
	x := "x" + q.str
	dep.Keep1(&x)
	x = suffix("", x)
	if coin {
		x = dep.G
	}
	q.str = x
}

// In a split program storeBehind is imported. Then no object stands for the new
// node, and the caller has to know that something leads to q all the same.
func randomBehind(p, q *node) (r *node) {
	storeBehind(p, q)
	return
}

func storeBehind(p, q *node) { p.next = &node{other: q} }

// An imported storeFirst does not say that it changes q after others can reach
// it, only that it does both.
func randomFirst(p, q *node) (r *node) {
	r = &node{}
	storeFirst(p, r, q)
	return
}

func storeFirst(p, q, r *node) {
	p.next = q
	q.other = r
}

// If the type assertion fails, x keeps the string or the node.
func randomOptional(p, q *node) (r *node) {
	var x any = q.str + "x"
	if coin {
		x = &node{next: p}
	}
	if l, _ := x.(linker); l != nil {
		x = nil
		r = l.self(q)
	}
	if l, _ := any(new(name)).(linker); l != nil {
		r = l.self(p)
	}
	return
}

func randomLateElement(p, q *node, m map[string]*node) (r *node) {
	s := []*node{p, nil}
	c := make(chan *node, 2)
	go func() { keep(s) }() // go
	s[1] = q
	c <- s[0]
	r = <-c
	m[p.str] = r
	r.next = q
	return
}

func keep(s []*node) { s[0] = nil }

// In the following loops m refers to storage that its first owner has given
// up. In the next round there may be no new storage to take its place.

func randomMaybeString(p, q *node) (r *node) {
	for coin {
		k := name{"x" + q.str}
		m := map[name]*node{k: p}
		q = m[k]
		m[name{""}] = p
	}
	return
}

func randomMaybeAppend(p, q *node) (r *node) {
	var none []*node
	for coin {
		if coin {
			none = []*node{p}
		}
		s := append([]*node(nil), none...)
		none = nil
		t := s
		m := map[string][]*node{"k": t}
		for _, r = range s {
		}
		s = nil
		m["x"] = nil
	}
	return
}

// The last store goes into n, or into the new node that it stores.
func randomIntoItself(p, q *node) (r *node) {
	n := node{next: q}
	x := &n
	if coin {
		x = new(node)
	}
	r = n.next
	x.next = x
	return
}

func randomMaybeResult(p, q *node) (r *node) {
	for coin {
		x := newOrNil()
		y := x
		m := map[string]*node{"k": y}
		if x != nil {
			x.v = 1
		}
		x = nil
		m["x"] = p
	}
	return
}

func newOrNil() *node {
	if coin {
		return nil
	}
	return new(node)
}

// Each call says whether its result is new, also if it returns after a panic. What
// the first one said must not count for the second one.
func randomToldTwice(p, q *node) (r *node) {
	x := recoveredOr(p)
	y := recoveredOr(q)
	if x != nil && y != nil {
		x.v, y.v = 1, 2
	}
	return
}

func recoveredOr(p *node) (r *node) {
	defer func() { recover() }()
	if coin {
		var n node
		r = p
		p = n.any.(*node) // fails
	}
	return new(node)
}

// The first string is in use after x has another value, though only a number
// says so.
func randomAddress(p, q *node) (r *node, s string) {
	x := new(string)
	*x = p.str
	a := uintptr(unsafe.Pointer(x))
	x = &q.str
	s = *(*string)(unsafe.Pointer(a ^ 0))
	return
}

// The following functions call each other. The first and the last one each keep a
// parameter. Whatever the order in which they are analyzed, one of the two learns
// late what the other one does.
func randomRelay1(p, q *node) (r *node) {
	global = p
	if coin {
		x := &node{next: q, v: 1}
		randomRelay2(p, x)
		x.v = 2
	}
	return
}

func randomRelay2(p, q *node) (r *node) {
	if coin {
		return randomRelay1(p, q)
	}
	if coin {
		return randomRelay3(p, q)
	}
	return
}

func randomRelay3(p, q *node) (r *node) {
	global = q
	if coin {
		x := &node{next: p, v: 1}
		randomRelay2(x, q)
		x.v = 2
	}
	return
}
