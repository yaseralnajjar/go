// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package owners has allocations with each kind of owner. A want comment
// gives a regular expression for the report on a site of its line.
package owners

type node struct {
	next *node
	v    int
}

var global *node

func local() int {
	p := new(node) // want "new: unique; released at exit; in the frame"
	return p.v
}

func result() *node {
	return new(node) // want "new: unique; returned to the caller"
}

func replaced(n int) int {
	p := new(node) // want "new: unique"
	for i := 0; i < n; i++ {
		p = &node{v: p.v + 1} // want "composite literal: unique"
	}
	return p.v
}

// The previous node is still in use when its owner is overwritten.
func borrowed(c bool) int {
	p := new(node) // want "new: bounded: in use when its owner ends at .*:38:5; released at exit if still owned; in the frame$"
	q := p
	if c {
		p = new(node) // want "new: unique"
	}
	return p.v + q.v
}

// The result takes over where the scope of x ends.
func scoped(c bool) (r *node) {
	if c {
		x := new(node) // want "new: unique; released at exit, returned to the caller"
		r = x
		x.v = 1
	}
	return
}

func stored(n *node) {
	n.next = new(node) // want "new: held: by storage of the caller"
}

// The store could fail, as far as the analysis knows. Then the function
// exits without returning the node.
func chain() *node {
	a := new(node)     // want "new: unique; released at exit, returned to the caller"
	a.next = new(node) // want "new: held: by an object that is returned"
	return a
}

func ring() *node {
	n := new(node) // want "new: unique; released at exit, returned to the caller"
	n.next = n
	return n
}

// The summary of ring says that n.next is n.
func around() *node {
	n := ring() // want "call result: unique; released at exit if still owned, returned to the caller"
	return n.next
}

// The inner call returns new storage as well.
func depth(n int) *node {
	if n == 0 {
		return new(node) // want "new: unique; returned to the caller"
	}
	p := depth(n - 1) // want "call result: unique; .*returned to the caller"
	p.v++
	return p
}

// What one of these functions keeps, the other may keep, too.
func even(p *node, n int) {
	if n > 0 {
		odd(p, n-1)
	}
}

func odd(p *node, n int) {
	if n > 0 {
		even(p, n-1)
	}
	global = p
}

func parity() {
	even(new(node), 2) // want "new: shared: stored in a package-level variable"
}

// The result of the innermost call is the operand.
func last(p *node, n int) *node {
	if n > 0 {
		return last(p, n-1)
	}
	return p
}

func lastOf() int {
	p := new(node) // want "new: bounded"
	q := last(p, 2)
	p = nil
	return q.v
}

func published() {
	global = new(node) // want "new: shared: stored in a package-level variable"
}

func launched() {
	p := new(node) // want "new: shared: passed to a goroutine"
	go func() {    // want "closure: shared: passed to a goroutine"
		p.v++
	}()
}

func dynamic(f func(*node)) {
	f(new(node)) // want "new: shared: passed to a call of unknown target"
}

func deferred() (v int) { // want "variable: unique; in the frame"
	p := new(node) // want "new: (unique|bounded)"
	defer func() { // want "closure: unique"
		v = p.v
	}()
	p.v = 1
	return 0
}

func panics(n int) {
	p := new(node) // want "new: unique"
	if n < 0 {
		panic(p.v) // want "interface value: shared: used as a panic value"
	}
}

func grows(n int) int {
	var s []int
	for i := range n {
		s = append(s, i) // want "append: unique"
	}
	return len(s)
}

// Only an unlimited number of hidden slots could release these.
func listed(n int) int {
	var first *node
	for range n {
		p := new(node) // want "new: held: by an object with an owner in the function"
		p.next = first
		first = p
	}
	sum := 0
	for ; first != nil; first = first.next {
		sum += first.v
	}
	return sum
}

func passed() int {
	p := new(node) // want "new: unique; released at exit; in the frame"
	return read(p)
}

func read(p *node) int { return p.v }

func kept() {
	p := new(node) // want "new: shared: stored in a package-level variable"
	keep(p)
}

func keep(p *node) { global = p }

func linked() int {
	a := new(node) // want "new: unique"
	b := new(node) // want "new: held: by an object with an owner in the function"
	link(a, b)
	return a.v
}

func link(a, b *node) { a.next = b }

func same(p *node) *node { return p }

func alias() int {
	p := new(node) // want "new: bounded"
	q := same(p)
	p = nil
	return q.v
}

func aliasWrite() int {
	p := new(node) // want "unique; released at exit; written while aliased; in the frame"
	q := p
	p.v = 1
	return q.v + p.v
}

func add(p, q *node) { p.v += q.v }

func addSelf() int {
	p := new(node) // want "unique; released at exit; written while aliased; in the frame"
	add(p, p)
	return p.v
}

func addOther() int {
	p := new(node)    // want "unique; released at exit; in the frame$"
	add(p, new(node)) // want "unique; released at [^;]*; in the frame$"
	return p.v
}

func counter() func() int {
	n := 0              // want "variable: held: by an object that is returned"
	return func() int { // want "closure: unique; returned to the caller"
		n++
		return n
	}
}

func recursive(p *node, n int) {
	if n > 0 {
		recursive(new(node), n-1) // want "new: unique; released at .*; in the frame"
	}
}

// Only pick knows whether its result is new.
func mixed(p *node, c bool) int {
	q := pick(p, c) // want "call result: mixed: the call may also return older storage"
	return q.v
}

func pick(p *node, c bool) *node {
	if c {
		return new(node) // want "new: mixed: the function may also return older storage"
	}
	return p.next
}

// The result is s if e is empty.
func concat(b []byte, e string) string {
	s := string(b) // want "string or byte conversion: mixed: the function may also return older storage"
	return s + e   // want "string or byte conversion: mixed: the function may also return older storage"
}

func elements() *node {
	var a [2]*node // want "variable: unique; in the frame"
	for i := range a {
		e := &a[i]
		*e = &node{v: i} // want "composite literal: unplaced"
	}
	return a[0]
}

func (p *node) publish() { global = p }

func methodValue() {
	p := new(node) // want "new: shared: stored in a package-level variable"
	f := p.publish // want "method value: unique"
	f()
}

func run(f func()) { f() }

func methodValuePassed() {
	p := new(node) // want "new: shared: stored in a package-level variable"
	run(p.publish) // want "method value: unique"
}

func publisher(p *node) func() {
	return func() { global = p } // want "closure: unique; returned to the caller"
}

func returnedClosure() {
	p := new(node) // want "new: shared: passed to a call of unknown target"
	publisher(p)() // want "call result: unique"
}

// The compiler does not copy a variable of this size into a closure.
func large(i int) func() *node {
	var a [17]*node                     // want "variable: held: by an object that is returned"
	return func() *node { return a[i] } // want "closure: unique; returned to the caller"
}

func small(i int) func() *node {
	var a [16]*node
	return func() *node { return a[i] } // want "closure: unique; returned to the caller"
}

// Escape analysis makes b the storage of s, because nothing changes it.
func bytesOf(a string) int {
	s := a + "x" // want "conversion: bounded: in use when its owner ends"
	b := []byte(s)
	n := int(s[0])
	s = ""
	return n + int(b[0])
}

func bytesMoved(a string) int {
	s := a + "x" // want "conversion: unique; released at exit$"
	b := []byte(s)
	return int(b[0])
}

func constant() int {
	b := []byte("constant")
	return len(b) + int(b[0])
}

// Storage that the caller gets is a copy.
func bytesReturned(s string) []byte {
	return []byte(s) // want "conversion: unique; returned to the caller$"
}

func bytesStored(p *[]byte, s string) {
	*p = []byte(s) // want "conversion: held: by storage of the caller at [^;]*$"
}

func bytesRange(a string) (n int) {
	s := a + "x" // want "conversion: bounded: in use when its owner ends"
	for _, c := range []byte(s) {
		if s != a {
			n += int(c)
		}
		s = a
	}
	return n
}

// Only delete makes a string of the bytes. The others look at them in place.
func textOf(b []byte, m map[string]int, keys map[key]int) int {
	if string(b) == "a" {
		return 1
	}
	switch string(b[1:]) {
	case "b":
		return 2
	}
	n := m[string(b[2:])]
	n += keys[key{string(b[3:])}]
	delete(m, string(b[4:]))                 // want "conversion: unique; released [^;]*$"
	return n + len("x"+string(b[5:])+"yyyy") // want "conversion: unique; released [^;]*$"
}

// The operands of append, len and the last conversion are not made.
func partly(a string, b []byte) int {
	s := append([]byte(nil), make([]byte, len(a))...) // want "append: unique; released [^;]*; may use older storage instead$"
	t := []byte(a + "x")                              // want "conversion: unique; released [^;]*$"
	return len(string(b)) + len([]rune(a)) + len(s) + int(t[0])
}

type key struct{ s string }

// The lookup makes a copy of k for the runtime. That is not k.
func lookup(m map[key]int, a string) string {
	k := key{a + "x"} // want "conversion: unique; released at exit, returned to the caller"
	if m[k] != 0 {
		return ""
	}
	return k.s
}

type pointerKey struct{ p *node }

func lookupPointer(m map[pointerKey]int) *node {
	k := pointerKey{new(node)} // want "new: unique; released at exit, returned to the caller"
	if m[k] != 0 {
		return nil
	}
	return k.p
}

type outer struct{ *node }

func (p *node) get() *node  { return p }
func (n node) after() *node { return n.next }

// The method gets o.node, not o.
func promoted() int {
	o := outer{new(node)} // want "variable" "new: shared: passed to a call of unknown target"
	x := (*outer).get(&o) // want "call result: not analyzed: unknown target"
	o.node = nil
	return x.v
}

func promotedValue() int {
	o := outer{new(node)} // want "variable" "new: shared: passed to a call of unknown target"
	f := (*outer).get
	x := f(&o) // want "call result: not analyzed: unknown target"
	o.node = nil
	return x.v
}

func dereferenced() int {
	n := node{next: new(node)} // want "variable" "new: shared: passed to a call of unknown target"
	x := (*node).after(&n)     // want "call result: not analyzed: unknown target"
	n.next = nil
	return x.v
}

func direct() int {
	p := new(node) // want "new: bounded: in use when its owner ends"
	x := (*node).get(p)
	p = nil
	return x.v
}

type getter interface{ get() *node }
type embedder struct{ getter }

func interfaceMethod(g getter, e embedder) int {
	f := getter.get
	x := f(g)            // want "call result: not analyzed: unknown target"
	y := getter.get(g)   // want "call result: not analyzed: unknown target"
	z := embedder.get(e) // want "call result: not analyzed: unknown target"
	return x.v + y.v + z.v
}

// If an assertion with two results fails, x keeps what it refers to.
func optional() bool {
	var x any = new(key) // want "new: unique; released at exit if still owned; in the frame$"
	g, ok := x.(getter)
	_ = g
	return ok
}

func optionalPointer() int {
	var x any = new(key) // want "new: unique; released at exit; in the frame$"
	if p, ok := x.(*node); ok {
		return p.v
	}
	return 0
}

// All type arguments that are pointers have one shape.

func as[T any](x any) T {
	y, _ := x.(T)
	return y
}

func into[T any](x T) *node {
	y, _ := any(x).(*node)
	return y
}

func switched[T any](x T) *node {
	switch y := any(x).(type) {
	case *node:
		return y
	}
	return nil
}

func inside[T any]() T { // want "call result: unique; returned to the caller"
	var x any = new(node) // want "new: unique; released at exit, returned to the caller"
	y := x.(T)
	x = nil
	return y
}

func pointerTo[T any](x any) *T {
	y, _ := x.(*T)
	return y
}

func generic() int {
	a := new(node) // want "new: bounded: in use when its owner ends"
	b := new(node) // want "new: bounded: in use when its owner ends"
	c := new(node) // want "new: bounded: in use when its owner ends"
	d := new(node) // want "new: bounded: in use when its owner ends"
	p, q, r, s := as[*node](a), into(b), switched(c), pointerTo[node](d)
	a, b, c, d = nil, nil, nil, nil
	return p.v + q.v + r.v + s.v + inside[*node]().v // want "call result: unique"
}

// A conversion turns a slice into a pointer to an array.

type item struct{ next *node }

func asArray(x any) *[4]item { return x.(*[4]item) }

func array() *node {
	s := make([]item, 4) // want "make: bounded: in use when its owner ends"
	p := asArray((*[4]item)(s))
	s = nil
	return p[0].next
}

func arrayResult() *[4]item {
	var x any = (*[4]item)(make([]item, 4)) // want "make: unique; .*returned to the caller"
	return x.(*[4]item)
}

// A conversion gives a channel a direction.

type receiver struct{ c <-chan *node }

func exchange(a, b *receiver, c chan *node) <-chan *node {
	a.c = c
	return b.c
}

func direction() int {
	c := make(chan *node, 1) // want "make: bounded: in use when its owner ends"
	var x receiver           // want "variable: unique"
	d := exchange(&x, &x, c)
	c, x.c = nil, nil
	return len(d)
}

// A call returns a part of larger storage, which leads to the whole.

type server struct {
	conn conn
	v    int
}

type conn struct {
	server *server
	n      int
}

func newConn() *conn {
	s := new(server) // want "new: unique; .*returned to the caller"
	s.conn.server = s
	return &s.conn
}

func (c *conn) owner() any { return c.server }

func part() int {
	c := newConn() // want "call result: bounded: in use when its owner ends"
	s := c.owner().(*server)
	c = nil
	return s.v
}

// The first result refers to a part without pointers.

type tally struct {
	p **node
	n int
}

func newTally(p **node) (*int, *tally) {
	t := &tally{p: p} // want "composite literal: unique; .*returned to the caller"
	return &t.n, t
}

func parts(c bool) int {
	_, q := newTally(nil) // want "call result: unique; released at exit if still owned$" "call result: unplaced: returned while something else may own it"
	if c {
		v := new(node)      // want "variable: bounded" "new: unique; released at exit if still owned$"
		_, q = newTally(&v) // want "call result: bounded" "call result: unplaced: returned while something else may own it"
	}
	return (*q.p).v
}

// A call returns one of two elements. A store there leaves the other alone.

type cell struct {
	val **node
	all []cell
}

func cells(p **node) *cell {
	s := make([]cell, 2) // want "make: unique; .*returned to the caller"
	s[0].val = p
	s[0].all, s[1].all = s, s
	return &s[1]
}

func neighbors(c bool) int {
	p := cells(nil) // want "call result: unique"
	if c {
		v := new(node) // want "variable: bounded" "new: unique; released at exit if still owned$"
		p = cells(&v)  // want "call result: unique; released at exit if still owned$"
		p.val = nil
	}
	return (*p.all[0].val).v
}

// An assignment reads the key of a map element, or the pointer to a variable,
// before it changes any variable.

func keyed() int {
	k := new(node)           // want "new: held"
	m := make(map[*node]int) // want "make: unique; released at exit"
	k, m[k] = nil, 1
	for q := range m {
		return q.v
	}
	return 0
}

func keyedByRange(o map[*node]int) int {
	k := new(node)           // want "new: held"
	m := make(map[*node]int) // want "make: unique; released at exit"
	for k, m[k] = range o {
		break
	}
	k = nil
	for q := range m {
		return q.v
	}
	return 0
}

func replacedByRange(o map[*pointer]*node) *node {
	var x pointer   // want "variable: unique"
	x.p = new(node) // want "new: mixed: the function may also return older storage"
	q := &x
	for q, q.p = range o {
		break
	}
	return x.p
}

type pointer struct{ p *node }

// The analysis does not tell the fields of a large struct apart.

type ten struct{ p0, p1, p2, p3, p4, p5, p6, p7, p8, p9 *node }

type seventy struct {
	a, b, c, d, e, f, g ten
	last                struct{ a, b *node }
}

func field() int {
	var s seventy
	n := new(node) // want "new: unique; released at .* if still owned, at exit if still owned; in the frame$"
	s.last.b = n
	n = nil
	return s.last.b.v
}

func fields() int {
	var s seventy
	n := new(node) // want "new: unique; released at exit if still owned; in the frame$"
	s.last.b = n
	n = nil
	t := s.last
	return t.b.v
}

// A deferred call gets what the panic value leads to.
func recovered() (n *node) { // want "variable: shared: .*used as a panic value"
	var x pointer  // want "variable: shared: .*used as a panic value"
	n = new(node)  // want "new: shared: .*used as a panic value"
	defer func() { // want "closure: unique"
		n = recover().(*pointer).p
	}()
	x.p, n = n, nil
	panic(&x)
}

// The variables of a range statement can be interfaces.
func numbered() (x any) {
	for x = range 1000 { // want "interface value: unique"
	}
	return x
}

// Each iteration has a variable of its own, which nothing changes. The closure
// has a copy.
func ranged(list []*node, f func(func() int)) {
	for _, p := range list {
		f(func() int { return p.v }) // want "closure: shared: passed to a call of unknown target"
	}
}
