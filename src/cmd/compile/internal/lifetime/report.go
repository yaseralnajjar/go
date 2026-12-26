// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Report analyzes the functions of the package being compiled and prints
// how many allocation sites have which kind of owner. If the debug
// setting is above 1 it also describes every site, and above 2 also what
// each function leaves in memory.
func Report(fns []*ir.Func) {
	p := analyze(fns)
	reports := p.reports()
	if base.Debug.Lifetime > 2 {
		for _, r := range p.order {
			if r.failed != nil {
				continue
			}
			for _, s := range r.solved.memory() {
				base.WarnfAt(r.fn.Pos(), "lifetime: %v: %s", r.fn, s)
			}
		}
	}
	if base.Debug.Lifetime > 1 {
		for _, r := range reports {
			base.WarnfAt(r.pos, "lifetime: %v", r)
		}
		base.FlushErrors()
	}
	p.print(os.Stdout, reports)
}

// A class says who can be responsible for the storage of a site.
type class uint8

const (
	// One owner at a time, which releases the storage as soon as it
	// gives it up, or hands it to the caller.
	classUnique class = iota
	// The same, except that a release may have to wait, in a hidden slot
	// of the frame, until a borrower is done.
	classBounded
	// As for classBounded, but one hidden slot is not enough, or a call
	// leaves it open who the owner is.
	classUnplaced
	// Whoever calls a function gets either new storage or storage that
	// existed before, and cannot tell. So it can neither release the result
	// nor leave it alone.
	classMixed
	// Another object refers to the storage and is responsible for it.
	classHeld
	// Anyone may refer to the storage.
	classShared
	classNotAnalyzed
	numClasses = iota
)

var classNames = [numClasses]string{
	"unique", "bounded", "unplaced", "mixed", "held", "shared", "not analyzed",
}

func (c class) String() string { return classNames[c] }

// A report describes one site.
type report struct {
	pos     src.XPos
	fn      *ir.Func
	kind    string
	class   class
	reasons []string // for every class but unique
	where   src.XPos // where the reason applies, if known
	detail  string

	// The site is a variable that can stay in the frame although its
	// address is taken. It does not count as an allocation.
	frame bool

	// The present contract would reject the site, because storage is
	// written while another variable or operand refers to it.
	exclusive bool

	// The program may use older storage instead of creating any.
	maybe bool
}

func (r *report) String() string {
	s := r.kind + ": " + r.class.String()
	if len(r.reasons) != 0 {
		s += ": " + strings.Join(r.reasons, ", ")
	}
	if r.where.IsKnown() {
		s += " at " + base.FmtPos(r.where)
	}
	if r.detail != "" {
		s += "; " + r.detail
	}
	if r.maybe {
		s += "; may use older storage instead"
	}
	if r.exclusive {
		s += "; written while aliased"
	}
	return s
}

// reports returns a report for each site of the package, in order of
// position within each function.
func (p *program) reports() []*report {
	var all []*report
	for _, r := range p.order {
		if r.failed != nil {
			ir.VisitList(r.fn.Body, func(n ir.Node) {
				if kind, ok := allocates(n); ok {
					all = append(all, &report{
						pos: n.Pos(), fn: r.fn, kind: kind.String(), class: classNotAnalyzed,
						reasons: []string{r.failed.why}, where: r.failed.node.Pos(),
					})
				}
			})
			continue
		}
		inGraph := make(map[ir.Node]bool)
		for id, site := range r.solved.Sites {
			inGraph[site.Node] = true
			if rep := r.solved.report(siteID(id)); rep != nil {
				all = append(all, rep)
			}
		}
		// The graph should have them all, but do not take that for granted.
		ir.VisitList(r.fn.Body, func(n ir.Node) {
			if kind, ok := allocates(n); ok && !inGraph[n] {
				all = append(all, &report{
					pos: n.Pos(), fn: r.fn, kind: kind.String(), class: classNotAnalyzed,
					reasons: []string{"missing from the graph"},
				})
			}
		})
	}
	return all
}

// opaqueNames says which calls have results that nothing is known about.
var opaqueNames = []struct {
	cause cause
	name  string
}{
	{causeImported, "imported function"},
	{causeDynamic, "unknown target"},
	{causeRecursive, "recursive call"},
	{causeNotAnalyzed, "function that is not analyzed"},
	{causeNoBody, "function without a Go body"},
	{causeUnowned, "function that returns such a result"},
}

// report describes a site. It returns nil for a call result that is
// known not to be new.
func (v *solver) report(id siteID) *report {
	site, f := v.Sites[id], &v.facts[id]
	r := &report{pos: site.Node.Pos(), fn: v.Fn, kind: site.Kind.String()}
	if !f.created {
		if site.Kind == siteCall && f.opaque != 0 {
			r.class = classNotAnalyzed
			for _, o := range opaqueNames {
				if f.opaque&o.cause != 0 {
					r.reasons = append(r.reasons, o.name)
				}
			}
			return r
		}
		if f.joint {
			r.class = classUnplaced
			r.reasons = []string{"returned while something else may own it"}
			return r
		}
		if site.Kind == siteCall {
			return nil
		}
		r.frame = site.Kind == siteVariable
		r.class = classNotAnalyzed
		r.reasons = []string{"unreachable code"}
		return r
	}
	at := func(n ir.Node) {
		if n != nil {
			r.where = n.Pos()
		}
	}
	young, old := v.young[id], v.older[id]
	r.exclusive = f.exclusive != nil
	causes := v.cause(young) | v.cause(old)
	grow(&v.lentTo, int(max(young, old)))
	lent := v.lentTo[young]|v.lentTo[old] != 0
	switch {
	case causes != 0:
		r.class = classShared
		for i, name := range causeNames {
			if causes>>i&1 != 0 {
				r.reasons = append(r.reasons, name)
			}
		}
		at(f.shared)
	case f.mixed:
		r.class = classMixed
		r.reasons = []string{"the call may also return older storage"}
	case slices.ContainsFunc(f.returned, func(w int32) bool { return v.effect.results[w].mixed() }):
		r.class = classMixed
		r.reasons = []string{"the function may also return older storage"}
	case lent || len(f.containers) != 0:
		r.class = classHeld
		if lent {
			r.reasons = append(r.reasons, "by storage of the caller")
		}
		for _, c := range f.containers {
			if s := v.container(c); !slices.Contains(r.reasons, s) {
				r.reasons = append(r.reasons, s)
			}
		}
		at(f.stored)
	case f.joint:
		r.class = classUnplaced
		r.reasons = []string{"returned while something else may own it"}
	case f.unplaced != nil:
		r.class = classUnplaced
		r.reasons = []string{f.problem}
		at(f.unplaced)
	case f.parked != nil:
		r.class = classBounded
		r.reasons = []string{"in use when its owner ends"}
		at(f.parked)
	case site.Kind == siteVariable && len(f.returned) == 0:
		r.frame, r.detail = true, "can stay in the frame"
		return r
	}
	if r.class <= classBounded {
		r.detail = f.place()
	}
	r.maybe = site.maybe
	return r
}

// container describes an object that is responsible for others.
func (v *solver) container(o object) string {
	info := v.info(o)
	if info.site == noSite {
		return "by the result of a call"
	}
	switch f := v.facts[info.site]; {
	case v.lentTo != nil && int(o) < len(v.lentTo) && v.lentTo[o] != 0 || v.cause(o) != 0:
		return "by an object that escapes later"
	case len(f.returned) != 0:
		return "by an object that is returned"
	}
	return "by an object with an owner in the function"
}

// name describes an object by where the function has it from.
func (v *solver) name(o object) string {
	info := v.info(o)
	switch {
	case info.kind == objFunc:
		return info.fn.Sym().Name
	case info.isUnknown():
		return "unknown storage"
	case info.site != noSite:
		site := v.Sites[info.site]
		s := fmt.Sprintf("%v at %s", site.Kind, base.FmtPos(site.Node.Pos()))
		if info.old {
			s += " (earlier)"
		}
		return s
	case info.kind == objMade && info.node != nil:
		return "made by a callee at " + base.FmtPos(info.node.Pos())
	case info.isMadeByCallee():
		return "made by a callee"
	case info.kind != objExternal:
		return "a variable"
	}
	input := info.input
	for _, r := range v.Inputs {
		if input < r.N {
			s := "*" + v.refString(Ref{r.Slot, input, 1})
			if info.depth > 1 {
				return "storage behind " + s
			}
			if info.typ != nil {
				s += fmt.Sprintf(" (%v)", info.typ)
			}
			return s
		}
		input -= r.N
	}
	return "an operand"
}

// memory describes the objects that the function has changed or made
// available, as they are when it returns: what was stored in each word, and
// whether that was before others could reach the object. The caller sees part
// of this in the outline.
func (v *solver) memory() []string {
	s := v.returned
	if s == nil {
		return nil
	}
	var list []string
	for i, info := range v.objects {
		o := object(i)
		if info.kind == objFunc || info.kind == objSlot && info.site == noSite || info.isUnknown() {
			continue
		}
		shared, lent := v.member(s.shared, o), v.member(s.lent, o)
		if !shared && !v.changed(s, info) {
			continue
		}
		line := v.name(o) + ": "
		switch {
		case shared:
			line += "shared"
			for i, name := range causeNames {
				if v.cause(o)>>i&1 != 0 {
					line += ", " + name
				}
			}
		case lent:
			line += "stored in an operand"
		default:
			line += "private"
		}
		var stores storeTimes
		if i < len(v.stores) {
			stores = v.stores[i]
		}
		for k := range info.words.len() {
			x := at(s.cells, info.base+k)
			if x == unset {
				continue
			}
			path := v.layouts.path(info.typ, k)
			if info.typ != nil && info.typ.IsMap() {
				path = "[_]"
			}
			line += "\n\t" + path
			switch bit := uint64(1) << k; {
			case stores.shared&bit != 0:
				line += " (also after others could reach it)"
			case stores.lent&bit != 0:
				line += " (also after it was stored in an operand)"
			}
			line += " ="
			var names []string
			for _, a := range v.list(x) {
				if name := v.name(objectOf(a)); !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
			line += " " + strings.Join(names, " | ")
		}
		list = append(list, line)
	}
	return list
}

// place says where storage can be released.
func (f *facts) place() string {
	var list []string
	for _, r := range f.releases {
		s := "at " + base.FmtPos(r.node.Pos())
		if r.exit {
			s = "at exit"
		}
		if !r.always {
			s += " if still owned"
		}
		if !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	s := ""
	if len(list) != 0 {
		s = "released " + strings.Join(list, ", ")
	}
	if len(f.returned) != 0 {
		if s != "" {
			s += ", "
		}
		s += "returned to the caller"
	}
	if s == "" {
		s = "never released because the function does not exit"
	}
	return s
}

// allocates returns the kind of storage that n creates.
func allocates(n ir.Node) (siteKind, bool) {
	switch n.Op() {
	case ir.ONEW:
		return siteNew, true
	case ir.OPTRLIT, ir.OSLICELIT, ir.OMAPLIT:
		return siteLiteral, true
	case ir.OMAKESLICE, ir.OMAKEMAP, ir.OMAKECHAN:
		return siteMake, true
	case ir.OAPPEND:
		return siteAppend, true
	case ir.OADDSTR, ir.OBYTES2STR, ir.ORUNES2STR, ir.OSTR2BYTES, ir.OSTR2RUNES, ir.ORUNESTR:
		return siteString, true
	case ir.OASOP:
		n := n.(*ir.AssignOpStmt)
		return siteString, n.AsOp == ir.OADD && n.X.Type().IsString()
	case ir.OCLOSURE:
		return siteClosure, len(n.(*ir.ClosureExpr).Func.ClosureVars) != 0
	case ir.OMETHVALUE:
		return siteMethodValue, true
	case ir.OCONVIFACE:
		x := n.(*ir.ConvExpr).X
		t := x.Type()
		return siteBox, x.Op() != ir.OLITERAL && x.Op() != ir.ONIL && !t.IsInterface() && !types.IsDirectIface(t) && t.Size() != 0
	}
	return 0, false
}

// A tally counts sites and reasons.
type tally struct {
	classes   [numClasses]int
	reasons   [numClasses]map[string]int // sites with the reason
	only      [numClasses]map[string]int // sites with no other reason
	exclusive int                        // sites with an owner that the present contract rejects

	// The same for results of calls.
	acquired          [numClasses]int
	acquiredExclusive int
	opaque            map[string]int // results that may be new, by reason
}

func (t *tally) add(r *report) {
	if r.kind == siteCall.String() {
		t.acquired[r.class]++
		if r.exclusive && r.class <= classBounded {
			t.acquiredExclusive++
		}
		if r.class == classNotAnalyzed {
			if t.opaque == nil {
				t.opaque = make(map[string]int)
			}
			for _, s := range r.reasons {
				t.opaque[s]++
			}
		}
		return
	}
	t.classes[r.class]++
	if r.exclusive && r.class <= classBounded {
		t.exclusive++
	}
	if t.reasons[r.class] == nil {
		t.reasons[r.class] = make(map[string]int)
		t.only[r.class] = make(map[string]int)
	}
	for _, s := range r.reasons {
		t.reasons[r.class][s]++
		if len(r.reasons) == 1 {
			t.only[r.class][s]++
		}
	}
}

func (t *tally) print(w io.Writer, name string) {
	total := 0
	for _, n := range t.classes {
		total += n
	}
	fmt.Fprintf(w, "lifetime: %s: %d sites", name, total)
	for c, n := range t.classes {
		fmt.Fprintf(w, ", %d %v", n, class(c))
	}
	fmt.Fprintf(w, "; %d unique or bounded but not exclusive\n", t.exclusive)
	fmt.Fprintf(w, "lifetime: %s: new storage from calls", name)
	for c, n := range t.acquired[:classNotAnalyzed] {
		fmt.Fprintf(w, ", %d %v", n, class(c))
	}
	fmt.Fprintf(w, "; %d unique or bounded but not exclusive\n", t.acquiredExclusive)
	fmt.Fprintf(w, "lifetime: %s: %d results of calls may be new storage without an owner\n", name, t.acquired[classNotAnalyzed])
	for _, s := range byCount(t.opaque) {
		fmt.Fprintf(w, "lifetime: %s: without an owner: %d %s\n", name, t.opaque[s], s)
	}
	for c, m := range t.reasons {
		for _, s := range byCount(m) {
			fmt.Fprintf(w, "lifetime: %s: %v: %d (%d for this reason alone) %s\n", name, class(c), m[s], t.only[c][s], s)
		}
	}
}

func byCount(m map[string]int) []string {
	return slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		return cmp.Or(cmp.Compare(m[b], m[a]), strings.Compare(a, b))
	})
}

// print writes counts for each file and for the package.
func (p *program) print(w io.Writer, reports []*report) {
	files := make(map[string]*tally)
	total, inits := new(tally), new(tally)
	for _, r := range reports {
		if r.frame {
			continue
		}
		if r.fn.IsPackageInit() {
			// Storage created by initializers usually stays for good.
			inits.add(r)
			continue
		}
		pos := base.Ctxt.PosTable.Pos(r.pos)
		dir, file := filepath.Split(pos.Base().AbsFilename())
		file = filepath.Join(filepath.Base(dir), file)
		if files[file] == nil {
			files[file] = new(tally)
		}
		files[file].add(r)
		total.add(r)
	}

	var analyzed, failed, noBody int
	why := make(map[string]int)
	for _, fn := range p.funcs {
		switch r := p.results[fn]; {
		case r == nil:
			noBody++
		case r.failed != nil:
			failed++
			why[r.failed.why]++
		default:
			analyzed++
		}
	}
	name := base.Ctxt.Pkgpath
	fmt.Fprintf(w, "lifetime: %s: %d functions: %d analyzed, %d not analyzed, %d without a body\n", name, len(p.funcs), analyzed, failed, noBody)
	for _, s := range byCount(why) {
		fmt.Fprintf(w, "lifetime: %s: not analyzed: %d functions: %s\n", name, why[s], s)
	}
	total.print(w, name)
	inits.print(w, name+" initializers")
	for _, file := range slices.Sorted(maps.Keys(files)) {
		files[file].print(w, file)
	}
}
