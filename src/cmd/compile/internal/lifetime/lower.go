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
// is released. At the exit, that happens after the results have their values.
//
// Some steps cannot be lowered. Then the site is left out as a whole, and its
// storage leaks. This has no influence on other sites, since no owner ever has
// the storage of two sites.
type lowering struct {
	*solver
	lowered
	steps  [][]step   // by site, in the order of events
	exits  [][]step   // by site, at the return
	owners []*ir.Name // of all sites
	entry  ir.Nodes   // code for the entry, after the owners are nil
	edits  map[position]*edit
	last   ir.Nodes // code for the exit
}

// lowered counts the sites of a function whose storage may be in the heap.
type lowered struct {
	fn       *ir.Func
	released int // released by the function, perhaps not on all paths
	passed   int // always returned, or kept because the function does not return
	left     []omission
}

// An omission says why the storage of a site is not released.
type omission struct {
	why  string
	node ir.Node
}

const (
	whyMaybe     = "may be older storage"
	whyMap       = "map, whose tables have no release"
	whyUnknown   = "result of a call that does not say who owns it"
	whyValue     = "the next owner depends on a value"
	whyInstances = "two instances or owners in one step"
	whyEarlier   = "owned by an earlier instance of a variable"
	whyElements  = "owned by one of several words that are not told apart"
	whyObject    = "owned by another object"
	whyHead      = "changes its owner in the head of a statement"
	whyUnnamed   = "no variable refers to it after the statement"
)

// A stretch is a sequence of events with a common position for code after it.
type stretch struct {
	at   position
	last *Event
	only bool // control gets to the position only from here
}

// A step moves the responsibility for storage of a site from one cell to
// another. Like for the solver, heldParked and heldFrame are cells.
type step struct {
	site     siteID
	from, to int32
	why      string // it cannot be lowered, for this reason
	event    *Event
	stretch  *stretch
}

const (
	created  int32 = -1 - iota // in place of from: the storage is new
	released                   // in place of to: nobody is responsible any more
	nobody                     // the value of an owner that is nil
)

// lower makes the functions of the package release storage.
func (p *program) lower() {
	var list []*lowered
	for _, r := range p.order {
		l := &lowering{solver: r.solved, lowered: lowered{fn: r.fn}, edits: make(map[position]*edit)}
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
	why := l.unsuitable()
	if why == nil {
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
		case why != nil:
			l.left = append(l.left, *why)
		default:
			l.site(siteID(id))
		}
	}
	if len(l.owners) != 0 {
		l.rewrite()
	}
}

// unsuitable returns the reason why nothing in the function is lowered, or nil.
// There is no place yet for a release after deferred calls, nor for one after a
// result in the heap has been read.
func (l *lowering) unsuitable() *omission {
	for _, b := range l.Blocks {
		for _, e := range b.Events {
			if e.Op == OpDefer {
				return &omission{"function with a defer statement", e.Node}
			}
		}
	}
	if l.Recovers {
		return &omission{"function that calls recover", l.Fn}
	}
	if l.tail != nil {
		return &omission{"function that ends with a tail call", l.tail}
	}
	for _, r := range l.Results {
		if r.N != 0 && l.Slots[r.Slot].Name != nil && l.Slots[r.Slot].Name.Esc() == ir.EscHeap {
			return &omission{"function with a result in the heap", l.Slots[r.Slot].Name}
		}
	}
	return nil
}

// collect lists the steps of all sites.
func (l *lowering) collect() {
	l.steps, l.exits = make([][]step, len(l.Sites)), make([][]step, len(l.Sites))
	planned := make(map[*Event][]step)
	add := func(k ownerKey, to int32, why string) {
		planned[k.event] = append(planned[k.event], step{site: l.info(k.obj).site, from: k.cell, to: to, why: why})
	}
	for k := range l.unsure {
		add(k, k.cell, whyValue)
	}
	for k, to := range l.moves {
		for _, c := range to {
			add(k, c, "")
		}
	}
	for k, d := range l.decisions {
		switch {
		case d.action == actHeap:
			add(k, k.cell, whyObject)
		case k.event.Op == OpReturn && slices.Contains(d.cells, k.cell):
			add(k, k.cell, "") // a result, for which the caller takes over
		case len(d.cells) != 0:
			add(k, k.cell, whyValue)
		case d.action == actPark:
			add(k, heldParked, "")
		default:
			add(k, released, "")
		}
	}

	stretches := make(map[position]*stretch)
	for _, b := range l.Blocks {
		if l.solver.entry[b.ID] == nil {
			continue
		}
		var cur *stretch
		for _, e := range b.Events {
			if e.Op == OpUnwind {
				continue // what the function still has leaks if there is a panic
			}
			if cur == nil || cur.at != e.At {
				cur = &stretch{at: e.At, only: e.At.List != nil}
				if other := stretches[e.At]; other != nil {
					cur.only, other.only = false, false
				}
				stretches[e.At] = cur
			}
			cur.last = e
			list := planned[e]
			l.eachNew(e, func(site siteID, cell int32) {
				list = append(list, step{site: site, from: created, to: cell})
			})
			l.check(list)
			to := l.steps
			if e.Op == OpReturn {
				to = l.exits
			}
			for _, s := range list {
				s.event, s.stretch = e, cur
				to[s.site] = append(to[s.site], s)
			}
		}
	}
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
// those that cannot be lowered. The latest instance of a site and an earlier one
// can need different steps, but an owner does not tell which one it has.
func (l *lowering) check(list []step) {
	slices.SortFunc(list, func(a, b step) int {
		return cmp.Or(cmp.Compare(a.site, b.site), cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to), strings.Compare(a.why, b.why))
	})
	for i := range list {
		s := &list[i]
		s.why = cmp.Or(s.why, l.unusable(s.from), l.unusable(s.to))
		for _, t := range list[:i] {
			if t.site == s.site && (t.from == s.from) != (t.to == s.to) && (t.from == s.from || t.to != released) {
				s.why = cmp.Or(s.why, whyInstances)
			}
		}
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
	stretch  *stretch // or nil for the entry
	sets     []setting
	releases []int32 // the owners that had the storage to release
}

// A setting gives an owner the value that the one of cell from had before, or
// nil, or a pointer to new storage.
type setting struct {
	cell, from int32
	new        ir.Node
}

// site lowers one site, unless a step prevents that.
func (l *lowering) site(id siteID) {
	site := l.Sites[id]
	switch {
	case site.maybe:
		l.leave(whyMaybe, site.Node)
		return
	case site.Type.IsMap():
		l.leave(whyMap, site.Node)
		return
	case l.facts[id].displaced != nil:
		l.leave(whyEarlier, l.facts[id].displaced)
		return
	}
	for _, s := range slices.Concat(l.steps[id], l.exits[id]) {
		if s.why == "" && s.event.Op != OpReturn && !s.stretch.only {
			s.why = whyHead
		}
		if s.why != "" {
			l.leave(s.why, s.event.Node)
			return
		}
	}

	var changes []change
	if site.Kind == siteVariable && !l.Slots[l.young[id]].declared {
		changes = append(changes, change{sets: []setting{{heldFrame, created, l.pointer(id, heldFrame)}}})
	}
	for list := l.steps[id]; len(list) != 0; {
		n := 1
		for n < len(list) && list[n].stretch == list[0].stretch {
			n++
		}
		c, ok := l.compose(id, list[:n])
		if !ok {
			l.leave(whyUnnamed, list[0].event.Node)
			return
		}
		changes = append(changes, c)
		list = list[n:]
	}

	// Most cells are never responsible at the end of a statement.
	used := make(map[int32]bool)
	for _, c := range changes {
		for _, s := range c.sets {
			used[s.cell] = used[s.cell] || s.from != nobody
		}
	}
	var last []int32
	for _, s := range l.exits[id] {
		if s.to == released && used[s.from] && !slices.Contains(last, s.from) {
			last = append(last, s.from)
		}
	}
	releases := len(last)
	for i := range changes {
		c := &changes[i]
		c.sets = slices.DeleteFunc(c.sets, func(s setting) bool { return !used[s.cell] })
		c.releases = slices.DeleteFunc(c.releases, func(c int32) bool { return !used[c] })
		releases += len(c.releases)
	}
	if releases == 0 {
		l.passed++
		return
	}
	l.released++
	l.emit(changes, last)
}

// compose puts the steps of one stretch together. It reports false if there is
// new storage that no variable refers to after it.
func (l *lowering) compose(id siteID, list []step) (change, bool) {
	c := change{stretch: list[0].stretch}
	now := make(map[int32]int32) // the values of owners, as in setting.from
	for len(list) != 0 {
		n := 1
		for n < len(list) && list[n].event == list[0].event {
			n++
		}
		// The steps of an event happen at the same time.
		vals := make([]int32, n)
		for i, s := range list[:n] {
			v, ok := now[s.from]
			if !ok {
				v = s.from
			}
			vals[i] = v
		}
		for _, s := range list[:n] {
			if s.from != created {
				now[s.from] = nobody
			}
		}
		for i, s := range list[:n] {
			switch {
			case s.to != released:
				now[s.to] = vals[i]
			case vals[i] == created:
				return c, false
			case vals[i] != nobody && !slices.Contains(c.releases, vals[i]):
				c.releases = append(c.releases, vals[i])
			}
		}
		list = list[n:]
	}
	for _, cell := range slices.Sorted(maps.Keys(now)) {
		s := setting{cell: cell, from: now[cell]}
		if s.from == created {
			if s.new = l.pointer(id, cell); s.new == nil {
				return c, false
			}
		}
		if s.from != cell {
			c.sets = append(c.sets, s)
		}
	}
	return c, true
}

// pointer returns an expression for a pointer into the storage of a site that
// cell c is responsible for, or nil if there is none.
func (l *lowering) pointer(id siteID, c int32) ir.Node {
	if c == heldFrame {
		return typecheck.ConvNop(typecheck.Expr(typecheck.NodAddr(l.Sites[id].Node)), types.Types[types.TUNSAFEPTR])
	}
	if c < firstCell || l.Slots[l.owner[c]].Name == nil {
		return nil
	}
	return l.wordOf(l.Slots[l.owner[c]].Name, c-l.info(l.owner[c]).base)
}

// wordOf returns the pointer in word k of n, or nil if n is an array.
func (l *lowering) wordOf(n ir.Node, k int32) ir.Node {
	switch t := n.Type(); {
	case t.IsStruct():
		i := 0
		for ; k >= l.layouts.of(t.Field(i).Type).len(); i++ {
			k -= l.layouts.of(t.Field(i).Type).len()
		}
		return l.wordOf(typecheck.DotField(base.Pos, n, i), k)
	case t.IsArray():
		return nil
	case t.IsString(), t.IsSlice():
		n = typecheck.Expr(ir.NewUnaryExpr(base.Pos, ir.OSPTR, n))
	case t.IsInterface():
		n = ir.NewUnaryExpr(base.Pos, ir.OIDATA, n)
		n.SetType(types.Types[types.TUNSAFEPTR])
		n.SetTypecheck(1)
	}
	return typecheck.ConvNop(n, types.Types[types.TUNSAFEPTR])
}

// An edit is code for one position.
type edit struct{ sets, calls ir.Nodes }

// emit adds the code for the changes of one site, and for the release of what
// the owners of the cells in last have at the exit.
func (l *lowering) emit(changes []change, last []int32) {
	owners := make(map[int32]*ir.Name)
	owner := func(c int32) *ir.Name {
		if owners[c] == nil {
			owners[c] = typecheck.TempAt(l.Fn.Pos(), l.Fn, types.Types[types.TUNSAFEPTR])
			l.owners = append(l.owners, owners[c])
		}
		return owners[c]
	}
	call := func(o *ir.Name) ir.Node {
		return typecheck.Call(base.Pos, typecheck.LookupRuntime("ownrelease"), []ir.Node{o}, false)
	}
	for _, c := range changes {
		if c.stretch == nil {
			base.Pos = l.Fn.Pos()
			l.entry.Append(assign(owner(c.sets[0].cell), c.sets[0].new))
			continue
		}
		base.Pos = c.stretch.last.Node.Pos()
		at := l.edits[c.stretch.at]
		if at == nil {
			at = new(edit)
			l.edits[c.stretch.at] = at
		}
		// The owners that have a value to move or release may change here, too.
		save := func(c int32) *ir.Name {
			old := typecheck.TempAt(base.Pos, l.Fn, types.Types[types.TUNSAFEPTR])
			at.sets.Append(assign(old, owner(c)))
			return old
		}
		vals := make([]ir.Node, len(c.sets))
		for i, s := range c.sets {
			vals[i] = s.new
			if s.from >= 0 {
				vals[i] = save(s.from)
			}
		}
		for _, r := range c.releases {
			at.calls.Append(call(save(r)))
		}
		for i, s := range c.sets {
			at.sets.Append(assign(owner(s.cell), vals[i]))
		}
	}
	base.Pos = l.Fn.Endlineno
	for _, c := range last {
		l.last.Append(call(owner(c)))
	}
}

// assign returns the statement x = y, or one that clears x if y is nil.
func assign(x *ir.Name, y ir.Node) ir.Node {
	return typecheck.Stmt(ir.NewAssignStmt(base.Pos, x, y))
}

// rewrite puts the code into the function.
func (l *lowering) rewrite() {
	// A return statement does nothing but leave, because the assignments to the
	// results are statements before it. If there is something to release at the
	// exit, all of them have to go there.
	exit := typecheck.AutoLabel(".exit")
	if len(l.last) != 0 {
		for _, r := range l.returns {
			(*r.List)[r.Index] = typecheck.Stmt(ir.NewBranchStmt((*r.List)[r.Index].Pos(), ir.OGOTO, exit))
		}
	}

	lists := make(map[*ir.Nodes]bool)
	for at := range l.edits {
		lists[at.List] = true
	}
	for list := range lists {
		var all ir.Nodes
		for i := range len(*list) + 1 {
			if e := l.edits[position{list, i}]; e != nil {
				all.Append(e.sets...)
				all.Append(e.calls...)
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
	start.Append(l.entry...)
	l.Fn.Body.Prepend(start...)
	if len(l.last) != 0 {
		ret := ir.NewReturnStmt(l.Fn.Endlineno, nil)
		ret.SetTypecheck(1) // typecheck would want operands
		l.Fn.Body.Append(typecheck.Stmt(ir.NewLabelStmt(l.Fn.Endlineno, exit)))
		l.Fn.Body.Append(l.last...)
		l.Fn.Body.Append(ret)
	}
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
	fmt.Fprintf(os.Stdout, "lowered: %s: %d sites released, %d passed on, %d left out\n", name, all.released, all.passed, len(all.left))
	n, _ := count(all.left)
	for _, why := range byCount(n) {
		fmt.Fprintf(os.Stdout, "lowered: %s: left out: %d %s\n", name, n[why], why)
	}
}
