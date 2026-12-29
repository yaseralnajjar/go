// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A channel loaded from a field retains its identity past unlock. Keep
// the handles in the entry frame and share only an index. The ordinary
// lock audit must still establish a common guard for the index itself.
type channelPublication struct {
	index   *ir.Name
	handles []*ir.Name
	dynamic bool // a publication can repeat or run outside the entry frame
	current int  // known index for a single straight-line publisher
}

type publicationStore struct {
	field *channelPublication
	index int
}

type publishedChannels struct {
	fields map[*ir.Name]*channelPublication
	stores map[*ir.AssignStmt]publicationStore
	entry  *ir.Func
}

// Compute the complete set before projecting any read. A worker can
// observe a later publication, including after crossing a backedge.
// Its own saved index is private and does not change on replacement.
func (in *receiverInputs) publishChannels(pkg *ir.Package, fields ir.NameSet) {
	p := publishedChannels{fields: make(map[*ir.Name]*channelPublication), stores: make(map[*ir.AssignStmt]publicationStore)}
	for _, x := range in.order {
		if !fields.Has(x) {
			continue
		}
		if p.entry == nil {
			p.entry = x.Curfn
		}
		if x.Curfn == nil || x.Curfn != p.entry || !frameMain(p.entry) || !slices.Contains(p.entry.Body, x.Defn) {
			reject(x, "published channel requires an entry declaration")
			return
		}
		index := ir.NewNameAt(x.Pos(), typecheck.LookupNum(".channelIndex", len(pkg.Externs)), types.Types[types.TINT])
		index.Class = ir.PEXTERN
		pkg.Externs = append(pkg.Externs, index)
		p.fields[x] = &channelPublication{index: index, handles: []*ir.Name{x}}
	}
	main := p.entry
	if main == nil {
		base.Fatalf("missing channel publication root")
	}
	if !entryFrame(main) || anyWithHidden(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		reject(main, "channel publication requires a single structured entry frame")
		return
	}
	if !p.collect(pkg, in) {
		return
	}
	var tasks taskChecks
	workers := make(workerRoots)
	if !tasks.walkWorkers(main, func(fn *ir.Func, _, _ *ir.RangeStmt, origin workerOrigin) { workers[fn] = origin }) {
		reject(main, "channel publication requires a verified worker tree")
		return
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { p.rewrite(fn, in, workers[fn].root) })
		if base.Errors() != 0 {
			return
		}
	}
}

func reservableChannel(mk *ir.MakeExpr, t *types.Type) bool {
	if mk.Op() != ir.OMAKECHAN || mk.Cap != nil || len(mk.Init()) != 0 || !types.IdenticalStrict(mk.Type(), t) || t.HasShape() {
		return false
	}
	if mk.RType != nil && !staticAddr(mk.RType, reflectdata.TypeLinksym(t)) {
		return false
	}
	return mk.Len == nil || len(mk.Len.Init()) == 0 && bound(mk.Len, -1) >= 0
}

func publicationHandle(main *ir.Func, entry map[ir.Node]bool, y *ir.Name) *ir.Name {
	root := y.Canonical()
	if y.Addrtaken() || len(y.Init()) != 0 || !entry[root.Defn] || !stableChannel(main, root) {
		return nil
	}
	return root
}

// Only a fresh unconditional make with constant capacity may be
// reserved before launch. A store of an existing stable handle can
// instead occur in any branch or loop. Verify that even a captured
// operand refers to an actual creation in the entry frame.
func (p *publishedChannels) collect(pkg *ir.Package, in *receiverInputs) bool {
	main := p.entry
	entry := make(map[ir.Node]bool)
	for _, n := range main.Body {
		entry[n] = true
	}
	// Reuse the original creation for a named initializer. In particular
	// publishing that same handle again must not add a second capture.
	var redundant ir.NameSet
	for x, c := range p.fields {
		if y, ok := x.Defn.(*ir.AssignStmt).Y.(*ir.Name); ok {
			if root := publicationHandle(main, entry, y); root != nil {
				c.handles[0] = root
				redundant.Add(x)
				delete(entry, x.Defn)
			}
		}
	}
	after := make(map[ir.Node]ir.Nodes)
	for _, fn := range pkg.Funcs {
		if anyWithHidden(fn, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok {
				return false
			}
			x := in.field(as.X)
			c := p.fields[x]
			if c == nil {
				return false
			}
			direct := fn == main && entry[n]
			if as.Def || len(as.Init()) != 0 || as.Y == nil || !types.IdenticalStrict(as.Y.Type(), x.Type()) {
				reject(as, "invalid published channel assignment")
				return true
			}
			var handle *ir.Name
			switch y := as.Y.(type) {
			case *ir.MakeExpr:
				if direct && reservableChannel(y, x.Type()) {
					init := ir.NewAssignStmt(as.Pos(), nil, y)
					handle = bindOwnerSlot(main, init, x.Type())
					after[x.Defn] = append(after[x.Defn], typecheck.Stmt(init))
				}
			case *ir.Name:
				handle = publicationHandle(main, entry, y)
			}
			if handle == nil {
				reject(as, "published channel requires a stable entry handle or an unconditional constant-capacity creation")
				return true
			}
			if !direct {
				c.dynamic = true
			}
			i := slices.Index(c.handles, handle)
			if i < 0 {
				i = len(c.handles)
				c.handles = append(c.handles, handle)
			}
			p.stores[as] = publicationStore{c, i}
			return false
		}) {
			return false
		}
	}
	if len(after) > 0 || len(redundant) > 0 {
		main.Dcl = slices.DeleteFunc(main.Dcl, redundant.Has)
		var body ir.Nodes
		for _, stmt := range main.Body {
			if entry[stmt] {
				body.Append(stmt)
			}
			body.Append(after[stmt]...)
		}
		main.Body = body
	}
	return true
}

func (p *publishedChannels) rewrite(fn *ir.Func, in *receiverInputs, launch *ir.GoDeferStmt) {
	choices := make(channelChoices)
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if as, ok := n.(*ir.AssignStmt); ok {
			if store, ok := p.stores[as]; ok {
				if !store.field.dynamic {
					store.field.current = store.index
				}
				return typecheck.Stmt(ir.NewAssignStmt(n.Pos(), store.field.index, ir.NewInt(n.Pos(), int64(store.index))))
			}
		}
		if c := p.fields[in.field(n)]; c != nil {
			if fn == p.entry && !c.dynamic {
				return c.handles[c.current]
			}
			// The zero-initialized field denotes the initial handle.
			// Dispatch uses one-based ordinals.
			id := typecheck.Expr(ir.NewBinaryExpr(n.Pos(), ir.OADD, c.index, ir.NewInt(n.Pos(), 1)))
			choices[id] = c.handles
			return id
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, n := range fn.Body {
		fn.Body[i] = edit(n)
	}
	if len(choices) != 0 {
		if fn != p.entry && launch == nil {
			reject(fn, "published channel input must remain immutable outside a checked worker")
			return
		}
		choices.expand(fn, p.entry, launch)
	}
}
