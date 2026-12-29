// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A lowering changes one function so that it releases storage as the solver
// has planned.
//
// For each site, and each cell that can be responsible for its storage, the
// function gets a hidden variable, the owner. It has a pointer into the storage
// while the cell is responsible for some, and is nil otherwise. So a release
// does not have to know on which path control got there. The owner does not
// follow assignments to the word of the cell. It changes only where the plan
// says so.
//
// A step moves the responsibility from one cell to another. The events of one
// statement can make several steps, also through temporaries that only the
// graph has. They are put together, and take effect after the statement: first
// the owners get their new values, and then the storage that has lost its owner
// is released.
//
// Where storage goes can depend on a value. After p = f(p), it still belongs to
// p if f has returned its operand, and to nobody otherwise. Then the function
// compares pointers after the statement. The first of the possible new owners
// that refers to the storage is responsible for it. That is right for any of
// them, because the plan expects that each may be, and does not release the
// storage while another one can refer to it. If none does, it is released, or
// kept in the hidden slot, as the plan says.
//
// An append or a concatenation can use the storage of an operand instead of new
// storage. The function saves pointers to the operands before the statement. If
// the result is in none of them, there is new storage, which gets its owner.
//
// A function can also return new storage in some cases and older storage in
// others. It then tells its caller each time which results are new. This is the last
// thing that it does. The caller asks directly after the statement. See tell.go.
//
// What the owners have when control leaves the function is released by the
// epilogue, after the results have their values. In a function with a defer
// statement the epilogue is a deferred function itself, see deferEpilogue. In
// others, a panic leaks what the owners have.
//
// The release of a map needs its type. So the owner of a map has the type of the
// map, and that of what an interface from a call refers to is an interface, too.
//
// A map that does not escape is in the frame, but its tables may be in the heap.
// The plan is not used for it, see frameMap.
//
// Some steps cannot be lowered. Then the site is left out as a whole, and its
// storage leaks. This has no influence on other sites, since no owner ever has
// the storage of two sites.
type lowering struct {
	*solver
	lowered
	plan     [][]step   // by site, in the order of events
	leaving  [][]step   // by site, when control is on its way out of the function
	owners   []*ir.Name // of all sites
	prologue ir.Nodes   // code for the entry, after the owners are nil
	edits    map[position]*edit
	last     []ending
	copies   [][2]*ir.Name       // results, and the heap variables that they get their values from at last
	answers  map[*Event]*ir.Name // by call: which results are new storage. See ask.
}

// An ending says what the epilogue does with the storage of an owner. If one of
// the results refers to it, the caller takes over, and may have to be told so.
// Otherwise the epilogue releases it, if release is set.
type ending struct {
	owner   *ir.Name
	results []int32
	release bool
}

// lowered counts the sites of a function whose storage may be in the heap.
type lowered struct {
	fn       *ir.Func
	released int // released by the function, perhaps not on all paths
	passed   int // always returned, or kept because the function does not return
	compared int // calls that compare pointers
	left     []omission
}

// An omission says why the storage of a site is not released.
type omission struct {
	why  string
	node ir.Node
}

const (
	whyMaybe    = "may be older storage"
	whyAsk      = "nothing asks the callee whether it is new storage"
	whyAny      = "interface that is in no variable after the call"
	whyUnknown  = "result of a call that does not say who owns it"
	whyValue    = "nothing tells who is the next owner"
	whyEarlier  = "owned by an earlier instance of a variable"
	whyElements = "owned by one of several words that are not told apart"
	whyObject   = "owned by another object"
	whyHead     = "changes its owner in the head of a statement"
	whyPanic    = "the statement that changes its owner may panic after that"
	whyUnnamed  = "no variable refers to it after the statement"
	whyTail     = "function that ends with a tail call"
	whyPragma   = "function with go:nosplit or go:norace"
)

// A stretch is a sequence of events with a common position for code after it.
type stretch struct {
	at     position
	pos    src.XPos // for that code
	only   bool     // control gets to the position only from here
	failed int      // number of the last event that can fail
	call   *Event   // the last call, or nil
}

// A step moves the responsibility for storage of a site from one cell to
// another, or may do so if an event has several steps from the cell. Like for
// the solver, heldParked and heldFrame are cells.
type step struct {
	site     siteID
	from, to int32
	why      string // it cannot be lowered, for this reason
	event    *Event
	num      int // of the event
	stretch  *stretch
}

const (
	created  int32 = -1 - iota // in place of from: the storage is new
	released                   // in place of to: nobody is responsible any more
)

// lower makes the functions of the package release storage.
func (p *program) lower() {
	var list []*lowered
	for _, r := range p.order {
		l := &lowering{solver: r.solved, lowered: lowered{fn: r.fn}, edits: make(map[position]*edit), answers: make(map[*Event]*ir.Name)}
		if r.solved != nil {
			ir.WithFunc(r.fn, l.function)
		} else {
			ir.VisitList(r.fn.Body, func(n ir.Node) {
				if _, ok := allocates(n); ok && !inFrame(n) {
					l.leave(classNotAnalyzed.String(), r.failed.node)
				}
			})
		}
		list = append(list, &l.lowered)
	}
	if base.Debug.Lifetime != 0 {
		reportLowered(list)
	}
}

func (l *lowered) leave(why string, n ir.Node) { l.left = append(l.left, omission{why, n}) }

func (l *lowering) function() {
	why, node := l.restricted()
	if why == "" {
		l.collect()
	}
	for id, site := range l.Sites {
		rep := l.solver.report(siteID(id))
		switch f := l.facts[id]; {
		case site.frame || rep == nil || !f.created && site.Kind != siteCall:
			// It creates nothing in the heap.
		case !f.created:
			l.leave(whyUnknown, site.Node)
		case rep.class > classBounded:
			l.leave(rep.class.String(), site.Node)
		case why != "":
			l.leave(why, node)
		case isFrameMap(site):
			l.frameMap(siteID(id))
		default:
			l.site(siteID(id))
		}
	}
	if len(l.owners) != 0 || l.effect.signals {
		l.rewrite()
	}
}

// collect lists the steps of all sites.
func (l *lowering) collect() {
	l.plan, l.leaving = make([][]step, len(l.Sites)), make([][]step, len(l.Sites))
	planned := make(map[*Event][]step)
	add := func(k ownerKey, to int32, why string) {
		planned[k.event] = append(planned[k.event], step{site: l.info(k.obj).site, from: k.cell, to: to, why: why})
	}
	for k := range l.unsure {
		add(k, k.cell, "")
	}
	for k := range l.inexact {
		add(k, k.cell, whyElements)
	}
	for k, to := range l.moves {
		for _, c := range to {
			add(k, c, "")
		}
	}
	for k, d := range l.decisions {
		if d.action == actHeap {
			add(k, k.cell, whyObject)
			continue
		}
		taken := k.event.Op == OpReturn && slices.Contains(d.cells, k.cell)
		if taken && !slices.ContainsFunc(d.cells, l.told) {
			add(k, k.cell, "") // a result, for which the caller takes over
			continue
		}
		for _, c := range d.cells {
			add(k, c, "")
		}
		switch {
		case taken:
			// Which of the results refers to the storage matters, but one does.
		case d.action == actPark:
			add(k, heldParked, "")
		default:
			add(k, released, "")
		}
	}

	stretches := make(map[position]*stretch)
	num := 0
	for _, b := range l.Blocks {
		if l.entry[b.ID] == nil || b == l.Fail && l.Caught == nil {
			continue // without a deferred function, nothing can be released after a panic
		}
		steps := l.plan
		if b.Leaving {
			steps = l.leaving
		}
		var cur *stretch
		for _, e := range b.Events {
			num++
			if cur == nil || cur.at != e.At {
				cur = &stretch{at: e.At, pos: l.pos(e.At), only: e.At.List != nil}
				if other := stretches[e.At]; other != nil {
					cur.only, other.only = false, false
				}
				stretches[e.At] = cur
			}
			if e.Op != OpEnd {
				cur.pos = e.Node.Pos()
			}
			if e.Fail {
				cur.failed = num
			}
			if e.Op == OpCall {
				cur.call = e
			}
			list := planned[e]
			l.eachNew(e, func(site siteID, cell int32) {
				list = append(list, step{site: site, from: created, to: cell})
			})
			l.check(list)
			for _, s := range list {
				s.event, s.num, s.stretch = e, num, cur
				steps[s.site] = append(steps[s.site], s)
			}
		}
	}
}

// pos returns the line of the statement before a position, which is where the
// variables end that go out of scope there.
func (l *lowering) pos(at position) src.XPos {
	if at.List == nil || len(*at.List) == 0 {
		return l.Fn.Endlineno
	}
	return (*at.List)[max(at.Index-1, 0)].Pos()
}

// eachNew calls f for each site that e creates storage of, with the cell that
// is responsible for it at first.
func (l *lowering) eachNew(e *Event, f func(siteID, int32)) {
	switch e.Op {
	case OpAlloc:
		f(e.Site, l.cells(e.Dst).lo)
	case OpDecl:
		if site := l.Slots[e.Slots[0]].variable; site != noSite {
			f(site, heldFrame)
		}
	case OpCall:
		for i, r := range e.Call.Results {
			for k, site := range e.Call.Sites[i] {
				if l.facts[site].created {
					f(site, l.cells(r).lo+int32(k))
				}
			}
		}
	}
}

// check sorts the steps of one event, because they come from maps, and marks
// those that cannot be lowered.
func (l *lowering) check(list []step) {
	slices.SortFunc(list, func(a, b step) int {
		return cmp.Or(cmp.Compare(a.site, b.site), cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to), strings.Compare(a.why, b.why))
	})
	for i := range list {
		s := &list[i]
		s.why = cmp.Or(s.why, l.unusable(s.from), l.unusable(s.to))
	}
}

// unusable returns the reason why cell c cannot have an owner, or "".
func (l *lowering) unusable(c int32) string {
	if c == heldHeap {
		return whyObject
	}
	if c < firstCell {
		return ""
	}
	info := l.info(l.owner[c])
	if info.old {
		return whyEarlier
	}
	if info.words.mixed || l.count(c) != 1 {
		return whyElements
	}
	return ""
}

// A change is what a stretch does to the owners of a site, all at the same time.
type change struct {
	stretch *stretch // or nil for the entry
	node    ir.Node
	flows   []flow
}

// A flow says where storage of a site is after a stretch: new storage, or what
// the owner of cell from had before.
type flow struct {
	from int32
	to   []int32 // the cells that can be responsible, sorted, and released if nobody may be
}

// arrivals counts the flows that lead to cell x. The latest instance of a site
// and an earlier one can have different steps from one cell or to one.
func (c *change) arrivals(x int32) (n int) {
	for _, f := range c.flows {
		if slices.Contains(f.to, x) {
			n++
		}
	}
	return n
}

// depends reports whether the outcome of f depends on a value.
func (c *change) depends(f flow) bool {
	return len(f.to) != 1 || f.to[0] != released && c.arrivals(f.to[0]) != 1
}

// site lowers one site, unless a step prevents that.
func (l *lowering) site(id siteID) {
	site := l.Sites[id]
	if n := l.facts[id].displaced; n != nil {
		l.leave(whyEarlier, n)
		return
	}
	for _, s := range l.plan[id] {
		switch {
		case s.why != "":
		case !s.stretch.only:
			s.why = whyHead
		case l.Caught != nil && (s.stretch.failed > s.num || s.event.Op == OpCall) && s.from != created && s.to != released && s.from != s.to:
			// The epilogue would find the storage with the former owner. A call can
			// fail after its effects. It is not an error if the step is for new
			// storage or a release, because then the storage only leaks or is
			// released later.
			s.why = whyPanic
		}
		if s.why != "" {
			l.leave(s.why, s.event.Node)
			return
		}
	}
	for _, s := range l.leaving[id] {
		if s.why != "" {
			l.leave(s.why, s.event.Node)
			return
		}
	}

	var changes []change
	if site.Kind == siteVariable && !l.Slots[l.young[id]].declared {
		changes = append(changes, change{flows: []flow{{created, []int32{heldFrame}}}})
	}
	for list := l.plan[id]; len(list) != 0; {
		n := 1
		for n < len(list) && list[n].stretch == list[0].stretch {
			n++
		}
		changes = append(changes, compose(list[:n]))
		list = list[n:]
	}

	// Most cells are never responsible at the end of a statement.
	used := make(map[int32]bool)
	for n := -1; n != len(used); {
		n = len(used)
		for _, c := range changes {
			for _, f := range c.flows {
				for _, to := range f.to {
					if to != released && (f.from == created || used[f.from]) {
						used[to] = true
					}
				}
			}
		}
	}
	releases := 0
	for i := range changes {
		c := &changes[i]
		c.flows = slices.DeleteFunc(c.flows, func(f flow) bool { return f.from != created && !used[f.from] })
		for _, f := range c.flows {
			if why := l.obstacle(id, c, f); why != "" {
				l.leave(why, c.node)
				return
			}
		}
		releases += c.arrivals(released)
	}
	last, atExit := make(map[int32]ending), false
	for c := range used {
		e, ok := l.atExit(id, c)
		if !ok {
			continue
		}
		for _, r := range e.results {
			if l.pointer(id, r) == nil {
				l.leave(whyUnnamed, l.Fn)
				return
			}
		}
		last[c] = e
		if e.release {
			releases++
			atExit = true
		}
	}
	if releases != 0 {
		l.released++
	} else {
		l.passed++
	}
	if releases == 0 && len(last) == 0 {
		return
	}
	l.emit(id, changes, last)
	if site.Kind == siteVariable && l.Slots[l.young[id]].Kind == slotResult && atExit {
		n := site.Node.(*ir.Name)
		l.copies = append(l.copies, [2]*ir.Name{l.leaveHeap(n), n})
	}
}

// isFrameMap reports whether the storage of the site is a map in the frame.
func isFrameMap(site *Site) bool {
	op := site.Node.Op()
	return (op == ir.OMAKEMAP || op == ir.OMAPLIT) && site.Node.Esc() == ir.EscNone
}

// frameMap releases the tables of a map in the frame.
//
// Each time the statement that makes the map runs, the new map takes the place
// of the last one. So the compiler must have proved that nothing uses the last
// one any more, whoever has got a reference to it. The same goes for the end of
// the function. The tables are released at these points, and not where the plan
// would release the map, because the owner of the last map has the address of the
// new one, too.
func (l *lowering) frameMap(id siteID) {
	site := l.Sites[id]
	i := slices.IndexFunc(l.plan[id], func(s step) bool { return s.from == created })
	if i < 0 {
		return // nothing gets there
	}
	at := l.plan[id][i].stretch.at
	if at.List == nil || at.Index == 0 {
		l.leave(whyHead, site.Node)
		return
	}
	as, ok := (*at.List)[at.Index-1].(*ir.AssignStmt)
	if !ok || as.Y != site.Node || as.X.Op() != ir.ONAME || ir.IsBlank(as.X) {
		l.leave(whyUnnamed, site.Node)
		return
	}
	l.released++
	owner := l.newOwner(site.Type)
	base.Pos = as.Pos()
	e := l.edit(at)
	// The statement can panic, so the owner must not keep the last map.
	e.before.Append(releaseCall(owner), assign(owner, nil))
	e.sets.Append(assign(owner, typecheck.ConvNop(as.X, site.Type)))
	l.last = append(l.last, ending{owner: owner, release: true})
}

// atExit describes what the epilogue does with what the owner of cell c has. If
// that is nothing, ok is false. The caller takes over what a result refers to. If
// a panic passes through the function, nobody gets the results, and such storage
// leaks.
func (l *lowering) atExit(id siteID, c int32) (end ending, ok bool) {
	taken := false // c is a result itself
	seen := map[int32]bool{c: true}
	for work := []int32{c}; len(work) != 0; {
		from := work[0]
		work = work[1:]
		for _, s := range l.leaving[id] {
			switch {
			case s.from != from:
			case s.to == released:
				end.release = true
			case s.event.Op == OpReturn:
				taken = taken || s.to == c
				if !slices.Contains(end.results, s.to) {
					end.results = append(end.results, s.to)
				}
			case !seen[s.to]:
				seen[s.to] = true
				work = append(work, s.to)
			}
		}
	}
	end.release = end.release && !taken
	return end, end.release || slices.ContainsFunc(end.results, l.told)
}

// compose puts the steps of one stretch together.
func compose(list []step) change {
	c := change{stretch: list[0].stretch, node: list[0].event.Node}
	for len(list) != 0 {
		n := 1
		for n < len(list) && list[n].event == list[0].event {
			n++
		}
		// The steps of an event happen at the same time.
		event := list[:n]
		list = list[n:]
		for _, s := range event {
			if s.from != created && !slices.ContainsFunc(c.flows, func(f flow) bool { return f.from == s.from }) {
				c.flows = append(c.flows, flow{s.from, []int32{s.from}})
			}
		}
		for i, f := range c.flows {
			var to []int32
			for _, x := range f.to {
				moves := false
				for _, s := range event {
					if s.from == x {
						to = append(to, s.to)
						moves = true
					}
				}
				if !moves {
					to = append(to, x)
				}
			}
			slices.Sort(to)
			c.flows[i].to = slices.Compact(to)
		}
		for _, s := range event {
			if s.from == created {
				c.flows = append(c.flows, flow{created, []int32{s.to}})
			}
		}
	}
	return c
}

// obstacle returns the reason why flow f of c cannot be lowered, or "".
func (l *lowering) obstacle(id siteID, c *change, f flow) string {
	if f.from == created {
		// Nothing but the new owner knows the address.
		if len(f.to) != 1 || !l.maybe(id) && c.depends(f) {
			return whyValue
		}
		if f.to[0] == released || l.pointer(id, f.to[0]) == nil {
			return whyUnnamed
		}
		if l.value(id, f.to[0]) == nil {
			return whyAny
		}
		if l.Sites[id].maybe {
			if _, ok := l.older(id, c.stretch.at); !ok {
				return whyMaybe
			}
		}
		if l.facts[id].told && !l.canAsk(id, c.stretch) {
			return whyAsk
		}
		return ""
	}
	if !c.depends(f) {
		return ""
	}
	others := 0
	for _, x := range f.to {
		if x < firstCell && x != heldFrame {
			others++
		} else if l.pointer(id, x) == nil {
			return whyUnnamed
		}
	}
	// What is in the hidden slot stays there, or something else replaces it.
	if hidden := f.from == heldParked; hidden && others != len(f.to) || !hidden && others > 1 {
		return whyValue
	}
	return ""
}

// pointer returns an expression for a pointer into the storage of a site that
// cell c is responsible for, or nil if there is none.
func (l *lowering) pointer(id siteID, c int32) ir.Node {
	if c == heldFrame {
		return typecheck.ConvNop(typecheck.Expr(typecheck.NodAddr(l.Sites[id].Node)), types.Types[types.TUNSAFEPTR])
	}
	if n := l.partIn(c); n != nil {
		return pointerIn(n)
	}
	return nil
}

// value returns an expression for the value that the owner of storage of a site
// gets if cell c is responsible for it. It has the type ownerType. It is nil if
// there is none.
func (l *lowering) value(id siteID, c int32) ir.Node {
	t := l.ownerType(id)
	if t.IsInterface() {
		if n := l.partIn(c); n != nil && n.Type().IsInterface() {
			return typecheck.Conv(n, t)
		}
		return nil
	}
	return typecheck.ConvNop(l.pointer(id, c), t)
}

// ownerType returns the type of an owner of storage of the site.
func (l *lowering) ownerType(id siteID) *types.Type {
	switch site := l.Sites[id]; {
	case site.Type.IsMap():
		return site.Type
	case site.Type.IsInterface():
		return types.Types[types.TINTER] // it may be a map, too
	}
	return types.Types[types.TUNSAFEPTR]
}

// partIn returns the part of a variable that is the word of cell c, or nil if
// there is none.
func (l *lowering) partIn(c int32) ir.Node {
	if c < firstCell || l.Slots[l.owner[c]].Name == nil {
		return nil
	}
	return l.partOf(l.Slots[l.owner[c]].Name, c-l.info(l.owner[c]).base)
}

// partOf returns the part of n that is its word k, or nil if that is in an
// array.
func (l *lowering) partOf(n ir.Node, k int32) ir.Node {
	switch t := n.Type(); {
	case t.IsStruct():
		i := 0
		for ; k >= l.layouts.of(t.Field(i).Type).len(); i++ {
			k -= l.layouts.of(t.Field(i).Type).len()
		}
		return l.partOf(typecheck.DotField(base.Pos, n, i), k)
	case t.IsArray():
		return nil
	}
	return n
}

// pointerIn returns the pointer in n, which consists of one word.
func pointerIn(n ir.Node) ir.Node {
	switch t := n.Type(); {
	case t.IsString(), t.IsSlice():
		n = typecheck.Expr(ir.NewUnaryExpr(base.Pos, ir.OSPTR, n))
	case t.IsInterface():
		n = ir.NewUnaryExpr(base.Pos, ir.OIDATA, n)
		n.SetType(types.Types[types.TUNSAFEPTR])
		n.SetTypecheck(1)
	}
	return typecheck.ConvNop(n, types.Types[types.TUNSAFEPTR])
}

// older returns pointers into the storage that the program can use instead of
// new storage from a site. They are for code in front of the statement before
// position at. If the operands cannot be evaluated there, ok is false.
func (l *lowering) older(id siteID, at position) (list []ir.Node, ok bool) {
	if at.Index == 0 || len((*at.List)[at.Index-1].Init()) != 0 {
		return nil, false
	}
	var operands []ir.Node
	switch n := l.Sites[id].Node.(type) {
	case *ir.CallExpr:
		operands = n.Args[:1] // of append
	case *ir.AddStringExpr:
		operands = n.List
	case *ir.AssignOpStmt:
		operands = []ir.Node{n.X, n.Y}
	}
	for _, n := range operands {
		for n.Op() == ir.OSLICE || n.Op() == ir.OSLICESTR || n.Op() == ir.OSLICE3 || n.Op() == ir.OSLICEARR || n.Op() == ir.OSLICE3ARR {
			n = n.(*ir.SliceExpr).X // another pointer into the same object
		}
		switch {
		case n.Op() == ir.OLITERAL || n.Op() == ir.ONIL:
			// This is static data, which nobody has to release.
		case isSteady(n):
			list = append(list, pointerIn(ir.DeepCopy(base.Pos, n)))
		default:
			return nil, false
		}
	}
	return list, true
}

// isSteady reports whether n has the same value in front of its statement, and
// does not need code that can fail.
func isSteady(n ir.Node) bool {
	switch n.Op() {
	case ir.ONAME:
		return true
	case ir.ODOT:
		return isSteady(n.(*ir.SelectorExpr).X)
	case ir.OADDR:
		return isSteady(n.(*ir.AddrExpr).X)
	}
	return false
}

// An edit is code for one position. The code in before is for the front of the
// statement before it.
type edit struct{ before, sets, calls ir.Nodes }

// edit returns the edit for a position.
func (l *lowering) edit(at position) *edit {
	e := l.edits[at]
	if e == nil {
		e = new(edit)
		l.edits[at] = e
	}
	return e
}

func (l *lowering) newOwner(t *types.Type) *ir.Name {
	n := typecheck.TempAt(l.Fn.Pos(), l.Fn, t)
	l.owners = append(l.owners, n)
	return n
}

// emit adds the code for the changes of one site, and has the epilogue release
// what the owners of the cells in last have, or tell the caller about it.
func (l *lowering) emit(id siteID, changes []change, last map[int32]ending) {
	typ := l.ownerType(id)
	owners := make(map[int32]*ir.Name)
	owner := func(c int32) *ir.Name {
		if owners[c] == nil {
			owners[c] = l.newOwner(typ)
		}
		return owners[c]
	}
	for _, c := range changes {
		if c.stretch == nil {
			base.Pos = l.Fn.Pos()
			l.prologue.Append(assign(owner(heldFrame), l.value(id, heldFrame)))
			continue
		}
		base.Pos = c.stretch.pos
		at := l.edit(c.stretch.at)
		var hidden []int32 // where storage in the hidden slot can go
		var moves []flow
		for _, f := range c.flows {
			switch {
			case f.from == heldParked && c.depends(f):
				hidden = f.to // it stays there, unless something replaces it
			case c.depends(f) || f.to[0] != f.from:
				moves = append(moves, f)
			}
		}
		temp := func(value ir.Node) *ir.Name {
			t := typecheck.TempAt(base.Pos, l.Fn, typ)
			at.sets.Append(assign(t, value))
			return t
		}
		// Read the owners before one of them gets the value of another.
		old := make([]*ir.Name, len(moves))
		for i, f := range moves {
			if f.from != created {
				old[i] = temp(owner(f.from))
			}
		}
		for _, f := range moves {
			if f.from != created {
				at.sets.Append(assign(owner(f.from), nil))
			}
		}
		for i, f := range moves {
			if f.from == created && !l.maybe(id) {
				at.sets.Append(assign(owner(f.to[0]), l.value(id, f.to[0])))
				continue
			}
			if f.from == created && l.facts[id].told {
				isNew := l.ask(id, &at.sets)
				at.sets.Append(typecheck.Stmt(ir.NewIfStmt(base.Pos, isNew, []ir.Node{assign(owner(f.to[0]), l.value(id, f.to[0]))}, nil)))
				continue
			}
			if f.from == created {
				made := temp(l.value(id, f.to[0]))
				list, _ := l.older(id, c.stretch.at)
				for _, p := range list {
					operand := typecheck.TempAt(base.Pos, l.Fn, types.Types[types.TUNSAFEPTR])
					at.before.Append(assign(operand, p))
					l.ifSame(&at.sets, made, operand, assign(made, nil))
				}
				at.sets.Append(ifNotNil(made, assign(owner(f.to[0]), made)))
				continue
			}
			if !c.depends(f) && f.to[0] != released {
				at.sets.Append(assign(owner(f.to[0]), old[i]))
				continue
			}
			for _, x := range f.to {
				if x >= firstCell || x == heldFrame {
					l.ifSame(&at.sets, old[i], l.pointer(id, x), assign(owner(x), old[i]), assign(old[i], nil))
				}
			}
			if slices.Contains(f.to, released) {
				at.calls.Append(releaseCall(old[i]))
			}
			if slices.Contains(f.to, heldParked) {
				var then ir.Nodes
				if slices.Contains(hidden, released) {
					replaced := temp(nil)
					then.Append(assign(replaced, owner(heldParked)))
					at.calls.Append(releaseCall(replaced))
				}
				then.Append(assign(owner(heldParked), old[i]))
				at.sets.Append(ifNotNil(old[i], then...))
			}
		}
	}
	for _, c := range slices.Sorted(maps.Keys(last)) {
		e := last[c]
		e.owner = owner(c)
		l.last = append(l.last, e)
	}
}

// assign returns the statement x = y, or one that clears x if y is nil.
func assign(x *ir.Name, y ir.Node) ir.Node {
	n := typecheck.Stmt(ir.NewAssignStmt(base.Pos, x, y))
	if ir.IsAutoTmp(x) {
		x.Defn = nil // typecheck takes n for the only assignment to x
	}
	return n
}

// releaseCall returns the statement that releases what owner o has, if any.
func releaseCall(o *ir.Name) ir.Node {
	name, args := "ownrelease", []ir.Node{o}
	switch t := o.Type(); {
	case t.IsMap():
		// If t depends on type parameters, the descriptor is that of its shape.
		// All that matters is the layout.
		name, args = "ownreleasemap", []ir.Node{reflectdata.TypePtrAt(base.Pos, t), pointerIn(o)}
	case t.IsInterface():
		name = "ownreleaseany"
	}
	return typecheck.Call(base.Pos, typecheck.LookupRuntime(name), args, false)
}

func ifNotNil(x *ir.Name, then ...ir.Node) ir.Node {
	cond := ir.NewBinaryExpr(base.Pos, ir.ONE, x, typecheck.NodNil())
	return typecheck.Stmt(ir.NewIfStmt(base.Pos, cond, then, nil))
}

// ifSame adds code to list that runs then if p and q point into the same object.
// The object of p has not been released, so no other one can be in its place.
func (l *lowering) ifSame(list *ir.Nodes, p *ir.Name, q ir.Node, then ...ir.Node) {
	l.compared++
	same := typecheck.TempAt(base.Pos, ir.CurFunc, types.Types[types.TBOOL])
	list.Append(assign(same, typecheck.Call(base.Pos, typecheck.LookupRuntime("ownsame"), []ir.Node{pointerIn(p), q}, false)))
	list.Append(typecheck.Stmt(ir.NewIfStmt(base.Pos, same, then, nil)))
}

// leaveHeap turns n, a result that is in the heap, into an ordinary variable.
// It returns the variable that is the result instead. The function reads that
// last of all, when n is released already.
func (l *lowering) leaveHeap(n *ir.Name) *ir.Name {
	r := ir.NewNameAt(n.Pos(), n.Sym(), n.Type())
	r.Class, r.Curfn = ir.PPARAMOUT, l.Fn
	r.SetUsed(true)
	for _, f := range l.Fn.Type().Results() {
		if f.Nname == n {
			f.Nname = r
		}
	}
	l.Fn.Dcl[slices.Index(l.Fn.Dcl, n)] = r
	n.Class = ir.PAUTO
	l.Fn.Dcl = append(l.Fn.Dcl, n)
	return r
}

// rewrite puts the code into the function.
func (l *lowering) rewrite() {
	lists := make(map[*ir.Nodes]bool)
	for at := range l.edits {
		lists[at.List] = true
	}

	// A return statement does nothing but leave, because the assignments to the
	// results are statements before it. If there is something to release at the
	// exit, or to tell the caller, all of them have to go there.
	exit := typecheck.AutoLabel(".exit")
	ends := len(l.last) != 0 || l.effect.signals
	if ends && l.Caught == nil {
		for _, r := range l.returns {
			(*r.List)[r.Index] = typecheck.Stmt(ir.NewBranchStmt((*r.List)[r.Index].Pos(), ir.OGOTO, exit))
		}
	}
	for list := range lists {
		var all ir.Nodes
		for i := range len(*list) + 1 {
			if e := l.edits[position{list, i}]; e != nil {
				all.Append(e.sets...)
				all.Append(e.calls...)
			}
			if e := l.edits[position{list, i + 1}]; e != nil {
				all.Append(e.before...)
			}
			if i < len(*list) {
				all.Append((*list)[i])
			}
		}
		*list = all
	}

	base.Pos = l.Fn.Pos()
	var start ir.Nodes
	for _, o := range l.owners {
		start.Append(assign(o, nil))
	}
	for _, c := range l.copies {
		start.Append(typecheck.Stmt(ir.NewDecl(base.Pos, ir.ODCL, c[1])))
	}
	start.Append(l.prologue...)
	switch {
	case !ends:
	case l.Caught != nil:
		start.Append(l.deferEpilogue())
	default:
		ret := ir.NewReturnStmt(l.Fn.Endlineno, nil)
		ret.SetTypecheck(1) // typecheck would want operands
		l.Fn.Body.Append(typecheck.Stmt(ir.NewLabelStmt(l.Fn.Endlineno, exit)))
		l.Fn.Body.Append(l.epilogue(func(n *ir.Name) *ir.Name { return n })...)
		l.Fn.Body.Append(ret)
	}
	l.Fn.Body.Prepend(start...)
}

// epilogue returns the code that sets the results that were in the heap,
// releases what the owners have, and tells the caller about the results. The
// function local returns the name by which the code can use a variable of the
// function.
//
// If the function signals, it does so on every path, also if it has no new storage
// there. A caller would take over the results of an earlier call otherwise. It
// does so last, because a function that it calls may do the same.
func (l *lowering) epilogue(local func(*ir.Name) *ir.Name) (list ir.Nodes) {
	base.Pos = l.Fn.Endlineno
	for _, c := range l.copies {
		list.Append(assign(local(c[0]), local(c[1])))
	}
	var told *ir.Name // the bits of the results that the caller has to release
	if l.effect.signals {
		told = typecheck.TempAt(base.Pos, ir.CurFunc, types.Types[types.TUINT64])
		list.Append(assign(told, maskOf()))
	}
	// A result can be in storage that is released here, so read all of them first.
	for _, e := range l.last {
		for _, c := range e.results {
			o := l.info(l.owner[c])
			then := []ir.Node{assign(local(e.owner), nil)}
			if l.told(c) {
				then = append(then, assign(told, ir.NewBinaryExpr(base.Pos, ir.OOR, told, maskOf(l.resultWord(c)))))
			}
			l.ifSame(&list, local(e.owner), pointerIn(l.partOf(local(l.Slots[l.owner[c]].Name), c-o.base)), then...)
		}
	}
	for _, e := range l.last {
		if e.release {
			list.Append(releaseCall(local(e.owner)))
		}
	}
	if told != nil {
		list.Append(l.tell(told))
	}
	return list
}

// deferEpilogue returns a statement that defers the epilogue. It has to be the
// first defer statement of the function, so that the call is the last. The call
// takes place in three cases:
//
//   - The function returns.
//   - A deferred function has stopped a panic, and the function returns the
//     results that it has by then. The owners have what the statements before the
//     one that failed gave them.
//   - A panic or runtime.Goexit passes through the function. Nobody gets the
//     results. The value of the panic has no owner here, since it is shared.
//
// The plan has an exit for each. The epilogue does not know which case it is,
// and releases only what all of them allow. The owners are nil before the
// statement, so that it does not matter how far the function got.
func (l *lowering) deferEpilogue() ir.Node {
	pos := l.Fn.Pos()
	fn := ir.NewClosureFunc(pos, pos, ir.ODEFER, types.NewSignature(nil, nil, nil), l.Fn, typecheck.Target, 0)
	fn.DeclareParams(true)
	ir.WithFunc(fn, func() {
		captured := make(map[*ir.Name]*ir.Name)
		fn.Body = l.epilogue(func(n *ir.Name) *ir.Name {
			if captured[n] == nil {
				captured[n] = ir.NewClosureVar(pos, fn, n)
			}
			return captured[n]
		})
	})
	// Escape analysis is done. The closure does not outlive the frame, and the
	// statement is not in a loop.
	fn.OClosure.SetEsc(ir.EscNone)
	n := ir.NewGoDeferStmt(pos, ir.ODEFER, typecheck.Call(pos, fn.OClosure, nil, false))
	n.SetEsc(ir.EscNever)
	return typecheck.Stmt(n)
}

// reportLowered prints how many sites are released, and why the others are not.
// If the debug setting is above 1 it also does so for each function.
func reportLowered(list []*lowered) {
	var all lowered
	count := func(left []omission) (map[string]int, map[string]src.XPos) {
		n, first := make(map[string]int), make(map[string]src.XPos)
		for _, x := range left {
			if n[x.why]++; n[x.why] == 1 {
				first[x.why] = x.node.Pos()
			}
		}
		return n, first
	}
	for _, d := range list {
		all.released += d.released
		all.passed += d.passed
		all.compared += d.compared
		all.left = append(all.left, d.left...)
		if base.Debug.Lifetime > 1 && len(d.left) != 0 {
			s := fmt.Sprintf("%d sites released, %d passed on, %d left out", d.released, d.passed, len(d.left))
			n, first := count(d.left)
			for _, why := range byCount(n) {
				s += fmt.Sprintf("; %d %s at %s", n[why], why, base.FmtPos(first[why]))
			}
			base.WarnfAt(d.fn.Pos(), "lowered: %v: %s", d.fn, s)
		}
	}
	base.FlushErrors()
	name := base.Ctxt.Pkgpath
	fmt.Fprintf(os.Stdout, "lowered: %s: %d sites released, %d passed on, %d left out, %d comparisons\n", name, all.released, all.passed, len(all.left), all.compared)
	n, _ := count(all.left)
	for _, why := range byCount(n) {
		fmt.Fprintf(os.Stdout, "lowered: %s: left out: %d %s\n", name, n[why], why)
	}
}
