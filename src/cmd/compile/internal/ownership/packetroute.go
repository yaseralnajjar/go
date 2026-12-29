// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Discover allocation layouts by following a value from its creation,
// through launches and receives, to subsequent sends. Each channel
// enters the worklist once, including in cyclic pipelines. A component
// without a known constructor gets no layout. The checks at each send
// and launch still have to prove that every path agrees.
func packetRoutes(pkg *ir.Package, main *ir.Func, kind types.Kind) packetPlan {
	next := make(map[*ir.Name][]*ir.Name)
	output := make(map[*ir.Name]bool)
	var variable ir.NameSet
	destination := make(map[*ir.Name]*ir.Name)
	layouts := make(map[*ir.Name]*packetLayout)
	var work []*ir.Name
	for _, fn := range pkg.Funcs {
		if fn != main && (!concreteBody(fn) || fn.Type().NumParams() == 0) {
			continue
		}
		writes := indexOracle(fn)
		var offers ir.NameSet
		var bindings packetBindings
		var fixed map[*ir.UnaryExpr]bool
		if kind == types.TSLICE {
			bindings, fixed = slicePacketBindings()
		}
		ir.Visit(fn, func(n ir.Node) {
			if kind == types.TSLICE {
				bindings.visit(n)
				if sel, ok := n.(*ir.SelectStmt); ok {
					for _, cc := range sel.Cases {
						if send, ok := cc.Comm.(*ir.SendStmt); ok && fixedSlice(send.Value.Type()) {
							if x, ok := send.Value.(*ir.Name); ok {
								offers.Add(x)
							}
						}
					}
				}
				if recv, ok := n.(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV && !fixed[recv] {
					if ch, ok := recv.X.(*ir.Name); ok && ch.Type().Elem().IsSlice() {
						variable.Add(ch)
					}
				}
			}
			send, ok := n.(*ir.SendStmt)
			if !ok {
				return
			}
			ch, ok := send.Chan.(*ir.Name)
			if !ok || ch.Curfn != fn || ch.Type().Sym() != nil || !types.Identical(ch.Type().Elem(), send.Value.Type()) {
				return
			}
			if fn == main && ch.Class != ir.PAUTO || fn != main && ch.Class != ir.PPARAM {
				return
			}
			if ch.Type().Elem().Kind() != kind {
				return
			}
			output[ch] = true
			if kind == types.TSLICE {
				x, ok := send.Value.(*ir.Name)
				// A fixed packet erases the slice header. If one move
				// projects a window, every route from that allocation
				// must keep its header, including a forwarded input.
				if root := sliceTransferOwner(send.Value); root != nil {
					if first := destination[root]; first == nil {
						destination[root] = ch
					} else if first != ch {
						next[first] = append(next[first], ch)
						next[ch] = append(next[ch], first)
					}
					if root != x {
						if src := packetOrigin(root); src != nil {
							variable.Add(src)
						}
						variable.Add(ch)
					}
				}
				if !ok || x.Curfn != fn || writes().Reassigned(x) {
					variable.Add(ch)
				}
			}
			if src := packetOrigin(send.Value); src != nil {
				next[src] = append(next[src], ch)
				return
			}
			_, layout := packetSource(pkg, send.Value)
			if layout != nil && layouts[ch] == nil {
				layouts[ch] = layout
				work = append(work, ch)
			} else if kind == types.TSLICE && !layout.matches(layouts[ch]) {
				variable.Add(ch)
			}
		})
		if len(offers) != 0 {
			retainSelectHeaders(fn, offers, destination, &variable)
		}
	}
	if len(work) == 0 {
		return packetPlan{}
	}
	plan := packetPlan{channels: make(map[*ir.Name]*packetLayout), outputs: make(map[*ir.Name]bool)}
	ir.VisitList(main.Body, func(n ir.Node) {
		g, ok := n.(*ir.GoDeferStmt)
		if !ok || g.Op() != ir.OGO {
			return
		}
		fn := directTarget(g.Call)
		if fn == nil || !concreteBody(fn) {
			return
		}
		call := g.Call.(*ir.CallExpr)
		if len(call.Args) != fn.Type().NumParams() {
			return
		}
		for i, arg := range call.Args {
			ch := workerChannel(arg)
			if ch == nil || ch.Curfn != main || ch.Class != ir.PAUTO || !ch.Type().IsChan() || ch.Type().Sym() != nil {
				continue
			}
			param, _ := fn.Type().Param(i).Nname.(*ir.Name)
			if param == nil {
				continue
			}
			next[ch] = append(next[ch], param)
			if output[param] {
				next[param] = append(next[param], ch)
				plan.outputs[ch] = true
			}
		}
	})
	propagatePackets(next, layouts, work)
	if kind == types.TSLICE {
		filterSliceLayouts(next, layouts, variable)
	}
	for ch, layout := range layouts {
		if ch.Curfn == main {
			plan.channels[ch] = layout
		}
	}
	return plan
}

// A fixed packet replaces a header with a borrow that ends at the
// offer. Only the winning send consumes its array. If a continuation
// still uses this generation, keep the descriptor so the ordinary move
// proof can check each arm separately, including loop backedges.
func retainSelectHeaders(fn *ir.Func, offers ir.NameSet, destination map[*ir.Name]*ir.Name, variable *ir.NameSet) {
	g := newForwardGraph()
	for x := range offers {
		g.uses[x] = nil
	}
	g.list(fn.Body, new(flowPoint), flowTargets{})
	for x := range offers {
		ch := destination[x]
		if ch == nil || variable.Has(ch) {
			continue
		}
		if !g.valid {
			variable.Add(ch)
			continue
		}
		// A fresh binding inside a loop introduces a new generation
		// on each trip. Reusing an outer variable does not.
		starts := func(stmt ir.Node) bool {
			return stmt != nil && stmt == x.Defn && x.Class == ir.PAUTO && x.Curfn == fn
		}
		g.liveGeneration(x, starts, func(stmt ir.Node) bool {
			sel, ok := stmt.(*ir.SelectStmt)
			if !ok {
				return true
			}
			for _, cc := range sel.Cases {
				if send, ok := cc.Comm.(*ir.SendStmt); ok && send.Value == x {
					variable.Add(ch)
					return false
				}
			}
			return true
		})
	}
}

// A receive outside a recognized binding needs a complete descriptor.
// Record eligible sites before visiting their children, including the
// communication of a select and the private temporaries of a comma-ok.
func slicePacketBindings() (packetBindings, map[*ir.UnaryExpr]bool) {
	fixed := make(map[*ir.UnaryExpr]bool)
	b := packetBindings{receive: func(ch *ir.Name, def ir.Node, fresh bool, dst ir.Node, in *packetInput) {
		if in.recv == nil || !fresh || ch == nil || !ch.Type().Elem().IsSlice() {
			return
		}
		if x, ok := dst.(*ir.Name); ok && !ir.IsBlank(x) && !x.AutoTemp() {
			in.def = def
			fixed[in.recv] = in.defines(x)
		}
	}}
	return b, fixed
}

// A worker parameter and all its callers must agree on one channel
// representation. Forwarding also links its input and output. A change
// of dimensions anywhere in this component requires descriptors at
// every endpoint, including upstream senders and sibling consumers.
func filterSliceLayouts(next map[*ir.Name][]*ir.Name, layouts map[*ir.Name]*packetLayout, variable ir.NameSet) {
	previous := make(map[*ir.Name][]*ir.Name)
	for src, dsts := range next {
		for _, dst := range dsts {
			if layouts[src] == nil && layouts[dst] == nil {
				continue
			}
			previous[dst] = append(previous[dst], src)
			if !layouts[src].matches(layouts[dst]) {
				variable.Add(src)
				variable.Add(dst)
			}
		}
	}
	var work []*ir.Name
	for ch := range variable {
		work = append(work, ch)
	}
	for len(work) > 0 {
		ch := work[0]
		work = work[1:]
		if layouts[ch] != nil {
			delete(layouts, ch)
			work = append(work, next[ch]...)
			work = append(work, previous[ch]...)
		}
	}
}

// Keep the first candidate. A conflicting edge must be diagnosed at
// the corresponding launch or send, with the original source position.
func propagatePackets(next map[*ir.Name][]*ir.Name, layouts map[*ir.Name]*packetLayout, work []*ir.Name) {
	for len(work) > 0 {
		ch := work[0]
		work = work[1:]
		for _, dst := range next[ch] {
			if layouts[dst] == nil {
				layouts[dst] = layouts[ch]
				work = append(work, dst)
			}
		}
	}
}

// A forwarded owner must be the original received variable. Do not
// follow aliases or conversions, even if the optimizer could erase them.
func packetOrigin(value ir.Node) *ir.Name {
	x, ok := value.(*ir.Name)
	if !ok || x.Class != ir.PAUTO {
		return nil
	}
	var source ir.Node
	switch def := x.Defn.(type) {
	case *ir.RangeStmt:
		if def.Def && def.Key == x && def.X.Type().IsChan() {
			source = def.X
		}
	case *ir.AssignStmt:
		if recv, ok := def.Y.(*ir.UnaryExpr); ok && def.Def && def.X == x && recv.Op() == ir.ORECV {
			source = recv.X
		}
	case *ir.AssignListStmt:
		if len(def.Rhs) != 2 || len(def.Lhs) != 2 || def.Lhs[0] != x {
			return nil
		}
		// A select keeps the temporary assignment on the case, not
		// in the conversion's initializer. For layout discovery only,
		// find it through the temporary's definition. receiveList
		// independently matches the actual communication and guard.
		var comm ir.Node
		if first, ok := def.Rhs[0].(*ir.ConvExpr); ok && len(first.Init()) == 0 {
			if tmp, ok := first.X.(*ir.Name); ok && tmp.AutoTemp() {
				comm = tmp.Defn
			}
		}
		if recv := typedReceivePair(def, comm); recv != nil {
			source = recv.X
		}
	}
	ch, _ := source.(*ir.Name)
	return ch
}

func (p *packetPlan) checkSends(pkg *ir.Package, fn *ir.Func) {
	ir.VisitList(fn.Body, func(n ir.Node) {
		send, ok := n.(*ir.SendStmt)
		if !ok {
			return
		}
		ch, _ := send.Chan.(*ir.Name)
		layout := p.channels[ch]
		if layout == nil {
			return
		}
		x, _ := send.Value.(*ir.Name)
		if x == nil || x.Curfn != fn || !types.Identical(ch.Type().Elem(), x.Type()) {
			reject(send, "packet send requires a local owner")
			return
		}
		if in := p.inputs[x]; in != nil {
			origin := packetOrigin(x)
			from := p.channels[origin]
			if in.recv != nil && in.recv.X != origin || !layout.matches(from) || from != p.owners[x] {
				reject(send, "packet forwarding requires the original receive layout")
				return
			}
			in.forward = true
		} else {
			_, source := packetSource(pkg, x)
			if !layout.matches(source) {
				reject(send, "packet channel requires one verified allocation layout")
				return
			}
			p.owners[x] = layout
		}
		p.sends[send] = true
	})
}
