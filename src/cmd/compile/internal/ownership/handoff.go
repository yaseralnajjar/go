// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"cmd/internal/src"
	"internal/abi/ownershipabi"
	"slices"
)

func handoffElement(t *types.Type) bool {
	return wordValue(t) || pointer(t) && t.Elem().Size() > 0
}

// The named slot supplies the payload and takes it back if shutdown cancels
// the transfer. Only an owner in the sending frame can serve as that slot.
func sentOwner(fn *ir.Func, send *ir.SendStmt) *ir.Name {
	p, ok := send.Value.(*ir.Name)
	elem := send.Chan.Type().Elem()
	if !ok || !pointer(elem) || elem.Elem().Size() == 0 || !types.Identical(p.Type(), elem) ||
		p.Class != ir.PAUTO || p.Curfn != fn || p.IsClosureVar() {
		return nil
	}
	return p
}

// WorkerParams returns the application arguments counted by the launch
// record and the worker channel ABI. A generic entry has a leading static
// dictionary, never a channel or a value from the launching goroutine.
func WorkerParams(fn *ir.Func) []*types.Field {
	params := fn.Type().Params()
	if fn.Type().HasShape() && len(params) > 0 && params[0].Sym != nil && params[0].Sym.Name == typecheck.LocalDictName && params[0].Type.IsPtr() {
		return params[1:]
	}
	return params
}

// A worker takes shared channels and pointer-free snapshots. With no
// channels, a direct launch and exclusive entry use must be proved.
// Channel results, indirect calls and pointer captures have no transfer
// contract in this mode.
func handoffWorker(fn *ir.Func) bool {
	if fn == nil || fn.OClosure != nil || fn.Type().Recv() != nil ||
		fn.Type().IsVariadic() || fn.Type().NumResults() != 0 {
		return false
	}
	channels := 0
	for _, f := range WorkerParams(fn) {
		if f.Type.IsChan() && (handoffElement(f.Type.Elem()) || fixedSlice(f.Type.Elem())) {
			channels++
		} else if !ValueCapture(f.Type) {
			return false
		}
	}
	if channels == 0 {
		return typecheck.Target != nil && typecheck.Target.OwnershipValueWorkers[fn]
	}
	return channels <= ownershipabi.MaxWorkerChannels
}

// Each statement in main reserves a disjoint interval of logical IDs.
// A range may use only a prefix of its interval. No worker retains a
// reference to the caller's stack.
type workerPlan struct {
	children   map[*ir.Func]childLaunch
	stackLoops map[*ir.RangeStmt]bool
	phases     computePhases
	channels   map[*ir.Name]int // stable slot assigned in launch order
	sites      []workerSite
	captures   *ir.Name
	next       int
}

type workerSite struct {
	batch      *taskBatch
	stmt       *ir.GoDeferStmt
	slots      []int   // channel arguments before the scalar snapshots
	index      ir.Node // induction variable for a repeated site
	count      int64   // number of slots reserved, possibly more than launched
	base       int64   // first logical ID in the adapter
	stride     int64   // distance between successive launches of this site
	ordinal    int     // position in the run of launches
	prefix     int     // input bindings before the first launch
	dynamic    *ir.RangeStmt
	field      int // first argument field in the shared capture record
	target     *ir.Name
	dictionary ir.Node // static, passed directly by the adapter
	group      bool    // main publishes all siblings from one capture
	snapshot   bool    // child uses private scalar arguments
}

// Only the checker-created interval test and the source range may
// index a capture array. Both establish an index in [0, count).
func (w *workerPlan) argument(pos src.XPos, field int, index ir.Node) ir.Node {
	v := typecheck.DotField(pos, w.captures, field)
	if index == nil {
		return v
	}
	elem := ir.NewIndexExpr(pos, v, index)
	elem.SetBounded(true)
	return typecheck.Expr(elem)
}

func workerChannel(first ir.Node) *ir.Name {
	if conv, ok := first.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 {
		first = conv.X
	}
	name, _ := first.(*ir.Name)
	return name
}

// Cancellation edges and worker arguments refer to the same channel
// table. Repeated references never consume a second slot.
func (w *workerPlan) channelSlot(ch *ir.Name) (int, bool) {
	if i, ok := w.channels[ch]; ok {
		return i, true
	}
	i := len(w.channels)
	if i >= ownershipabi.MaxChannels {
		return 0, false
	}
	w.channels[ch] = i
	return i, true
}

func (c *checker) initHandoff(tasks *taskChecks) {
	if handoffWorker(c.fn) {
		c.shared = make(map[ir.Node]bool)
		for _, f := range WorkerParams(c.fn) {
			if !f.Type.IsChan() {
				continue
			}
			if x, ok := f.Nname.(*ir.Name); ok && x != nil {
				c.shared[x] = true
			}
		}
	}
	if base.Ctxt.Pkgpath != "main" || c.fn.Sym().Name != "main" {
		return
	}
	w := &c.workers
	w.stackLoops = make(map[*ir.RangeStmt]bool)
	w.channels = make(map[*ir.Name]int)
	// Reserve cancellation edges in declaration order. An intermediate
	// parent need not be a worker argument. The scheduler checks the
	// resulting topological order before linking each child.
	for _, stmt := range c.fn.Body {
		call, ok := stmt.(*ir.CallExpr)
		if !ok || !plainRuntimeCall(call, "ownershipSignalLink", 2) {
			continue
		}
		for _, arg := range call.Args {
			ch := workerChannel(arg)
			if ch == nil {
				reject(call, "cancellation requires a named signal")
				return
			}
			if _, ok := w.channelSlot(ch); !ok {
				reject(call, "too many shared channels")
				return
			}
		}
	}
	var fields []*types.Field
	// Physical slots can be reused only after all previous groups
	// have joined. A direct launch has no such proof and keeps nil
	// in the set. Only a complete join permits a loop to reuse its captures.
	unjoined := make(map[*ir.Name]bool)
	var total, occupied, children int64
	// A failure in this launch schedule leaves the plan incomplete.
	// An error in an earlier function must not suppress capture storage
	// for a valid plan that this checker will still visit.
	before := base.Errors()
	for at, phase := range tasks.workerPhases(c.fn) {
		n := c.fn.Body[at]
		if done := tasks.waits[n]; done != nil {
			delete(unjoined, done)
			if len(unjoined) == 0 {
				occupied = 0
			}
			continue
		}
		outer, _ := n.(*ir.RangeStmt)
		limits := phase.bounds
		launches := c.fn.Body[at : at+1]
		cyclic := phase.taskCycle != nil
		var remaining int64
		if cyclic {
			if len(unjoined) != 0 {
				reject(outer, "repeated WaitGroup requires an isolated launch and complete join")
				return
			}
			launches, remaining = phase.active, phase.count
		}
		for _, n := range launches {
			first, firstID := len(w.sites), total+1
			for s, loop := range tasks.launchesIn(n) {
				site := workerSite{stmt: s, count: 1, field: len(fields)}
				if loop != nil {
					site.count = workerIterations(loop)
					if site.count < 0 {
						site.count = limits.workerLimit(workerTrips(loop))
						site.dynamic = loop
					}
					if site.count < 1 {
						reject(s, "worker range requires a bounded integer or a fixed-length local array or slice")
						return
					}
					site.prefix = tasks.launchIndex(loop)
					if s == loop.Body[site.prefix] && !workerKey(c.fn, loop) {
						reject(s, "worker range requires a fresh index")
						return
					}
					if site.count > 1 {
						site.index = loop.Key
					}
				}
				if batch := tasks.batches[loop]; batch != nil {
					var next ir.Node
					if cyclic {
						next = phase.wait
					} else if at+1 < len(c.fn.Body) {
						next = c.fn.Body[at+1]
					}
					if len(unjoined) != 0 || !batch.valid(loop, next, &site, tasks) {
						reject(s, "cannot prove complete WaitGroup batch drains")
						return
					}
					site.batch = batch
					site.count = ownershipabi.InlineWorkers
				}
				// One pool per outermost loop, including nested batches.
				if cyclic || site.batch != nil || site.count > 1 && workerExchangeLoop(loop) {
					w.stackLoops[outer] = true
				}
				if site.count > ownershipabi.MaxWorkerID-occupied || site.count > ownershipabi.MaxWorkerID-total {
					reject(s, "too many direct worker spawns")
					return
				}
				occupied += site.count
				total += site.count
				call, ok := s.Call.(*ir.CallExpr)
				if !ok || !handoffWorker(directTarget(call)) || len(call.Args) != call.Fun.Type().NumParams() {
					reject(s, "goroutines are unsupported for this worker signature")
					return
				}
				args := call.Args
				target := directTarget(call)
				// Static groups reserve their complete descendant budget.
				// Streams allocate slots only on demand. Their reusable
				// ordinals cannot certify a completion count or a join.
				if w.children[target].stream {
					if cyclic || site.batch != nil || tasks.launches[s] != nil {
						reject(s, "a counted join cannot cover a stream of worker launches")
						return
					}
				} else {
					children += site.count * w.children[target].count
				}
				if children > ownershipabi.MaxWorkerID-total {
					reject(s, "too many worker spawns including child launches")
					return
				}
				// Check the original launch budget before shortening a chain.
				// All direct entry arguments still evaluate once, in main.
				if entry := w.children[target].entry; entry != nil && base.Flag.N == 0 && base.Flag.LowerL != 0 {
					call.Fun = entry
					target = entry.Func
				}
				site.group = w.children[target].group && base.Flag.N == 0 && base.Flag.LowerL != 0
				if len(WorkerParams(target)) != len(args) {
					if !c.functions[target] || !c.dictionaryArg(call, target, args[0]) {
						reject(s, "generic worker requires a static dictionary and checked body")
						return
					}
					site.dictionary = args[0]
					args = args[1:]
				}
				for _, arg := range args {
					if arg.Type() != nil && arg.Type().IsChan() {
						ch := workerChannel(arg)
						if ch == nil {
							reject(s, "worker requires the channel made by main")
							return
						}
						slot, ok := w.channelSlot(ch)
						if !ok {
							reject(s, "too many shared channels")
							return
						}
						if slices.Contains(site.slots, slot) {
							reject(s, "worker channel arguments must be distinct")
							return
						}
						site.slots = append(site.slots, slot)
						continue
					}
					if t := arg.Type(); t != nil && ValueCapture(t) {
						if site.index != nil {
							t = types.NewArray(t, site.count)
						}
						fields = append(fields, types.NewField(s.Pos(), typecheck.LookupNum("arg", len(fields)), t))
					}
				}
				done := tasks.launches[s]
				if done != nil {
					if slot, ok := w.channels[done]; !ok || !slices.Contains(site.slots, slot) {
						reject(s, "worker is missing its completion handle")
						return
					}
				}
				if site.batch != nil {
					if len(site.slots) != 1 || len(args) == 0 || !args[0].Type().IsChan() || len(s.Init()) != 0 {
						reject(s, "batched workers require a private completion channel")
						return
					}
					for _, arg := range args[1:] {
						// Only lifted immutable reads can add a load to a batch.
						// The normal launch check verifies its source is still live.
						if len(arg.Init()) != 0 || arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL && tasks.loads[arg] != target {
							reject(s, "batched workers require simple capture arguments")
							return
						}
					}
					site.batch.split(c.fn, loop)
				}
				if cyclic {
					// A full drain accounts for every activation. Only roots
					// consume capture slots. A split batch drains at each reuse.
					if site.batch != nil {
						remaining = ownershipabi.InlineWorkers
					}
					signals := 1 + w.children[target].count
					if tasks.joinsDescendants(s) {
						signals = 1
					}
					if done != phase.done || site.count*signals > remaining {
						reject(s, "repeated WaitGroup requires a private completion channel")
						return
					}
					remaining -= site.count * signals
				} else {
					unjoined[done] = true
				}
				w.sites = append(w.sites, site)
			}
			// Main must publish strictly increasing IDs. Number launches by
			// iteration, then by source position. Captures stay per site so
			// a worker only ever indexes an array of its own argument type.
			sites := w.sites[first:]
			for i := range sites {
				sites[i].base = firstID + int64(i)
				sites[i].stride = int64(len(sites))
				sites[i].ordinal = i
			}
		}
		if cyclic {
			if remaining != 0 {
				reject(outer, "cannot account for all repeated WaitGroup completions")
				return
			}
			occupied = 0
		}
	}
	if base.Errors() != before {
		return
	}
	if len(fields) != 0 {
		w.captures = ir.NewNameAt(c.fn.Pos(), typecheck.Lookup("ownership.args"), types.NewStruct(fields))
		w.captures.Class = ir.PEXTERN
		typecheck.Target.Externs = append(typecheck.Target.Externs, w.captures)
	}
}

func sharedChan(pos src.XPos, typ *types.Type, index, count int, capacity ir.Node, size int64) ir.Node {
	ch := typecheck.Call(pos, typecheck.LookupRuntime("ownershipSharedChan"), ir.Nodes{ir.NewUintptr(pos, int64(index)), ir.NewUintptr(pos, int64(count)), capacity, ir.NewUintptr(pos, size)}, false)
	return typecheck.ConvNop(ch, typ)
}

func (c *checker) spawn(n *ir.GoDeferStmt) ir.Node {
	w := &c.workers
	if plan := w.children[c.fn]; len(plan.sites) != 0 {
		target, snapshot := childTarget(c.fn, n)
		if w.next >= len(plan.sites) || plan.sites[w.next].stmt != n || plan.sites[w.next].target != target || snapshot && !plan.sites[w.next].snapshot {
			reject(n, "child worker requires checked launch arguments and source order")
			return n
		}
		index := plan.index(w.next)
		edge := plan.sites[w.next]
		w.next++
		return c.spawnChild(edge, index)
	}
	call, ok := n.Call.(*ir.CallExpr)
	if w.next >= len(w.sites) || w.sites[w.next].stmt != n || !ok || call.Op() != ir.OCALLFUNC {
		reject(n, "goroutines are unsupported outside a direct shared-channel worker call in main")
		return n
	}
	target, ok := call.Fun.(*ir.Name)
	if !ok || target.Class != ir.PFUNC || !handoffWorker(target.Func) ||
		(!c.functions[target.Func] && !target.Sym().Pkg.Direct && !replayedTemplateCall(typecheck.Target, call, target.Func)) || len(call.Args) != target.Type().NumParams() || len(call.Init()) != 0 {
		reject(n, "goroutines are unsupported for this worker signature")
		return n
	}
	site := &w.sites[w.next]
	if loop := site.dynamic; loop != nil {
		count := site.count
		if site.batch != nil {
			count = site.batch.limit
		}
		if limit := c.workerLimit(workerTrips(loop)); limit < 0 || limit > count || site.prefix+site.ordinal >= len(loop.Body) || loop.Body[site.prefix+site.ordinal] != n ||
			site.batch != nil && len(loop.Body) != 2 || site.index != nil && site.index != loop.Key {
			reject(n, "cannot verify worker capture bound")
			return n
		}
	}
	args := call.Args
	if site.dictionary != nil {
		if args[0] != site.dictionary || !c.dictionaryArg(call, target.Func, args[0]) {
			reject(n, "invalid worker dictionary")
			return n
		}
		args = args[1:]
	}
	// Channel handles are invariant across all iterations of a
	// launch site. Snapshot the other arguments in source order, even
	// when channels and values alternate in the function signature.
	params := WorkerParams(target.Func)
	if len(args) != len(params) {
		reject(n, "worker argument count differs from signature")
		return n
	}
	handles := 0
	var values ir.Nodes
	for i, param := range params {
		if !param.Type.IsChan() {
			values = append(values, args[i])
			continue
		}
		ch := workerChannel(args[i])
		slot, known := w.channels[ch]
		if !known || !c.shared[ch] || handles >= len(site.slots) || slot != site.slots[handles] {
			reject(n, "worker requires the channel made by main")
			return n
		}
		handles++
	}
	if handles != len(site.slots) {
		reject(n, "worker channel count differs from signature")
		return n
	}
	pos := n.Pos()
	init := ir.TakeInit(n)
	site.target = target
	w.next++
	// A scalar argument may change the induction variable through a
	// closure or a synchronous borrow. Save the proven in-range value
	// before evaluating any part of the launch.
	var index ir.Node
	if site.index != nil {
		key := site.index
		if site.batch != nil {
			key = batchIndex(key)
			index = site.batch.slot
		} else {
			index = typecheck.TempAt(pos, c.fn, key.Type())
		}
		save := typecheck.Stmt(ir.NewAssignStmt(pos, index, key))
		init = append(ir.Nodes{save}, init...)
	}
	var dst ir.Nodes
	for i, arg := range values {
		if scalar(arg.Type()) {
			c.value(arg)
		} else if !c.plainLiteral(arg) {
			c.place(arg)
		}
		dst = append(dst, w.argument(pos, site.field+i, index))
	}
	if len(dst) != 0 {
		init = append(init, typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, dst, values)))
	}
	start := w.phases.launch[target.Func]
	// A short range leaves a gap in the capture record. Pass the
	// logical slot explicitly so later sites cannot fill that gap.
	spawn := func(base int64, compute bool, mask ir.Node) {
		var entry ir.Node = ir.NewInt(pos, base)
		if index != nil {
			offset := typecheck.Conv(index, types.Types[types.TINT])
			if site.stride > 1 {
				offset = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OMUL, offset, ir.NewInt(pos, site.stride)))
			}
			entry = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OADD, entry, offset))
		}
		call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipSpawn"), ir.Nodes{ir.NewBool(pos, compute), entry, mask}, false)
		if site.stride > 1 && !validWorkerEntry(call.(*ir.CallExpr).Args[1], base, site.stride, index) {
			reject(n, "cannot verify interleaved worker entry")
		}
		bindShareEvent(n, call)
		init = append(init, call)
	}
	if plan := w.children[target.Func]; site.group && plan.guards != nil {
		before := len(init)
		mask := w.groupMask(pos, c.fn, site, index, plan.guards, &init)
		spawn(site.base, false, mask)
		if !w.validGroupMask(init[before:], site, index, plan) {
			reject(n, "invalid conditional worker launches")
			return n
		}
	} else if site.group {
		// Prepare the immutable arguments once. The first child opens
		// the record. Each later sibling refers to that same record.
		edges := w.children[target.Func].sites
		before := len(init)
		for i := range edges {
			spawn(site.base+int64(i)*ownershipabi.ChildOffset, false, ir.NewInt(pos, 1))
		}
		if !validGroupSpawns(init[before:], site.base, site.stride, index, edges) {
			reject(n, "invalid forwarded worker launches")
			return n
		}
	} else {
		spawn(site.base, start, ir.NewInt(pos, 1))
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

// The scheduler can cancel a queued continuation when main exits.
// At this edge the preceding communication has committed, so the
// ordinary scope cleanup includes every owner received by this worker.
func (c *checker) computeGuard(pos src.XPos) ir.Node {
	return c.workerGuard(pos, "ownershipCompute")
}

func (c *checker) workerGuard(pos src.XPos, name string, args ...ir.Node) ir.Node {
	cancelled := typecheck.Call(pos, typecheck.LookupRuntime(name), args, false)
	drops := append(c.cleanup(pos, frameExit(nil)), ir.NewReturnStmt(pos, nil))
	return typecheck.Stmt(ir.NewIfStmt(pos, cancelled, drops, nil))
}

// Keep the finite set of possible worker entries visible to the linker.
// No function pointer, caller stack address or interface crosses a launch.
func (c *checker) finishWorkers() {
	w := &c.workers
	if len(w.sites) == 0 {
		plan := w.children[c.fn]
		plan.markLoops()
		if w.next != len(plan.sites) || len(plan.sites) != 0 && !validChildGuards(c.fn.Body, plan) {
			reject(c.fn, "incomplete child launch plan")
		} else if len(plan.sites) != 0 {
			markTerminalChildren(c.fn.Body)
		}
		return
	}
	if !w.validSequenceLaunches(typecheck.Target.OwnershipSequences) {
		reject(c.fn, "cannot verify shared sequence capacity against worker launches")
		return
	}
	if w.next != len(w.sites) || !w.validChannels() {
		reject(c.fn, "incomplete worker launch plan")
		return
	}
	pos := w.sites[0].stmt.Pos()
	adapter := ir.NewFunc(pos, pos, typecheck.Lookup("ownership.worker"), types.NewSignature(nil, nil, nil))
	adapter.Pragma = ir.Nosplit | ir.Noinline
	if base.Flag.Std {
		// The runtime dispatch trampoline calls this generated symbol
		// by name. Permit that standard-library reference for commands
		// built in GOROOT too. The linker checks its exact caller.
		adapter.Linksym().Set(obj.AttrLinknameStd, true)
	}
	typecheck.DeclFunc(adapter)
	defer typecheck.FinishFuncBody()
	var id *ir.Name
	arms := w.dispatchSites()
	if len(arms) > 1 || arms[0].count > 1 {
		id = typecheck.TempAt(pos, adapter, types.Types[types.TINT])
		load := typecheck.Call(pos, typecheck.LookupRuntime("ownershipWorkerID"), nil, false)
		adapter.Body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, id, load)))
	}
	for _, site := range arms {
		pos := site.stmt.Pos()
		var offset, index ir.Node
		if site.index != nil {
			offset = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, id, ir.NewInt(pos, site.base)))
			index = offset
			if site.stride > 1 {
				index = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ODIV, offset, ir.NewInt(pos, site.stride)))
			}
		}
		params := WorkerParams(site.target.Func)
		var args ir.Nodes
		if site.dictionary != nil {
			args = append(args, site.dictionary)
		}
		handle, field := 0, site.field
		var reader childReader
		if site.snapshot {
			reader.count = childWords(params)
		}
		for _, param := range params {
			if param.Type.IsChan() {
				args = append(args, sharedChan(pos, param.Type, site.slots[handle], 0, ir.NewUintptr(pos, 0), 0))
				handle++
				continue
			}
			if site.snapshot {
				args = append(args, reader.read(pos, param.Type))
				continue
			}
			var idx ir.Node
			if index != nil {
				idx = ir.DeepCopy(src.NoXPos, index)
			}
			args = append(args, w.argument(pos, field, idx))
			field++
		}
		call := typecheck.Call(pos, site.target, args, false).(*ir.CallExpr)
		call.NoInline = true
		if id == nil {
			adapter.Body = ir.Nodes{call}
			break
		}
		var test ir.Node
		if index == nil {
			test = ir.NewBinaryExpr(pos, ir.OEQ, id, ir.NewInt(pos, site.base))
		} else {
			span := (site.count-1)*site.stride + 1
			test = ir.NewBinaryExpr(pos, ir.OLT, typecheck.Conv(offset, types.Types[types.TUINT]), ir.NewInt(pos, span))
			if site.stride > 1 {
				rem := ir.NewBinaryExpr(pos, ir.OMOD, ir.DeepCopy(src.NoXPos, offset), ir.NewInt(pos, site.stride))
				match := ir.NewBinaryExpr(pos, ir.OEQ, rem, ir.NewInt(pos, 0))
				test = ir.NewLogicalExpr(pos, ir.OANDAND, test, match)
			}
		}
		adapter.Body.Append(typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{call, ir.NewReturnStmt(pos, nil)}, nil)))
	}
	if id != nil {
		adapter.Body.Append(typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false))
	}
	if !w.validAdapter(adapter, id) {
		reject(c.fn, "cannot verify worker dispatch and capture slots")
	}
}

// exchangeWord packs a value for immediate exchange or a delayed select.
func (c *checker) exchangeWord(pos src.XPos, value ir.Node) ir.Node {
	if value == nil || EmptyStruct(value.Type()) {
		return ir.NewZero(pos, types.Types[types.TUINT64])
	}
	return PackWord(c.fn, value)
}

func (c *checker) exchange(n, channel, value ir.Node, dst *ir.AssignStmt) ir.Node {
	pos := n.Pos()
	send := value != nil
	args := ir.Nodes{typecheck.ConvNop(channel, types.Types[types.TUNSAFEPTR]), c.exchangeWord(pos, value), ir.NewBool(pos, send)}
	stmts := ir.TakeInit(n)
	result := ir.BlankNode
	if dst != nil {
		result = typecheck.TempAt(pos, c.fn, types.Types[types.TUINT64])
	}
	name := "ownershipExchange"
	if channel.(*ir.Name).Class == ir.PPARAM {
		name = "ownershipWorkerExchange"
	}
	call := typecheck.Call(pos, typecheck.LookupRuntime(name), args, false)
	if !send && frameMain(c.fn) {
		bindShareEvent(n, call)
	}
	stmts = append(stmts, c.checkedExchange(pos, result, call)...)
	if dst != nil {
		dst.Y = UnpackWord(result, dst.Y.Type())
		dst.SetTypecheck(0)
		stmts = append(stmts, typecheck.Stmt(dst))
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, stmts))
}

// The runtime can resume a goroutine solely to drop its owners. Establish
// the result slot's final ownership before taking the cancellation exit.
func (c *checker) checkedExchange(pos src.XPos, dst, call ir.Node, extra ...ir.Node) ir.Nodes {
	cancelled := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	assign := ir.NewAssignListStmt(pos, ir.OAS2, append(ir.Nodes{dst, cancelled}, extra...), ir.Nodes{call})
	drops := append(c.cleanup(pos, frameExit(nil)), ir.NewReturnStmt(pos, nil))
	return ir.Nodes{typecheck.Stmt(assign), typecheck.Stmt(ir.NewIfStmt(pos, cancelled, drops, nil))}
}

// exchangePointer writes back exactly what the frame still owns. A
// completed send leaves nil. On cancellation the mailbox can return an
// undelivered send or a delivery that the worker never consumed.
func (c *checker) exchangePointer(n, channel ir.Node, p *ir.Name, sending bool) ir.Node {
	pos := n.Pos()
	c.guardDrop(p)
	if !sending {
		c.newCaptureDrop(p)
	}
	slot := c.dropSlot(p)
	var value ir.Node = ir.NewNilExpr(pos, p.Type())
	if sending {
		value = p
	}
	args := ir.Nodes{typecheck.ConvNop(channel, types.Types[types.TUNSAFEPTR]), value, ir.NewBool(pos, sending)}
	init := ir.TakeInit(n)
	elem := p.Type().Elem()
	name := "ownershipExchangePointer"
	if channel.(*ir.Name).Class == ir.PPARAM {
		name = "ownershipWorkerExchangePointer"
	}
	if n == c.rangeReceive {
		// Cancellation first restores the slot and drops the whole
		// frame. A drained channel has no owner to drop or expose.
		call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipDrainPointer", elem), args[:1], false)
		init = append(init, c.checkedExchange(pos, slot, call)...)
		empty := ir.NewBinaryExpr(pos, ir.OEQ, slot, ir.NewNilExpr(pos, slot.Type()))
		init = append(init, ir.NewIfStmt(pos, empty, ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil))
	} else {
		call := typecheck.Call(pos, typecheck.LookupRuntime(name, elem, elem), args, false)
		if !sending && frameMain(c.fn) {
			bindShareEvent(n, call)
		}
		init = append(init, c.checkedExchange(pos, slot, call)...)
	}
	if !sending && slot != p {
		// Preserve the original declaration as the unique definition of p.
		as := n.(*ir.AssignStmt)
		as.Y = slot
		init = append(init, as)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

func (c *checker) receiveShared(n ir.Node, recv *ir.UnaryExpr, dst ir.Nodes, direct bool) ir.Node {
	if fixedSlice(recv.Type()) {
		return c.receiveSlice(n, recv, direct)
	}
	if len(recv.Init()) == 0 && len(dst) == 2 && wordValue(recv.Type()) {
		return c.commaReceive(n.(*ir.AssignListStmt), recv.X)
	}
	if len(recv.Init()) != 0 || len(dst) > 1 {
		reject(n, "shared channel requires a single-value receive")
		return n
	}
	if recv.Type().IsPtr() {
		if direct && len(n.Init()) == 0 && (len(dst) == 0 || len(dst) == 1 && ir.IsBlank(dst[0])) {
			return c.discardPointer(n, recv.X)
		}
		if !direct || len(dst) != 1 {
			reject(n, "pointer receive requires a fresh local owner")
			return n
		}
		p, ok := dst[0].(*ir.Name)
		if !ok || ir.IsBlank(p) || p.Class != ir.PAUTO || p.Curfn != c.fn || p.IsClosureVar() || p.Defn != n || !types.Identical(p.Type(), recv.Type()) || c.live[p] != 0 {
			reject(n, "pointer receive requires a fresh local owner")
			return n
		}
		c.declare(p)
		c.heap = append(c.heap, p)
		transfer := c.exchangePointer(n, recv.X, p, false)
		// A range has a separate closed-channel edge. Every ordinary
		// receive, including a staged assignment, must prove the same
		// delivery and cancellation contract as a winning select arm.
		if n != c.rangeReceive && !selectedPointer(ir.Nodes{transfer}, recv.X, p, c.dropSlot(p), nil, false) {
			reject(n, "unverified pointer transfer on receive")
		}
		return transfer
	}
	if len(dst) == 0 {
		return c.exchange(n, recv.X, nil, nil)
	}
	p, ok := dst[0].(*ir.Name)
	if !ok || !ir.IsBlank(p) && !wordValue(p.Type()) {
		reject(n, "shared receive requires a named value")
		return n
	}
	c.write(p)
	return c.exchange(n, recv.X, nil, n.(*ir.AssignStmt))
}
