// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
)

// A pointer is a value: a pointer, or what stands for one in a slice,
// string, map, channel, function or interface. The number of the word it
// refers to counts an array as one element, and elem says which element
// is meant, in units of the type referred to.
type pointer struct {
	mem  *memory
	off  int32
	elem int32
	len  int32 // of a slice
	bulk int32 // number of elements this stands for, while append or copy moves them

	// Only the interpreter needs these.
	text string      // the contents of a string, or of an interface with a number
	typ  *types.Type // the dynamic type of an interface

	// found is set, for the watcher, if a package-level variable led to the
	// pointer.
	found bool
}

type memoryKind uint8

const (
	memHeap memoryKind = iota
	memVariable
	memClosure // or a bound method, or a function that captures nothing
	memMap
	memChan
	memEntry // of a map or channel
	memGlobal
	memStatic // read-only data that the front end has made: see static_test.go
)

// A memory is an object of the program under test. It holds count values
// of one type. The first word of each comes first, then the second, and
// so on, and where the type has an array, each element has one.
type memory struct {
	kind   memoryKind
	id     int32 // counts objects, but not variables
	shape  []int32
	count  int32
	words  []pointer
	closed bool

	typ     *types.Type // of a map or channel
	wide    *types.Type // of any other object, if a graph does not tell its words apart
	entries []*memory   // of a map, or queued in a channel
	size    int         // of a channel
	data    *obj.LSym   // for read-only data

	fn       *ir.Func         // for a closure
	expr     *ir.SelectorExpr // for a method expression, instead of fn
	bound    bool             // the closure is a method and its receiver
	receiver []pointer
	from     ir.Node              // for the interpreter: what created it
	creator  *watched             // for the interpreter: in which call
	env      map[*ir.Name]*memory // for the interpreter: captured variables
	captures [][]pointer          // for the machine: captured words

	// The machine carries out a plan here. See machine_test.go.
	tags    []tag
	num     int32
	inFrame bool
	owner   *frame
	site    ir.Node
	transit bool
	freed   string
}

// at returns the words of number w in value elem of a type that has d of
// them.
func (m *memory) at(w, elem, d int32) []pointer {
	lo := m.start(w) + elem*d
	return m.words[lo : lo+d]
}

func (m *memory) start(w int32) int32 {
	n := int32(0)
	for _, d := range m.shape[:w] {
		n += d
	}
	return n * m.count
}

// static reports whether m is read-only: a function that captures nothing,
// or data that the front end has made.
func (m *memory) static() bool { return m.kind == memStatic || m.kind == memClosure && m.id == 0 }

// shapeOf returns, for each word of a value of type t, how many there
// are: the words of array elements share a number.
func shapeOf(t *types.Type) []int32 {
	if s, ok := shapes[t]; ok {
		return s
	}
	var s []int32
	switch {
	case t.IsStruct():
		for _, f := range t.Fields() {
			s = append(s, shapeOf(f.Type)...)
		}
	case t.IsArray():
		for _, n := range shapeOf(t.Elem()) {
			s = append(s, n*int32(t.NumElem()))
		}
	case t.IsPtr(), t.IsSlice(), t.IsInterface(), t.IsString(), t.IsMap(), t.IsChan(), t.Kind() == types.TFUNC, t.IsUnsafePtr():
		s = []int32{1}
	}
	shapes[t] = s
	return s
}

var shapes = make(map[*types.Type][]int32)

func total(shape []int32) int32 {
	n := int32(0)
	for _, d := range shape {
		n += d
	}
	return n
}

// zero returns the zero value of type t.
func zero(t *types.Type) []pointer { return make([]pointer, total(shapeOf(t))) }

// A world holds the memory of one execution, and logs its accesses.
type world struct {
	log     []int32
	ids     int32
	steps   int
	globals *memory
	thrown  pointer  // the value of the latest panic
	at      ir.Node  // the expression that the interpreter evaluates
	running *watched // the call that it is in, if there is a watcher
}

// The log is a sequence of entries. Each starts with one of these.
const (
	logAlloc  int32 = iota // object
	logLoad                // object, word, element, length, values
	logStore               // the same
	logUse                 // object; a loop looks for another map entry
	logResult              // length, values
	logPanic
)

// The program has three package-level variables: a *node, a function, and
// the string of testdata/dep.
func newWorld() *world {
	return &world{globals: &memory{kind: memGlobal, shape: []int32{1, 1, 1}, count: 1, words: make([]pointer, 3)}}
}

func globalOffset(t *types.Type) int32 {
	switch t.Kind() {
	case types.TFUNC:
		return 1
	case types.TSTRING:
		return 2
	}
	return 0
}

func bool2int(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (w *world) alloc(kind memoryKind, t *types.Type, count int32) *memory {
	m := &memory{kind: kind, count: count, from: w.at, creator: w.running}
	if t != nil {
		m.shape = shapeOf(t)
		m.words = make([]pointer, total(m.shape)*count)
		if len(m.shape) > maxWords {
			m.wide = t
		}
	}
	if kind != memVariable && kind != memEntry {
		w.ids++
		m.id = w.ids
		w.log = append(w.log, logAlloc, m.id)
	}
	return m
}

// table creates a map or channel.
func (w *world) table(kind memoryKind, t *types.Type) *memory {
	m := w.alloc(kind, nil, 0)
	m.typ = t
	return m
}

// number identifies what p refers to in the log. Read-only data has no
// number, and variables have none of their own.
func (p pointer) number() int32 {
	switch {
	case p.mem == nil:
		return 0
	case p.mem.kind == memVariable:
		return -1
	case p.mem.static():
		return -2
	}
	return p.mem.id
}

// access logs the use of a heap object. Whether a variable is reached by
// name or through a pointer is up to the translation.
func (w *world) access(op int32, m *memory, off, elem int32, vals []pointer) {
	if len(vals) != 0 && (m.kind == memHeap || m.kind == memEntry) {
		w.log = append(w.log, op, m.id, off, elem)
		w.values(vals)
	}
}

func (w *world) values(vals []pointer) {
	w.log = append(w.log, int32(len(vals)))
	for _, x := range vals {
		w.log = append(w.log, x.number())
	}
}

// read copies a value of type t out of storage.
func read(p pointer, shape []int32) []pointer {
	vals := make([]pointer, 0, len(shape))
	for k, d := range shape {
		vals = append(vals, p.mem.at(p.off+int32(k), p.elem, d)...)
	}
	return vals
}

func write(p pointer, shape []int32, vals []pointer) {
	for k, d := range shape {
		copy(p.mem.at(p.off+int32(k), p.elem, d), vals)
		vals = vals[d:]
	}
}

// arguments builds a few objects for the parameters of a call. The driver
// of the compiled program in testdata/order does the same.
func (w *world) arguments(r *rand.Rand, params []*types.Type) [][]pointer {
	fields := make(map[string]int32)
	node := params[0].Elem()
	off := int32(0)
	for _, f := range node.Fields() {
		fields[f.Sym.Name] = off
		off += int32(len(shapeOf(f.Type)))
	}
	var nodes []pointer
	for range 3 {
		nodes = append(nodes, pointer{mem: w.alloc(memHeap, node, 1)})
	}
	nodes = append(nodes, pointer{})
	pick := func() pointer { return nodes[r.Intn(len(nodes))] }
	str := func() pointer {
		switch r.Intn(3) {
		case 0:
			return pointer{text: "k"}
		case 1:
			return pointer{mem: w.alloc(memHeap, nil, 0), text: "xy"}
		}
		return pointer{}
	}
	fun := func() pointer {
		fn := helpers[[]string{"same", "publish", "forget"}[r.Intn(3)]]
		return pointer{mem: &memory{kind: memClosure, fn: fn}}
	}
	for _, n := range nodes[:3] {
		set := func(field string, elem int32, x pointer) { n.mem.at(fields[field], elem, 1)[0] = x }
		set("next", 0, pick())
		set("other", 0, pick())
		set("pair", 0, pick())
		set("pair", 1, pick())
		set("str", 0, str())
		set("fun", 0, fun())
		if x := pick(); x.mem != nil {
			x.typ = params[0]
			set("any", 0, x)
		}
	}
	w.globals.words[0] = pick()
	w.globals.words[1] = fun()
	w.globals.words[2] = str()

	var args [][]pointer
	for _, t := range params {
		var x pointer
		switch {
		case t == params[0]:
			x = pick()
		case t.IsPtr():
			x = nodes[r.Intn(3)]
			if i := r.Intn(3); i > 0 {
				x.off, x.elem = fields["pair"], int32(i-1)
			}
		case t.IsString():
			x = str()
		case t.Kind() == types.TFUNC:
			x = fun()
		case t.IsInterface():
			if x = pick(); x.mem != nil {
				x.typ = params[0]
			}
		case isBytes(t):
			text := str().text
			x = pointer{mem: w.alloc(memHeap, nil, 0), len: int32(len(text)), text: text}
		case t.IsSlice():
			x = pointer{mem: w.alloc(memHeap, t.Elem(), 2), len: 1 + int32(r.Intn(2))}
			x.mem.words[0], x.mem.words[1] = pick(), pick()
		case t.IsMap():
			x = pointer{mem: w.table(memMap, t)}
			if r.Intn(2) == 0 {
				e := w.entry(x.mem)
				e.words[0], e.words[1] = pointer{text: "k"}, pick()
			}
		case t.IsChan():
			x = pointer{mem: w.table(memChan, t)}
			x.mem.size = 2
			if r.Intn(2) == 0 {
				w.entry(x.mem).words[0] = pick()
			}
		default:
			panic(fmt.Sprintf("no argument of type %v", t))
		}
		args = append(args, []pointer{x})
	}
	return args
}

// isBytes reports whether t is []byte. Like strings, its values have their
// contents in the pointer.
func isBytes(t *types.Type) bool { return t.IsSlice() && t.Elem().Kind() == types.TUINT8 }

// helpers has the functions of the program by name.
var helpers map[string]*ir.Func

// mayShare has the conversions for which the compiler may make no copy.
// Which ones that are is up to TestConversions. For each of them the
// interpreter makes a copy at one time and none at another.
var mayShare map[ir.Node]bool

// entry adds an entry to a map or channel.
func (w *world) entry(m *memory) *memory {
	e := &memory{kind: memEntry, id: m.id, count: 1}
	if m.typ.IsMap() {
		e.shape = append(e.shape, shapeOf(m.typ.Key())...)
	}
	e.shape = append(e.shape, shapeOf(m.typ.Elem())...)
	e.words = make([]pointer, total(e.shape))
	m.entries = append(m.entries, e)
	return e
}

// keyWords returns the number of words in the keys of map m. They come before
// those of the element. Keys have no arrays with pointers.
func (m *memory) keyWords() int32 { return total(shapeOf(m.typ.Key())) }

// find returns the number of the entry of map m with the given key, or -1.
func (m *memory) find(key []pointer) int32 {
	for i, e := range m.entries {
		if e != nil && sameKey(m.typ.Key(), e.words[:len(key)], key) {
			return int32(i)
		}
	}
	return -1
}

// sameKey reports whether two values of type t are equal.
func sameKey(t *types.Type, x, y []pointer) bool {
	switch {
	case t.IsStruct():
		for _, f := range t.Fields() {
			n := total(shapeOf(f.Type))
			if !sameKey(f.Type, x[:n], y[:n]) {
				return false
			}
			x, y = x[n:], y[n:]
		}
		return true
	case t.IsString(), t.IsInteger():
		return x[0].text == y[0].text
	case t.IsInterface():
		x, y := x[0], y[0]
		if x.typ == nil || y.typ == nil || !types.Identical(x.typ, y.typ) {
			return x.typ == y.typ
		}
		if x.typ == errorType() {
			panic(abandoned{}) // what the values are is not known
		}
		return sameKey(x.typ, x.inside(), y.inside())
	}
	return x[0].mem == y[0].mem && x[0].off == y[0].off && x[0].elem == y[0].elem
}

// inside returns the value that x, an interface, holds.
func (x pointer) inside() []pointer {
	if x.mem == nil || types.IsDirectIface(x.typ) || !x.typ.HasPointers() {
		return []pointer{x}
	}
	return read(x, shapeOf(x.typ))
}

// unhashable reports whether key, a value of type t, holds something that
// cannot be a key. Then any use as one panics.
func unhashable(t *types.Type, key []pointer) bool {
	return t.IsInterface() && key[0].typ != nil && !types.IsComparable(key[0].typ)
}

// noKey takes the place of the number of a map entry if the key is
// unhashable.
const noKey = -2

// errorType stands for the types of the errors with which the run-time system
// panics. The program has no values of this type.
func errorType() *types.Type { return types.Types[types.TUINTPTR] }

// A choice is something that the graph leaves open: the outcome of a
// condition or the effect of a step that depends on a number.
type choice struct {
	node ir.Node
	yes  bool
	n, m int32
	fn   *ir.Func

	// For append.
	room   int32 // capacity of a new array
	copied bool  // the machine has the old elements in place
	added  int32 // number of new elements stored
}

// An interpreter executes typed IR directly. It shares no code with the
// translation to graphs, and TestCompiled checks its idea of the order of
// evaluation against compiled code. Conditions that depend on coin are
// random. The interpreter records every decision, so that the graph can
// be executed along the same path.
type interpreter struct {
	*world
	rand    *rand.Rand
	choices []choice
	spawned []pointer
	keys    []mapKey
	tosses  strings.Builder // outcomes of coin

	// unordered is set if the outcome depends on a choice that the run-time
	// system makes, such as the order of iteration over a map.
	unordered bool

	generic bool // a function that got a dictionary was called
	dynamic bool // a conversion or assertion took a type from a dictionary

	watch *watcher // checks the outlines, or nil
}

type activation struct {
	fn        *ir.Func
	env       map[*ir.Name]*memory
	ready     map[ir.Node][]pointer // operands of the statement that have a value already
	keys      map[ir.Node][]pointer // copies of map keys, by operation
	defers    []pointer
	panicking bool
	value     pointer     // of the panic
	deferring *activation // the function that deferred this call
}

// A signal says why a statement did not complete normally.
type signal uint8

const (
	sigNone signal = iota
	sigBreak
	sigContinue
	sigFall
	sigReturn
)

// A goPanic is a panic of the program. The value has no type if the run-time
// system raises it.
type goPanic struct{ value pointer }

// An abandoned run is too long, or blocks.
type abandoned struct{}

const maxInterpreterSteps = 1000

func (in *interpreter) step() {
	if in.steps++; in.steps > maxInterpreterSteps {
		panic(abandoned{})
	}
}

func (in *interpreter) choose(n ir.Node, yes bool, nums ...int32) bool {
	c := choice{node: n, yes: yes}
	if len(nums) > 0 {
		c.n = nums[0]
	}
	if len(nums) > 1 {
		c.m = nums[1]
	}
	in.choices = append(in.choices, c)
	return yes
}

func variable(t *types.Type, vals []pointer) *memory {
	return &memory{kind: memVariable, shape: shapeOf(t), count: 1, words: append([]pointer(nil), vals...)}
}

// call runs fn. It reports whether fn ended with a panic.
func (in *interpreter) call(fn *ir.Func, closure *memory, args [][]pointer, deferring *activation) (results [][]pointer, panicked bool) {
	in.step()
	fn = local(fn)
	in.generic = in.generic || fn.Type().HasShape()
	defer func(at ir.Node) { in.at = at }(in.at)
	in.at = nil
	if in.watch != nil {
		c := in.watch.enter(in, fn, closure, args)
		panicked = true // also if the run is abandoned
		defer func(outer *watched) {
			in.running = outer
			in.watch.leave(in, c, results, panicked)
		}(in.running)
		in.running = c
	}
	a := &activation{fn: fn, env: make(map[*ir.Name]*memory), keys: make(map[ir.Node][]pointer), deferring: deferring}
	if closure != nil {
		for name, m := range closure.env {
			a.env[name] = m
		}
		if closure.bound {
			args = append([][]pointer{closure.receiver}, args...)
		}
	}
	for i, p := range fn.Type().RecvParams() {
		if n, ok := p.Nname.(*ir.Name); ok {
			a.env[n] = variable(p.Type, args[i])
		}
	}
	for _, r := range fn.Type().Results() {
		a.env[r.Nname.(*ir.Name)] = variable(r.Type, zero(r.Type))
	}
	a.panicking = !in.protect(func() { in.stmts(a, fn.Body) })
	a.value = in.thrown
	for len(a.defers) != 0 {
		d := a.defers[len(a.defers)-1]
		a.defers = a.defers[:len(a.defers)-1]
		if !in.protect(func() { in.deferred(a, d) }) {
			a.panicking, a.value = true, in.thrown
		}
	}
	if a.panicking {
		in.thrown = a.value
		return nil, true
	}
	for _, r := range fn.Type().Results() {
		results = append(results, slices.Clone(a.env[r.Nname.(*ir.Name)].words))
	}
	return results, false
}

// deferred runs a call that a deferred.
func (in *interpreter) deferred(a *activation, d pointer) {
	if d.mem == nil {
		panic(goPanic{})
	}
	if _, failed := in.call(d.mem.fn, d.mem, nil, a); failed {
		panic(goPanic{in.thrown})
	}
}

// protect runs f and reports whether it completed without a panic. If not,
// in.thrown is the value.
func (in *interpreter) protect(f func()) (ok bool) {
	defer func() {
		if e := recover(); e != nil {
			p, is := e.(goPanic)
			if !is {
				panic(e)
			}
			if in.thrown = p.value; in.thrown.typ == nil {
				in.thrown = pointer{typ: errorType()}
			}
		}
	}()
	f()
	return true
}

func (in *interpreter) stmts(a *activation, list ir.Nodes) signal {
	for _, n := range list {
		if s := in.stmt(a, n); s != sigNone {
			return s
		}
	}
	return sigNone
}

func (in *interpreter) stmt(a *activation, n ir.Node) signal {
	in.step()
	if r, ok := n.(*ir.RangeStmt); ok {
		return in.rangeStmt(a, r)
	}
	in.stmts(a, n.Init())
	defer func(ready map[ir.Node][]pointer) { a.ready = ready }(a.ready)
	a.ready = make(map[ir.Node][]pointer)

	switch n := n.(type) {
	case *ir.Decl:
		a.env[n.X] = variable(n.X.Type(), zero(n.X.Type()))
	case *ir.BlockStmt:
		return in.stmts(a, n.List)
	case *ir.AssignStmt:
		in.early(a, n.X, n.Y)
		in.assign(a, []ir.Node{n.X}, func(int) ([]pointer, *types.Type) {
			if n.Y == nil {
				return zero(n.X.Type()), n.X.Type()
			}
			return in.value(a, n.Y), n.Y.Type()
		})
	case *ir.AssignOpStmt:
		// The old value is an operand like any other.
		in.early(a, n.X, n.Y)
		p := in.place(a, n.X)
		old := in.load(p, n.X.Type())
		in.store(p, n.X.Type(), []pointer{in.concat(n, []pointer{old[0], in.value(a, n.Y)[0]})})
	case *ir.AssignListStmt:
		in.assignList(a, n)
	case *ir.IfStmt:
		if in.cond(a, n.Cond) {
			return in.stmts(a, n.Body)
		}
		return in.stmts(a, n.Else)
	case *ir.ForStmt:
		for n.Cond == nil || in.cond(a, n.Cond) {
			if s := in.stmts(a, n.Body); s == sigBreak {
				break
			} else if s == sigReturn {
				return s
			}
			if n.DistinctVars {
				for _, init := range n.Init() {
					for _, init := range init.Init() {
						if d, ok := init.(*ir.Decl); ok {
							a.env[d.X] = variable(d.X.Type(), a.env[d.X].words)
						}
					}
				}
			}
			if n.Post != nil {
				in.stmt(a, n.Post)
			}
		}
	case *ir.SwitchStmt:
		return in.switchStmt(a, n)
	case *ir.SelectStmt:
		return in.selectStmt(a, n)
	case *ir.BranchStmt:
		switch n.Op() {
		case ir.OBREAK:
			return sigBreak
		case ir.OCONTINUE:
			return sigContinue
		case ir.OFALL:
			return sigFall
		}
		panic(n.Op())
	case *ir.ReturnStmt:
		in.early(a, n.Results...)
		if len(n.Results) != 0 {
			var names []ir.Node
			for _, r := range a.fn.Type().Results() {
				names = append(names, r.Nname.(*ir.Name))
			}
			in.assignEach(a, n, names, n.Results)
		}
		return sigReturn
	case *ir.SendStmt:
		in.early(a, n.Chan, n.Value)
		ch, v := in.value(a, n.Chan)[0], in.value(a, n.Value)
		in.send(ch, v)
	case *ir.GoDeferStmt:
		fun := n.Call.(*ir.CallExpr).Fun
		in.early(a, fun)
		f := in.value(a, fun)[0]
		if n.Op() == ir.OGO {
			in.spawned = append(in.spawned, f)
		} else {
			a.defers = append(a.defers, f)
		}
	default:
		in.early(a, children(n)...)
		in.valueSkipInit(a, n)
	}
	return sigNone
}

// assign evaluates the operands on the left, then the values, and then
// makes the assignments.
func (in *interpreter) assign(a *activation, lhs []ir.Node, value func(i int) ([]pointer, *types.Type)) {
	places := in.places(a, lhs)
	vals := make([][]pointer, len(lhs))
	typs := make([]*types.Type, len(lhs))
	for i := range lhs {
		vals[i], typs[i] = value(i)
	}
	for i, x := range lhs {
		in.assign1(x, places[i], vals[i], typs[i])
	}
}

// places returns the places of assignable expressions, some of which may be
// blank or missing.
func (in *interpreter) places(a *activation, lhs []ir.Node) []pointer {
	places := make([]pointer, len(lhs))
	for i, x := range lhs {
		if x != nil && !ir.IsBlank(x) {
			places[i] = in.place(a, x)
		}
	}
	return places
}

// assign1 stores v, a value of type t, at p, the place that x stands for.
func (in *interpreter) assign1(x ir.Node, p pointer, v []pointer, t *types.Type) {
	if x == nil || ir.IsBlank(x) {
		return
	}
	if x.Type().IsInterface() && !t.IsInterface() && t.Kind() != types.TNIL {
		v = in.box(v, t, false)
	}
	in.store(p, x.Type(), v)
}

// assignEach makes the assignments of n. In compiled code, the evaluation
// of a value may fail when assignments before it have already taken place,
// or after the map element that it is for has been added.
func (in *interpreter) assignEach(a *activation, n ir.Node, lhs, rhs []ir.Node) {
	places := in.places(a, lhs)
	vals, last := make([][]pointer, len(rhs)), make([]bool, len(rhs))
	for i, y := range rhs {
		if last[i] = in.last(a, n, lhs[:i], lhs[i], y); !last[i] {
			vals[i] = in.value(a, y)
		}
	}
	for i, y := range rhs {
		if last[i] {
			if p := places[i]; p.off < 0 {
				k := in.keys[p.len]
				places[i] = in.insert(p.mem, k.key, k.node)
			}
			vals[i] = in.value(a, y)
		}
		in.assign1(lhs[i], places[i], vals[i], y.Type())
	}
}

// last reports whether it matters that y, a value for x, is evaluated only
// after the assignments to the variables before, which are part of n. That
// is so if one of them is visible elsewhere, or if x is a map element, but
// y uses nothing that they change.
func (in *interpreter) last(a *activation, n ir.Node, before []ir.Node, x, y ir.Node) bool {
	visible := false
	assigned := make(map[*ir.Name]bool)
	for _, x := range before {
		for x.Op() == ir.ODOT || x.Op() == ir.OINDEX && x.(*ir.IndexExpr).X.Type().IsArray() {
			if y, ok := x.(*ir.IndexExpr); ok {
				x = y.X
			} else {
				x = x.(*ir.SelectorExpr).X
			}
		}
		if ir.IsBlank(x) {
			continue
		}
		v, ok := x.(*ir.Name)
		if ok && v.Class == ir.PPARAMOUT && ir.Any(a.fn, func(d ir.Node) bool { return d.Op() == ir.ODEFER && d.Pos().Before(n.Pos()) }) {
			return false // a deferred call can see the results
		}
		if !ok || inMemory(v) {
			visible = true
		} else {
			assigned[v] = true
		}
	}
	var fixed func(x ir.Node) bool
	fixed = func(x ir.Node) bool {
		if _, ok := a.ready[x]; ok {
			return true
		}
		switch x := x.(type) {
		case *ir.Name:
			return x.Class == ir.PFUNC || !(visible && inMemory(x)) && !assigned[x]
		}
		for _, y := range children(x) {
			if m, ok := x.(*ir.IndexExpr); ok && a.keys[x] != nil && y == m.Index {
				continue
			}
			if !fixed(y) {
				return false
			}
		}
		switch x.Op() {
		case ir.OLITERAL, ir.ONIL, ir.ODOTTYPE, ir.OCONVIFACE, ir.OCONVNOP, ir.ODOT, ir.OPAREN:
			return true
		}
		return !visible // it may read memory
	}
	return (visible || x.Op() == ir.OINDEXMAP) && fixed(y)
}

// inMemory reports whether something may refer to the variable v itself.
func inMemory(v *ir.Name) bool {
	return v.Class == ir.PEXTERN || v.IsClosureVar() || v.Addrtaken() || byReference[v]
}

// byReference has the variables that closures share with the function that
// declares them.
var byReference map[*ir.Name]bool

func (in *interpreter) assignList(a *activation, n *ir.AssignListStmt) {
	in.early(a, n.Lhs...)
	switch n.Op() {
	case ir.OAS2:
		in.early(a, n.Rhs...)
		in.assignEach(a, n, n.Lhs, n.Rhs)
	case ir.OAS2FUNC:
		call := n.Rhs[0].(*ir.CallExpr)
		in.stmts(a, call.Init())
		in.early(a, children(call)...)
		results := in.callExpr(a, call)
		in.assign(a, n.Lhs, func(i int) ([]pointer, *types.Type) { return results[i], call.Fun.Type().Result(i).Type })
	default:
		in.stmts(a, n.Rhs[0].Init())
		in.early(a, children(n.Rhs[0])...)
		v := in.valueSkipInit(a, n.Rhs[0])
		in.assign(a, n.Lhs, func(i int) ([]pointer, *types.Type) {
			if i == 1 {
				return nil, types.Types[types.TBOOL]
			}
			return v, n.Rhs[0].Type()
		})
	}
}

func (in *interpreter) rangeStmt(a *activation, n *ir.RangeStmt) signal {
	body := func() signal { return in.stmts(a, n.Body) }
	vars := []ir.Node{n.Key, n.Value}
	unused := func(i int) bool { return vars[i] == nil || ir.IsBlank(vars[i]) }
	// find evaluates the operands of both variables, before one is assigned.
	var places []pointer
	find := func() {
		defer func(ready map[ir.Node][]pointer) { a.ready = ready }(a.ready)
		a.ready = make(map[ir.Node][]pointer)
		in.early(a, vars...)
		places = in.places(a, vars)
	}
	set := func(i int, v []pointer, t *types.Type) { in.assign1(vars[i], places[i], v, t) }
	number := func(i int) []pointer { return []pointer{{text: strconv.Itoa(i)}} }

	t := n.X.Type()
	var x []pointer
	if t.IsArray() && unused(1) {
		x = zero(t) // only the length matters
	} else {
		x = in.full(a, n.X)
	}
	var count int
	var next func(i int)
	switch {
	case t.IsInteger():
		// The noder replaces an array by its length if it can.
		count = int(ir.Int64Val(n.X))
		next = func(i int) { set(0, number(i), t) }
	case t.IsString():
		// All characters have one byte.
		count = len(x[0].text)
		next = func(i int) {
			set(0, number(i), types.Types[types.TINT])
			set(1, number(int(x[0].text[i])), types.RuneType)
		}
	case t.IsArray():
		count = int(t.NumElem())
		next = func(i int) {
			set(0, number(i), types.Types[types.TINT])
			set(1, slices.Clone(x[i:i+1]), t.Elem())
		}
	case t.IsSlice(), t.IsPtr():
		p := x[0]
		count = int(p.len)
		if t.IsPtr() {
			t = t.Elem()
			count = int(t.NumElem())
			p.elem *= int32(count)
		}
		next = func(i int) {
			// The element is read before the first assignment.
			p := p
			p.elem += int32(i)
			var v []pointer
			if !unused(1) && t.Elem().HasPointers() {
				v = in.load(p, t.Elem())
			}
			set(0, number(i), types.Types[types.TINT])
			set(1, v, t.Elem())
		}
	case t.IsMap():
		if x[0].mem != nil {
			// The order is random, but going forward is one way.
			m := x[0].mem
			for i := 0; ; i++ {
				in.log = append(in.log, logUse, m.id)
				for i < len(m.entries) && m.entries[i] == nil {
					i++
				}
				if len(m.entries) > 1 {
					in.unordered = true
				}
				if !in.choose(n, i < len(m.entries), int32(i)) {
					return sigNone
				}
				in.stmts(a, n.Init())
				find()
				e, k := m.entries[i], m.keyWords()
				key, elem := slices.Clone(e.words[:k]), slices.Clone(e.words[k:])
				if !unused(0) {
					in.access(logLoad, e, 0, int32(i), key)
				}
				if !unused(1) {
					in.access(logLoad, e, k, int32(i), elem)
				}
				set(0, key, t.Key())
				set(1, elem, t.Elem())
				if s := body(); s == sigBreak {
					return sigNone
				} else if s == sigReturn {
					return s
				}
			}
		}
	case t.IsChan():
		for {
			ch := x[0].mem
			if ch == nil || len(ch.entries) == 0 && !ch.closed {
				panic(abandoned{})
			}
			if !in.choose(n, len(ch.entries) != 0) {
				return sigNone
			}
			in.stmts(a, n.Init())
			v := in.receive(x[0], t)
			find()
			set(0, v, t.Elem())
			if s := body(); s == sigBreak {
				return sigNone
			} else if s == sigReturn {
				return s
			}
		}
	}
	for i := 0; in.choose(n, i < count, int32(i)); i++ {
		in.stmts(a, n.Init())
		find()
		next(i)
		if s := body(); s == sigBreak {
			break
		} else if s == sigReturn {
			return s
		}
	}
	return sigNone
}

func (in *interpreter) switchStmt(a *activation, n *ir.SwitchStmt) signal {
	var tag []pointer
	guard, _ := n.Tag.(*ir.TypeSwitchGuard)
	if guard != nil {
		tag = in.full(a, guard.X)
	} else if n.Tag != nil {
		tag = in.full(a, n.Tag)
	}
	matches := func(x ir.Node) bool {
		switch {
		case guard != nil:
			return in.choose(x, hasType(tag[0], in.asserted(a, x)))
		case tag != nil:
			return in.choose(x, tag[0].text == in.full(a, x)[0].text)
		}
		return in.cond(a, x)
	}
	run := -1
search:
	for i, c := range n.Cases {
		for _, x := range c.List {
			if matches(x) {
				run = i
				break search
			}
		}
	}
	if run < 0 {
		for i, c := range n.Cases {
			if len(c.List) == 0 {
				run = i
			}
		}
	}
	for run >= 0 {
		c := n.Cases[run]
		if c.Var != nil {
			v := tag
			if t := c.Var.Type(); !t.IsInterface() {
				v = in.unbox(tag[0], t)
			}
			a.env[c.Var] = variable(c.Var.Type(), v)
		}
		s := in.stmts(a, c.Body)
		if s != sigFall {
			if s == sigBreak {
				s = sigNone
			}
			return s
		}
		run++
	}
	return sigNone
}

// asserted returns the type that n names, where n is a type assertion or a
// case of a type switch. It is nil for the case nil. If the type depends on a
// type parameter, n itself has only the shape.
func (in *interpreter) asserted(a *activation, n ir.Node) *types.Type {
	var word ir.Node
	switch n := n.(type) {
	case *ir.DynamicTypeAssertExpr:
		if word = n.RType; word == nil {
			word = n.ITab
		}
	case *ir.DynamicType:
		if word = n.RType; word == nil {
			word = n.ITab
		}
	default:
		if ir.IsNil(n) {
			return nil
		}
		if n.Type().HasShape() {
			panic(fmt.Sprintf("%v: %v has the shape %v instead of a type", line(n), n.Op(), n.Type()))
		}
		return n.Type()
	}
	in.dynamic = true
	return in.value(a, word)[0].describes()
}

// converted returns the type of the operand of n, a conversion to an
// interface.
func (in *interpreter) converted(a *activation, n *ir.ConvExpr) *types.Type {
	if t := n.X.Type(); !t.HasShape() {
		return t
	}
	in.dynamic = true
	return in.value(a, n.TypeWord)[0].describes()
}

// hasType reports whether the dynamic type of x is t, or implements it. The
// interface has none if t is nil. The only type with methods is *node.
func hasType(x pointer, t *types.Type) bool {
	switch {
	case t == nil:
		return x.typ == nil
	case x.typ == nil:
		return false
	case t.IsInterface():
		return typecheck.Implements(x.typ, t)
	}
	return types.Identical(x.typ, t)
}

func (in *interpreter) selectStmt(a *activation, n *ir.SelectStmt) signal {
	type operands struct {
		ch  pointer
		typ *types.Type
		val []pointer
	}
	ops := make([]operands, len(n.Cases))
	var ready []int
	other := -1
	for i, c := range n.Cases {
		switch comm := c.Comm.(type) {
		case nil:
			other = i
		case *ir.SendStmt:
			ops[i].ch = in.full(a, comm.Chan)[0]
			ops[i].val = in.full(a, comm.Value)
			if ch := ops[i].ch.mem; ch != nil && (ch.closed || len(ch.entries) < ch.size) {
				ready = append(ready, i)
			}
		case *ir.AssignListStmt:
			x := comm.Rhs[0].(*ir.UnaryExpr).X
			ops[i] = operands{in.full(a, x)[0], x.Type(), nil}
			if ch := ops[i].ch.mem; ch != nil && (ch.closed || len(ch.entries) != 0) {
				ready = append(ready, i)
			}
		}
	}
	run := other
	if len(ready) != 0 {
		run = ready[in.rand.Intn(len(ready))]
		in.unordered = in.unordered || len(ready) > 1
	}
	if run < 0 {
		panic(abandoned{})
	}
	in.choose(n, true, int32(run))
	switch comm := n.Cases[run].Comm.(type) {
	case *ir.SendStmt:
		in.send(ops[run].ch, ops[run].val)
	case *ir.AssignListStmt:
		v := in.receive(ops[run].ch, ops[run].typ)
		in.stmts(a, comm.Init())
		// Each variable is assigned by a statement of its own.
		for i, x := range comm.Lhs {
			if !ir.IsBlank(x) {
				in.early(a, x)
				in.store(in.place(a, x), x.Type(), [][]pointer{v, nil}[i])
			}
		}
	}
	if s := in.stmts(a, n.Cases[run].Body); s != sigBreak {
		return s
	}
	return sigNone
}

func (in *interpreter) send(ch pointer, v []pointer) {
	switch {
	case ch.mem == nil:
		panic(abandoned{})
	case ch.mem.closed:
		panic(goPanic{})
	case len(ch.mem.entries) == ch.mem.size:
		panic(abandoned{})
	}
	e := in.entry(ch.mem)
	in.access(logStore, e, 0, 0, v)
	copy(e.words, v)
}

func (in *interpreter) receive(ch pointer, t *types.Type) []pointer {
	switch {
	case ch.mem == nil:
		panic(abandoned{})
	case len(ch.mem.entries) != 0:
		e := ch.mem.entries[0]
		ch.mem.entries = ch.mem.entries[1:]
		in.access(logLoad, e, 0, 0, e.words)
		return e.words
	case ch.mem.closed:
		return zero(t.Elem())
	}
	panic(abandoned{})
}

func (in *interpreter) cond(a *activation, n ir.Node) bool {
	in.step()
	in.stmts(a, n.Init())
	switch n.Op() {
	case ir.OANDAND:
		n := n.(*ir.LogicalExpr)
		return in.cond(a, n.X) && in.cond(a, n.Y)
	case ir.OOROR:
		n := n.(*ir.LogicalExpr)
		return in.cond(a, n.X) || in.cond(a, n.Y)
	case ir.ONOT:
		return !in.cond(a, n.(*ir.UnaryExpr).X)
	case ir.OPAREN:
		return in.cond(a, n.(*ir.ParenExpr).X)
	case ir.OEQ, ir.ONE:
		n := n.(*ir.BinaryExpr)
		defer func(ready map[ir.Node][]pointer) { a.ready = ready }(a.ready)
		a.ready = make(map[ir.Node][]pointer)
		in.early(a, n.X, n.Y)
		x, y := in.value(a, n.X)[0], in.value(a, n.Y)[0]
		same := x.mem == y.mem && x.off == y.off && x.elem == y.elem
		if n.X.Type().IsString() {
			same = x.text == y.text
		}
		return in.choose(n, same == (n.Op() == ir.OEQ))
	case ir.ONAME:
		yes := in.rand.Intn(2) == 0
		in.tosses.WriteByte("01"[bool2int(yes)])
		return in.choose(n, yes)
	}
	panic(fmt.Sprintf("condition %v", n.Op()))
}

// children returns the operands of n, without the statements that come
// before it.
func children(n ir.Node) (list []ir.Node) {
	skip := len(n.Init())
	ir.DoChildren(n, func(x ir.Node) bool {
		if skip > 0 {
			skip--
		} else {
			list = append(list, x)
		}
		return false
	})
	return list
}

// full evaluates an expression that is not part of a larger one.
func (in *interpreter) full(a *activation, n ir.Node) []pointer {
	defer func(ready map[ir.Node][]pointer) { a.ready = ready }(a.ready)
	a.ready = make(map[ir.Node][]pointer)
	in.early(a, n)
	return in.value(a, n)
}

// early evaluates those parts of the expressions in list that the compiled
// program does before anything else in the statement, which are the calls
// and a few others. What is left, in particular the use of variables, sees
// all their effects.
func (in *interpreter) early(a *activation, list ...ir.Node) {
	for _, n := range list {
		if n == nil {
			continue
		}
		in.stmts(a, n.Init())
		now := false
		switch n.Op() {
		case ir.OMAPLIT:
			// Each entry is a statement of its own.
			a.ready[n] = in.valueSkipInit(a, n)
			continue
		case ir.OCALLFUNC, ir.OCALLINTER, ir.OAPPEND, ir.OCOPY, ir.OMIN, ir.OMAX, ir.ONEW, ir.OMAKESLICE, ir.OMAKEMAP, ir.OMAKECHAN,
			ir.OSLICE, ir.OSLICEARR, ir.OSLICESTR, ir.OSLICE3, ir.OSLICE3ARR, ir.ORECV, ir.ORECOVER, ir.OSTR2BYTES:
			now = true
		case ir.ODOTTYPE:
			now = !types.IsDirectIface(n.Type())
		case ir.OINDEXMAP:
			// The lookup uses the bytes without a copy.
			n := n.(*ir.IndexExpr)
			key := n.Index
			if x, ok := key.(*ir.CompLitExpr); ok && len(x.List) == 1 {
				key = x.List[0].(*ir.StructKeyExpr).Value
			}
			now = !n.Assigned && key.Op() == ir.OBYTES2STR
		}
		in.early(a, children(n)...)
		if x, ok := n.(*ir.IndexExpr); ok && x.X.Type().IsMap() {
			in.saveKey(a, x, x.Index)
		}
		if n.Op() == ir.OCONVIFACE {
			// A struct is converted by address, and needs one.
			x := n.(*ir.ConvExpr).X
			if x.Type().IsStruct() && !ir.IsAddressable(x) {
				a.ready[x] = in.value(a, x)
			}
		}
		if now {
			a.ready[n] = in.valueSkipInit(a, n)
		}
	}
}

// saveKey evaluates the key that n uses, early, if it needs a variable. The
// run-time system takes the only string of a struct, so that is converted.
// It takes the address of an interface or a larger struct.
func (in *interpreter) saveKey(a *activation, n, key ir.Node) {
	t := key.Type()
	if t.IsStruct() && t.NumFields() == 1 || (t.IsStruct() || t.IsInterface()) && !ir.IsAddressable(key) {
		a.keys[n] = slices.Clone(in.value(a, key))
	}
}

func (in *interpreter) key(a *activation, n, key ir.Node) []pointer {
	if v, ok := a.keys[n]; ok {
		return v
	}
	return in.value(a, key)
}

// place returns the address of an assignable expression. The parts that
// are done early must have been.
func (in *interpreter) place(a *activation, n ir.Node) pointer {
	switch n := n.(type) {
	case *ir.Name:
		if s := readOnly(n); s != nil {
			return pointer{mem: staticData(s)}
		}
		if n.Class == ir.PEXTERN {
			return pointer{mem: in.globals, off: globalOffset(n.Type())}
		}
		return pointer{mem: a.env[n]}
	case *ir.LinksymOffsetExpr:
		return pointer{mem: staticData(n.Linksym)} // a type descriptor
	case *ir.ParenExpr:
		return in.place(a, n.X)
	case *ir.SelectorExpr:
		var p pointer
		t := n.X.Type()
		if n.Op() == ir.ODOTPTR {
			p, t = in.value(a, n.X)[0], t.Elem()
		} else {
			p = in.place(a, n.X)
		}
		for _, f := range t.Fields() {
			if f.Sym == n.Selection.Sym {
				break
			}
			p.off += int32(len(shapeOf(f.Type)))
		}
		return p
	case *ir.StarExpr:
		return in.value(a, n.X)[0]
	case *ir.IndexExpr:
		if n.X.Type().IsMap() {
			return in.mapEntry(a, n, true)
		}
		i := int32(ir.Int64Val(n.Index))
		if n.X.Type().IsArray() {
			p := in.place(a, n.X)
			p.elem = p.elem*int32(n.X.Type().NumElem()) + i
			return p
		}
		p := in.value(a, n.X)[0]
		if i >= p.len {
			return pointer{} // the access panics
		}
		p.elem += i
		return p
	}
	panic(fmt.Sprintf("place %v", n.Op()))
}

// mapEntry returns the address of a map element. If the map has none and
// it is to be assigned, the assignment adds it.
func (in *interpreter) mapEntry(a *activation, n *ir.IndexExpr, add bool) pointer {
	m, key := in.value(a, n.X)[0].mem, in.key(a, n, n.Index)
	if add {
		in.keys = append(in.keys, mapKey{key, n})
		return pointer{mem: m, off: -1, len: int32(len(in.keys) - 1)}
	}
	if unhashable(n.X.Type().Key(), key) {
		in.choose(n, false, noKey)
		panic(goPanic{})
	}
	if m != nil {
		if i := m.find(key); i >= 0 {
			in.choose(n, true, i)
			return pointer{mem: m.entries[i], off: m.keyWords(), elem: 0, len: i}
		}
	}
	in.choose(n, false)
	return pointer{}
}

// A mapKey is the key of a map element that is to be assigned.
type mapKey struct {
	key  []pointer
	node ir.Node
}

// insert returns the address of the map element for key, which it adds if
// necessary.
func (in *interpreter) insert(m *memory, key []pointer, n ir.Node) pointer {
	if m == nil || unhashable(m.typ.Key(), key) {
		in.choose(n, false, noKey)
		panic(goPanic{})
	}
	at := m.find(key)
	found := at >= 0
	if !found {
		at = int32(len(m.entries))
		in.entry(m)
	}
	in.choose(n, found, at)
	e := m.entries[at]
	in.access(logStore, e, 0, at, key)
	copy(e.words, key)
	return pointer{mem: e, off: m.keyWords(), len: at}
}

func (in *interpreter) load(p pointer, t *types.Type) []pointer {
	if p.mem == nil {
		panic(goPanic{})
	}
	vals := read(p, shapeOf(t))
	in.access(logLoad, p.mem, p.off, p.elem, vals)
	if in.watch != nil && (p.found || p.mem.kind == memGlobal) {
		for i := range vals {
			vals[i].found = true
		}
	}
	return vals
}

func (in *interpreter) store(p pointer, t *types.Type, vals []pointer) {
	if len(shapeOf(t)) == 0 {
		vals = nil // a number
	}
	if p.off < 0 {
		k := in.keys[p.len]
		p = in.insert(p.mem, k.key, k.node)
	}
	if p.mem == nil {
		panic(goPanic{})
	}
	if p.mem.kind == memEntry {
		in.access(logStore, p.mem, p.off, p.len, vals)
		copy(p.mem.words[p.off:], vals)
		return
	}
	if len(shapeOf(t)) == 0 {
		return
	}
	in.access(logStore, p.mem, p.off, p.elem, vals)
	if in.watch != nil {
		in.watch.store(in, p, int32(len(shapeOf(t))))
	}
	write(p, shapeOf(t), vals)
}

// value evaluates what early has left of an expression.
func (in *interpreter) value(a *activation, n ir.Node) []pointer {
	if v, ok := a.ready[n]; ok {
		return v
	}
	return in.valueSkipInit(a, n)
}

func (in *interpreter) valueSkipInit(a *activation, n ir.Node) []pointer {
	defer func(at ir.Node) { in.at = at }(in.at)
	in.at = n
	switch n.Op() {
	case ir.OLITERAL:
		if n.Type().IsString() {
			return []pointer{{text: ir.StringVal(n)}}
		}
		return nil
	case ir.ONIL:
		return []pointer{{}}
	case ir.OPAREN:
		return in.value(a, n.(*ir.ParenExpr).X)
	case ir.OCONVNOP:
		x := n.(*ir.ConvExpr).X
		if x.Type().IsUintptr() && n.Type().IsPtr() {
			// A word of a dictionary, which is the address of other
			// read-only data.
			return []pointer{{mem: staticData(in.place(a, x).target())}}
		}
		return in.value(a, x)
	case ir.OSLICE2ARRPTR:
		p := in.value(a, n.(*ir.ConvExpr).X)[0]
		if p.elem != 0 {
			// The address of an array counts in arrays, and this one could be
			// in the middle of one.
			panic(abandoned{})
		}
		if !in.choose(n, int64(p.len) >= n.Type().Elem().NumElem()) {
			panic(goPanic{})
		}
		p.len = 0
		return []pointer{p}
	case ir.OCONVIFACE:
		n := n.(*ir.ConvExpr)
		v := in.value(a, n.X)
		if n.X.Type().IsInterface() {
			return v
		}
		return in.box(v, in.converted(a, n), n.X.Op() == ir.OLITERAL)
	case ir.OINDEXMAP:
		n := n.(*ir.IndexExpr)
		p := in.mapEntry(a, n, false)
		if p.mem == nil {
			return zero(n.Type())
		}
		vals := read(p, shapeOf(n.Type()))
		in.access(logLoad, p.mem, p.off, p.len, vals)
		return vals
	case ir.ONAME, ir.ODOT, ir.ODOTPTR, ir.ODEREF, ir.OINDEX:
		if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC {
			return []pointer{{mem: &memory{kind: memClosure, fn: name.Func}}}
		}
		if x, ok := n.(*ir.SelectorExpr); ok && x.Op() == ir.ODOT && !ir.IsAddressable(x.X) {
			// A field of a value.
			v, off := in.value(a, x.X), int32(0)
			for _, f := range x.X.Type().Fields() {
				if f.Sym == x.Selection.Sym {
					return v[off:][:total(shapeOf(f.Type))]
				}
				off += total(shapeOf(f.Type))
			}
		}
		return in.load(in.place(a, n), n.Type())
	case ir.OMETHEXPR:
		return []pointer{{mem: &memory{kind: memClosure, expr: n.(*ir.SelectorExpr)}}}
	case ir.OADDR:
		p := in.place(a, n.(*ir.AddrExpr).X)
		if p.mem == nil {
			panic(goPanic{})
		}
		return []pointer{p}
	case ir.ONEW:
		return []pointer{{mem: in.alloc(memHeap, n.Type().Elem(), 1)}}
	case ir.OPTRLIT:
		x := n.(*ir.AddrExpr).X
		vals := in.value(a, x)
		p := pointer{mem: in.alloc(memHeap, x.Type(), 1)}
		in.store(p, x.Type(), vals)
		return []pointer{p}
	case ir.OSTRUCTLIT:
		vals := zero(n.Type())
		for _, x := range n.(*ir.CompLitExpr).List {
			x := x.(*ir.StructKeyExpr)
			off := int32(0)
			for _, f := range n.Type().Fields() {
				if f.Sym == x.Field.Sym {
					break
				}
				off += total(shapeOf(f.Type))
			}
			copy(vals[off:], in.value(a, x.Value))
		}
		return vals
	case ir.OARRAYLIT:
		vals := zero(n.Type())
		for i, x := range n.(*ir.CompLitExpr).List {
			copy(vals[i:], in.value(a, x))
		}
		return vals
	case ir.OSLICELIT:
		n := n.(*ir.CompLitExpr)
		p := pointer{mem: in.alloc(memHeap, n.Type().Elem(), int32(len(n.List))), len: int32(len(n.List))}
		for i, x := range n.List {
			// New storage is zero already.
			if v := in.value(a, x); !ir.IsNil(x) {
				in.store(pointer{mem: p.mem, elem: int32(i)}, n.Type().Elem(), v)
			}
		}
		return []pointer{p}
	case ir.OMAPLIT:
		m := in.table(memMap, n.Type())
		for _, x := range n.(*ir.CompLitExpr).List {
			x := x.(*ir.KeyExpr)
			in.early(a, x.Key)
			in.saveKey(a, x, x.Key)
			in.early(a, x.Value)
			key := in.key(a, x, x.Key)
			v := in.value(a, x.Value)
			in.store(in.insert(m, key, x), n.Type().Elem(), v)
		}
		return []pointer{{mem: m}}
	case ir.OMAKESLICE:
		n := n.(*ir.MakeExpr)
		size := int32(ir.Int64Val(n.Len))
		room := size
		if n.Cap != nil {
			room = int32(ir.Int64Val(n.Cap))
		}
		return []pointer{{mem: in.alloc(memHeap, n.Type().Elem(), room), len: size}}
	case ir.OMAKEMAP:
		return []pointer{{mem: in.table(memMap, n.Type())}}
	case ir.OMAKECHAN:
		m := in.table(memChan, n.Type())
		m.size = int(ir.Int64Val(n.(*ir.MakeExpr).Len))
		return []pointer{{mem: m}}
	case ir.OSLICE, ir.OSLICEARR:
		return []pointer{in.slice(a, n.(*ir.SliceExpr))}
	case ir.OAPPEND:
		return []pointer{in.append(a, n.(*ir.CallExpr))}
	case ir.OCOPY:
		n := n.(*ir.BinaryExpr)
		dst, src := in.value(a, n.X)[0], in.value(a, n.Y)[0]
		size := min(dst.len, src.len)
		in.choose(n, true, size)
		if !isBytes(n.X.Type()) {
			in.move(dst, src, size)
		}
		return nil
	case ir.OCLEAR:
		x := n.(*ir.UnaryExpr).X
		if p := in.value(a, x)[0]; p.mem != nil {
			if x.Type().IsMap() {
				clear(p.mem.entries)
			}
			for i := range p.len {
				in.store(pointer{mem: p.mem, off: p.off, elem: p.elem + i}, x.Type().Elem(), zero(x.Type().Elem()))
			}
		}
		return nil
	case ir.ODELETE:
		args := n.(*ir.CallExpr).Args
		m, key := in.value(a, args[0])[0].mem, in.value(a, args[1])
		if unhashable(args[0].Type().Key(), key) {
			in.choose(n, false, noKey)
			panic(goPanic{})
		}
		at := int32(-1)
		if m != nil {
			if at = m.find(key); at >= 0 {
				m.entries[at] = nil
			}
		}
		in.choose(n, at >= 0, at)
		return nil
	case ir.OCLOSE:
		ch := in.value(a, n.(*ir.UnaryExpr).X)[0]
		if ch.mem == nil || ch.mem.closed {
			panic(goPanic{})
		}
		ch.mem.closed = true
		return nil
	case ir.ORECV:
		x := n.(*ir.UnaryExpr).X
		return in.receive(in.value(a, x)[0], x.Type())
	case ir.OADDSTR:
		var list []pointer
		for _, x := range n.(*ir.AddStringExpr).List {
			list = append(list, in.value(a, x)[0])
		}
		return []pointer{in.concat(n, list)}
	case ir.OSTR2BYTES, ir.OBYTES2STR:
		s := in.value(a, n.(*ir.ConvExpr).X)[0]
		p := pointer{text: s.text}
		if n.Op() == ir.OSTR2BYTES {
			p.len = int32(len(s.text))
		}
		share := mayShare[n] && in.rand.Intn(2) == 0
		// Short strings are in read-only storage.
		made := !share && (n.Op() == ir.OSTR2BYTES || len(s.text) > 1)
		switch in.choose(n, made, int32(bool2int(share))); {
		case made:
			p.mem = in.alloc(memHeap, nil, 0)
		case share:
			p.mem = s.mem
		}
		return []pointer{p}
	case ir.OMIN, ir.OMAX:
		var best pointer
		for i, x := range n.(*ir.CallExpr).Args {
			if v := in.value(a, x)[0]; i == 0 || v.text < best.text == (n.Op() == ir.OMIN) && v.text != best.text {
				best = v
			}
		}
		in.choose(n, true, best.number())
		return []pointer{best}
	case ir.OCLOSURE:
		fn := n.(*ir.ClosureExpr).Func
		if len(fn.ClosureVars) == 0 {
			return []pointer{{mem: &memory{kind: memClosure, fn: fn}}}
		}
		m := in.alloc(memClosure, nil, 0)
		m.fn, m.env = fn, make(map[*ir.Name]*memory)
		for _, cv := range fn.ClosureVars {
			m.env[cv] = a.env[cv.Outer]
		}
		return []pointer{{mem: m}}
	case ir.OMETHVALUE:
		n := n.(*ir.SelectorExpr)
		v := in.value(a, n.X)
		fn := method(n, v[0])
		if n.X.Type().IsInterface() {
			in.choices = append(in.choices, choice{node: n, yes: fn != nil, fn: fn})
			if fn == nil {
				panic(goPanic{})
			}
		}
		if n.X.Type().IsInterface() {
			v = concrete(v)
		}
		m := in.alloc(memClosure, nil, 0)
		m.fn, m.bound, m.receiver = fn, true, append([]pointer(nil), v...)
		return []pointer{{mem: m}}
	case ir.ODOTTYPE, ir.ODOTTYPE2, ir.ODYNAMICDOTTYPE, ir.ODYNAMICDOTTYPE2:
		x := in.value(a, children(n)[0])[0]
		if !in.choose(n, hasType(x, in.asserted(a, n))) {
			if n.Op() == ir.ODOTTYPE || n.Op() == ir.ODYNAMICDOTTYPE {
				panic(goPanic{})
			}
			return zero(n.Type())
		}
		if n.Type().IsInterface() {
			return []pointer{x}
		}
		return in.unbox(x, n.Type())
	case ir.OCALLFUNC, ir.OCALLINTER:
		results := in.callExpr(a, n.(*ir.CallExpr))
		if len(results) == 0 {
			return nil
		}
		return results[0]
	case ir.OPANIC:
		panic(goPanic{in.value(a, n.(*ir.UnaryExpr).X)[0]})
	case ir.ORECOVER:
		if a.deferring == nil || !a.deferring.panicking {
			return []pointer{{}}
		}
		a.deferring.panicking = false
		return []pointer{a.deferring.value}
	}
	panic(fmt.Sprintf("expression %v", n.Op()))
}

// method returns the method that n selects, given its receiver.
func method(n *ir.SelectorExpr, recv pointer) *ir.Func {
	if !n.X.Type().IsInterface() {
		return ir.MethodExprName(n).Func
	}
	if recv.typ == nil {
		return nil
	}
	for _, m := range recv.typ.Elem().Methods() {
		if m.Sym.Name == n.Sel.Name {
			return m.Nname.(*ir.Name).Func
		}
	}
	panic("no such method")
}

// concrete returns the receiver that a method gets, given the interface that
// it is called through. All dynamic types with methods are pointers.
func concrete(v []pointer) []pointer {
	x := v[0]
	x.typ = nil
	return []pointer{x}
}

// receiver returns the receiver for the method that the method expression n
// names, given the first operand of the call. It follows pointers and
// embedded fields. There are no embedded structs in the random program, so
// it never needs the address of a field.
func receiver(n *ir.SelectorExpr, v []pointer, load func(pointer, *types.Type) []pointer) []pointer {
	t := n.X.Type()
	for !types.Identical(t, n.Selection.Type.Recv().Type) {
		if t.IsPtr() {
			t = t.Elem()
			v = load(v[0], t)
			continue
		}
		off := int32(0)
		for _, f := range t.Fields() {
			size := total(shapeOf(f.Type))
			if f.Embedded != 0 {
				t, v = f.Type, v[off:off+size]
				break
			}
			off += size
		}
	}
	return v
}

func (in *interpreter) callExpr(a *activation, n *ir.CallExpr) [][]pointer {
	var fn *ir.Func
	var closure *memory
	var args [][]pointer
	if n.Op() == ir.OCALLINTER {
		sel := n.Fun.(*ir.SelectorExpr)
		recv := in.value(a, sel.X)
		fn = method(sel, recv[0])
		args = append(args, concrete(recv))
	} else if f := in.value(a, n.Fun)[0]; f.mem != nil {
		if f.mem.kind == memStatic {
			fn = f.function() // a method of a type argument
		} else {
			fn, closure = f.mem.fn, f.mem
		}
	}
	for _, x := range n.Args {
		args = append(args, in.value(a, x))
	}
	dynamic := n.Op() == ir.OCALLINTER
	if closure != nil && closure.expr != nil {
		if dynamic = closure.expr.X.Type().IsInterface(); dynamic {
			fn = method(closure.expr, args[0][0])
			args[0] = concrete(args[0])
		} else {
			fn = ir.MethodExprName(closure.expr).Func
			args[0] = receiver(closure.expr, args[0], in.load)
		}
	}
	if dynamic {
		in.choices = append(in.choices, choice{node: n, yes: fn != nil, fn: fn})
	}
	if fn == nil {
		panic(goPanic{})
	}
	results, failed := in.call(fn, closure, args, nil)
	if failed {
		panic(goPanic{in.thrown})
	}
	return results
}

// box converts v, a value of type t, to an interface.
func (in *interpreter) box(v []pointer, t *types.Type, constant bool) []pointer {
	if t.HasShape() {
		panic(fmt.Sprintf("the dynamic type of an interface is unknown: it has the shape %v", t))
	}
	if types.IsDirectIface(t) {
		x := v[0]
		x.typ = t
		return []pointer{x}
	}
	if constant {
		return []pointer{{typ: t, text: v[0].text}}
	}
	m := in.alloc(memHeap, t, 1)
	in.store(pointer{mem: m}, t, v)
	x := pointer{mem: m, typ: t}
	if t.IsInteger() {
		x.text = v[0].text
	}
	return []pointer{x}
}

func (in *interpreter) unbox(x pointer, t *types.Type) []pointer {
	switch {
	case types.IsDirectIface(t):
		x.typ = nil
		return []pointer{x}
	case x.mem == nil:
		return []pointer{{text: x.text}}
	}
	return in.load(x, t)
}

// concat follows runtime.concatstrings: if only one operand has a length,
// the result is that operand.
func (in *interpreter) concat(n ir.Node, list []pointer) pointer {
	var only pointer
	text, count := "", 0
	for _, x := range list {
		if x.text != "" {
			only = x
			count++
		}
		text += x.text
	}
	if len(text) > 100 {
		panic(abandoned{})
	}
	if in.choose(n, count > 1, only.number()) {
		only = pointer{mem: in.alloc(memHeap, nil, 0), text: text}
	}
	return only
}

func (in *interpreter) slice(a *activation, n *ir.SliceExpr) pointer {
	p := in.value(a, n.X)[0]
	room := p.len
	switch {
	case n.Op() == ir.OSLICEARR:
		if p.mem == nil {
			in.choose(n, false)
			panic(goPanic{})
		}
		room = int32(n.X.Type().Elem().NumElem())
		p.elem *= room
		p.len = room
	case p.mem != nil:
		room = capacity(p)
	}
	lo, hi := int32(0), p.len
	if n.Low != nil {
		lo = int32(ir.Int64Val(n.Low))
	}
	if n.High != nil {
		hi = int32(ir.Int64Val(n.High))
	}
	if !in.choose(n, lo <= hi && hi <= room, lo, hi-lo) {
		panic(goPanic{})
	}
	p.elem += lo
	p.len = hi - lo
	return p
}

// capacity returns the capacity of a slice. A slice of an array has that
// of the array, which is in larger storage.
func capacity(p pointer) int32 {
	n := p.mem.count * p.mem.shape[p.off]
	return n - p.elem
}

func (in *interpreter) append(a *activation, n *ir.CallExpr) pointer {
	s := in.value(a, n.Args[0])[0]
	elem := n.Type().Elem()
	var vals []pointer
	if n.IsDDD {
		if t := in.value(a, n.Args[1])[0]; t.len != 0 {
			for i := range t.len {
				vals = append(vals, t.mem.at(t.off, t.elem+i, 1)[0])
			}
		}
	} else {
		for _, x := range n.Args[1:] {
			vals = append(vals, in.value(a, x)[0])
		}
	}
	old, size := s.len, s.len+int32(len(vals))
	room := int32(0)
	if s.mem != nil {
		room = capacity(s)
	}
	grow := size > room
	if grow {
		room = grownCapacity(size, room)
	}
	in.choices = append(in.choices, choice{node: n, yes: grow, n: old, m: size, room: room})
	if grow {
		grown := in.alloc(memHeap, elem, room)
		for i := range old {
			grown.words[i] = s.mem.at(s.off, s.elem+i, 1)[0]
		}
		s = pointer{mem: grown}
	}
	for i, x := range vals {
		in.store(pointer{mem: s.mem, off: s.off, elem: s.elem + old + int32(i)}, elem, []pointer{x})
	}
	s.len = size
	return s
}

// grownCapacity returns the capacity that append gives to a new array of
// pointers.
func grownCapacity(size, old int32) int32 {
	n := max(size, 2*old)
	if n > 60 {
		panic(abandoned{})
	}
	// Up to 32 bytes, size classes are multiples of 8 bytes, and then of 16.
	if n > 4 {
		n += n % 2
	}
	return n
}

// move copies size elements between slices.
func (in *interpreter) move(dst, src pointer, size int32) {
	vals := make([]pointer, size)
	for i := range size {
		vals[i] = src.mem.at(src.off, src.elem+i, 1)[0]
	}
	for i, x := range vals {
		elem := dst.elem + int32(i)
		in.access(logStore, dst.mem, dst.off, elem, []pointer{x})
		dst.mem.at(dst.off, elem, 1)[0] = x
	}
}
