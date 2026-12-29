// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ownership checks a closed subset of typed Go IR.
// A pointer owns an object or borrows from a live root. Checked calls
// and local projections preserve that root. Channel sends transfer owners.
package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"maps"
	"slices"
)

func reject(n ir.Node, message string) {
	base.ErrorfAt(n.Pos(), 0, "ownership: %s", message)
}

// wordScalar values can be encoded as integers without changing Go
// equality. Floating-point values need ordinary typed operations for
// signed zero, infinities and NaNs.
func wordScalar(t *types.Type) bool { return t.IsInteger() || t.IsBoolean() }

func scalar(t *types.Type) bool { return wordScalar(t) || t.IsFloat() }

func plain(t *types.Type) bool {
	return scalar(t) || ((t.IsArray() || t.IsStruct()) && !t.HasPointers())
}

const maxAggregateSize = 128

// A small pointer-free aggregate is copied in full across the call.
// The caller and callee have distinct storage, with no alias to track.
func smallAggregate(t *types.Type) bool {
	return t != nil && (t.IsStruct() || t.IsArray()) && !t.HasPointers() && t.Size() > 0 && t.Size() <= maxAggregateSize
}

func view(t *types.Type) bool { return t.IsSlice() && plain(t.Elem()) }

func pointer(t *types.Type) bool { return t.IsPtr() && plain(t.Elem()) }

// Check runs before inlining so ownership rules hold at source call boundaries.
func Check(pkg *ir.Package, readTemplate func(*ir.Package, *ir.Func) *ir.Func) (drops DropPlan) {
	checkInputs(pkg)
	if base.Errors() != 0 {
		return
	}
	if base.Flag.Std && base.Ctxt.Pkgpath == "reflect" {
		checkReflectionDecls(pkg)
		if base.Errors() != 0 {
			return
		}
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { structureForwardExits(fn) })
	}
	validateSingletons(pkg)
	if base.Errors() != 0 {
		return
	}
	lowerStaticCells(pkg)
	collectStaticRecords(pkg)
	pkg.OwnershipPublished = publishedValues(pkg)
	recordUnwrapMethods(pkg)
	stateless := recordErrorCodes(pkg)
	messages := messageFactories(pkg)
	// The checked system calls read the target table implicitly.
	// Consume it before pruning unreferenced package initializers.
	var errnoTable string
	if base.Ctxt.Pkgpath == "syscall" && base.Flag.Std {
		errnoTable = takeErrnos(pkg)
	} else if base.Ctxt.Pkgpath == "internal/poll" && base.Flag.Std && pkg.OwnershipErrnos != nil {
		errnoTable = packErrnos(pkg.OwnershipErrnos)
	}
	takeFieldIntrinsic(pkg)
	takeContextIntrinsics(pkg)
	if base.Errors() != 0 {
		return
	}
	omitRegistrations(pkg)
	if base.Flag.Cfg.OwnershipRoots != nil && base.Ctxt.Pkgpath != "main" {
		specializeForwarders(pkg, readTemplate)
		specializeWindows(pkg, readTemplate)
	}
	droppedAliases := selectFunctions(pkg, base.Flag.Cfg.OwnershipRoots)
	lowerConstantMaps(pkg)
	placeGraphs(pkg, readTemplate)
	if base.Errors() != 0 {
		return
	}
	contextWaits := contextSignals(pkg.OwnershipSignals)
	pkg.OwnershipSignals = nil
	if base.Ctxt.Pkgpath != "main" {
		contextWaits = lowerContexts(pkg, readTemplate)
	}
	if base.Errors() != 0 {
		return
	}
	droppedAliases = consumePanicAliases(pkg) || droppedAliases
	exportLaunchers(pkg)
	exportCollections(pkg)
	intrinsic := takeIntrinsicStub(pkg)
	files := planFileOperations(pkg, errnoTable)
	if base.Errors() != 0 {
		return
	}
	expandErrorTails(pkg, readTemplate)
	if base.Errors() != 0 {
		return
	}
	if types.PkgMap()["sync"] != nil && base.Ctxt.Pkgpath != "sync" {
		lowerPools(pkg)
		if base.Errors() != 0 {
			return
		}
	}
	frames, receivers := bindSyncMethods(pkg, readTemplate)
	// Receiver specialization can expose new calls with address
	// results. Check their source tuples before lowering errors.
	if base.Errors() == 0 {
		lowerSocketResults(pkg)
	}
	if base.Errors() != 0 {
		return
	}
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range pkg.Funcs {
			if frameMain(fn) {
				ir.WithFunc(fn, func() { normalizeLaunchTail(fn) })
			}
		}
	}
	resolveChannelBindings(pkg)
	expandChannelCalls(pkg, readTemplate, frames)
	if base.Errors() != 0 {
		return
	}
	// Expand only retained callers. A library can invoke a local or
	// imported callback template even when other callers were omitted.
	promoted := make(promotedSlices)
	ownerSlots := make(map[*ir.Func]*ownerSlotPlan)
	dispatch := dispatchRecords{fields: make(map[*types.Type]dispatchKind), promoted: promoted, slots: ownerSlots}
	expandCallbacks(pkg, readTemplate, &dispatch)
	expandRecordInitializers(pkg, readTemplate)
	if base.Errors() != 0 {
		return
	}
	pkg.OwnershipSourceNoInline = make(map[*ir.Func]bool, len(pkg.Funcs))
	for _, fn := range pkg.Funcs {
		pkg.OwnershipSourceNoInline[fn] = fn.Pragma&ir.Noinline != 0
	}
	privateCaps := make(map[*ir.Name]bool)
	var converted ir.NameSet
	selectResultPaths(pkg, readTemplate, privateCaps)
	expandSliceUpdates(pkg, readTemplate, privateCaps)
	joinSliceTails(pkg)
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range pkg.Funcs {
			if concreteBody(fn) {
				normalizeLaunchLoops(fn)
				if frameMain(fn) {
					lowerValueChannels(pkg, fn)
				}
			}
		}
	}
	initializers := dispatch.lowerTreeConstructors(pkg, readTemplate)
	if base.Errors() != 0 {
		return
	}
	lowerBorrowedFactories(pkg)
	methods := dispatch.lowerRecordAccesses(pkg, initializers)
	projectRecordLoans(pkg, &dispatch, methods)
	lowerLinkPaths(pkg)
	exportCallbacks(pkg)
	exportInterfaceTemplates(pkg)
	// Lowering a buffer, append or byte conversion can change spare capacity.
	// Keep the source restrictions through borrow inference, when an
	// otherwise invisible difference can become observable via an alias.
	var resultSlices ir.NameSet
	var capacityChecks []*capacityFlow
	windows := make(lengthWindows)
	// Expose interface fields before specializing calls to imported bodies.
	// Keep the same slice origins and retirements for sibling fields
	// when the remaining records are split after factory lowering.
	for _, fn := range pkg.Funcs {
		// Calls through a record receiver can expose function fields
		// only after the method has been projected into the caller.
		if dispatch.split(fn, interfaceField|functionField)&functionField != 0 {
			resolveLocalFunctions(fn)
		}
		ir.WithFunc(fn, func() { selectLocalProtocols(fn) })
		if dispatch.placed[fn] {
			ir.WithFunc(fn, func() { foldStableAliases(fn, interfaceParameterType) })
		}
	}
	if base.Errors() != 0 {
		return
	}
	// Resolve optional methods and concrete argument types before
	// checking whether a helper forwards a private builder write.
	buffers := lowerInterfaceParams(pkg, receivers)
	if base.Errors() == 0 {
		expandInterfaceUpdates(pkg, privateCaps)
	}
	if base.Errors() == 0 {
		lowerReflection(pkg)
	}
	if base.Errors() == 0 {
		lowerFieldLookups(pkg)
	}
	if base.Errors() != 0 {
		return
	}
	// Resolve interfaces with error results before inferring the error
	// convention. Include synthesized dispatchers in the same proof.
	traps := make(map[*ir.Func]ir.Node)
	orders := make(map[*ir.Func]callOrders)
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			lowerLocalInterfaces(fn, traps, ownerSlots[fn], receivers)
			if len(pkg.OwnershipStaticRecords) != 0 {
				foldStaticAliases(fn)
			}
			// Canonicalize pointer copies before splitting a reset into
			// two lifetimes. Later reads through either name must see
			// the new receiver, including reads through an interface.
			foldStableAliases(fn, borrowedRecord)
			// Interface slots are now typed pointers. Collapse only
			// stable copies before checking every access on the owner.
			if len(receivers.loans) != 0 {
				foldStableAliases(fn, receivers.loanType)
			}
		})
	}
	if base.Errors() != 0 {
		return
	}
	if len(receivers.loans) != 0 {
		receivers.verifyLocalMethods()
		if base.Errors() != 0 {
			return
		}
	}
	// Borrow the original slot after resolving any stored writer interfaces.
	encoders := lowerBuilders(pkg, privateCaps, readTemplate)
	if base.Errors() != 0 {
		return
	}
	resetReceivers := lowerRecordResets(pkg)
	verifyTemplates(pkg)
	if base.Errors() != 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if o := resolveIndexNames(fn, windows); o != nil {
			orders[fn] = o
		}
		proveFilter(fn)
		proveReadPrefixes(fn, buffers)
	}
	if base.Errors() != 0 {
		return
	}
	lowerSingletonCalls(pkg)
	if base.Errors() != 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		proveWriteCounts(fn)
	}
	counts := countProofs{guards: make(map[*ir.BinaryExpr]*ir.Name), windows: windows}
	var publications messagePublications
	if types.PkgMap()["sync/atomic"] != nil {
		publications = make(messagePublications)
	}
	lowerMessages(pkg, messages, counts, publications, stateless)
	verifySentinels(pkg)
	tables, lengths := collectTables(pkg, base.Flag.Cfg.OwnershipRoots)
	if len(tables) != 0 {
		for _, fn := range pkg.Funcs {
			tables.foldAliases(fn)
		}
	}
	checkRegistrations(pkg)
	if base.Errors() != 0 {
		return
	}
	// A type alias can name sync.Mutex without a direct import of sync.
	checkLocks := types.PkgMap()["sync"] != nil && base.Ctxt.Pkgpath != "sync"
	checkAtomics := types.PkgMap()["sync/atomic"] != nil && base.Ctxt.Pkgpath != "sync/atomic"
	var tasks taskChecks
	tasks.signals = contextWaits
	if types.PkgMap()["time"] != nil {
		for _, fn := range pkg.Funcs {
			if frameMain(fn) && concreteBody(fn) {
				ir.WithFunc(fn, func() { lowerCallbackTimers(pkg, fn) })
				if base.Errors() != 0 {
					return
				}
			}
		}
	}
	var initializations initializationSites
	if checkLocks || checkAtomics {
		lowerSyncRecords(pkg)
	}
	if checkLocks {
		initializations = lowerInitializations(pkg)
		if base.Errors() != 0 {
			return
		}
		tasks.lowerWaitGroups(pkg)
		if base.Errors() == 0 {
			lowerSyncMaps(pkg)
		}
		// A failed lowering can leave sync calls in the body. They are
		// not mutex operations and cannot be audited as critical sections.
		if base.Errors() != 0 {
			return
		}
	}
	if checkAtomics {
		pointerCells := make(pointerValues)
		if tasks.lowerAtomicValues(pkg, pointerCells, publications) {
			if base.Errors() != 0 {
				return
			}
			checkLocks = true
		}
		if tasks.lowerPublications(pkg, pointerCells) {
			if base.Errors() != 0 {
				return
			}
			checkLocks = true
		}
	}
	checkPackageVariables(pkg, tables)
	runtimePkg := checkPackageImports(pkg, droppedAliases)
	if base.Errors() != 0 {
		return
	}
	var shares []*sharedCapture
	if checkLocks || checkAtomics {
		shares = tasks.sharedCaptures(pkg)
		tasks.checkLaunchInputs()
		if base.Errors() != 0 {
			return
		}
	}
	if checkAtomics {
		auditAtomics(pkg)
	}
	if checkLocks {
		for _, fn := range pkg.Funcs {
			ir.WithFunc(fn, func() { lowerDeferredUnlock(fn) })
		}
		initializations.publish(pkg)
		tasks.auditMutexes(pkg)
	}
	if base.Errors() != 0 {
		return
	}
	before := base.Errors()
	lowerRecordFields(pkg)
	if base.Errors() != before {
		return
	}
	// Record transfers need the original constructor, before
	// lowerRecordFactories replaces its result with the slice.
	packets := make(packetViews)
	packets.lower(pkg, types.TPTR)
	if base.Errors() != before {
		return
	}
	lowerAppendWriters(pkg, privateCaps)
	if base.Errors() != before {
		return
	}
	lowerRecordFactories(pkg)
	if base.Errors() != before {
		return
	}
	lowerClosureResults(pkg)
	lowerWorkerLiterals(pkg, &tasks)
	if len(shares) != 0 && base.Errors() == before {
		tasks.transferShares(pkg, shares)
	}
	tasks.lowerLaunchOwners(pkg)
	captures := assignmentCaptures(pkg.Funcs)
	late := make(map[*ir.CallExpr]int)
	handlers := deferredLiterals(pkg.Funcs, late)
	discardUnusedRecoveryWrappers(pkg)
	if base.Errors() != before {
		return
	}
	// Enroll synthesized dispatchers before collecting the checked call graph.
	reductions := recursionIndex{funcs: pkg.Funcs}
	var factoryCalls []*ir.CallExpr
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			if isClone(fn) {
				saveSummary(pkg, fn, ir.OwnershipSummary{Result: freshResult})
				return
			}
			// Chain literals introduce pointer appends and initialized owners.
			lowerChains(fn)
			lowerReceiveValues(fn)
			lowerPointerBatches(fn)
			foldRowTransfers(fn)
			plan := ownerSlots[fn]
			if plan == nil {
				plan = new(ownerSlotPlan)
			}
			// Expose graph leaves before lowering new(value) and
			// staging operands that can fail during initialization.
			tasks.splitPrivateGraphs(fn, captures)
			if base.Errors() != 0 {
				return
			}
			factoryCalls = append(factoryCalls, lowerInitializers(fn, captures, plan)...)
			bindByteArguments(fn)
			lowerLocalClones(fn, privateCaps, &converted)
			lowerReduction(&reductions, fn)
			beforeFields := len(promoted)
			recordSelection{keep: resetReceivers}.lowerLocalRecords(fn, promoted, plan)
			if len(promoted) != beforeFields && base.Errors() == 0 {
				counts.recordUses(fn, promoted)
			}
			// Splitting a record can expose a header copied into a
			// field. Check those aliases before allocation lowering
			// adds its own capacity queries for cleanup.
			if len(privateCaps) != 0 {
				for _, p := range fn.Dcl {
					if privateCaps[p] {
						if flow := windows.checkAppendCapacity(fn, privateCaps, converted); flow != nil {
							capacityChecks = append(capacityChecks, flow)
						}
						break
					}
				}
			}
			foldStableAliases(fn, BorrowableMapType)
			lowerMapLiterals(fn)
			guarded := plan.guards.collect(fn)
			lowerOwnerMaps(fn, plan)
			if guarded {
				foldEntryKeys(fn)
			}
			if plan.entries != nil || plan.drops != nil || plan.pending != nil || plan.guards != nil {
				ownerSlots[fn] = plan
			}
			lowerLocalInterfaces(fn, traps, plan, nil)
			if len(pkg.OwnershipStaticRecords) != 0 {
				foldStaticAliases(fn)
			}
		})
	}
	if base.Errors() != before {
		return
	}
	// Split local records before inferring queue layouts. A field
	// sent by its owner must have a distinct declaration and storage.
	packets.lower(pkg, types.TSLICE)
	if base.Errors() != before {
		return
	}
	pkg.OwnershipValueWorkers = valueWorkers(pkg)
	packets.workerBuffers(pkg)
	// Both forms of exit propagation need the final worker
	// signatures. In particular, a channel carrying a slice is
	// represented by a pointer channel only after packet lowering.
	if runtimePkg != nil && base.Errors() == before && !lowerWorkerExits(pkg, runtimePkg, handlers.observations.runtimeError) {
		base.Errorf("ownership: import of %q is unsupported except for direct Goexit calls at worker entries or checked runtime.Error assertions", "runtime")
	}
	if base.Errors() != before {
		return
	}
	// Range-defer lowering appends drain functions while checking these bodies.
	// Only this original set participates in write-effect inference.
	checked := pkg.Funcs
	for _, fn := range checked {
		if concreteBody(fn) && listResultType(fn.Type()) {
			if x, ok := fn.Type().Param(0).Nname.(*ir.Name); !ok || x == nil || ir.Reassigned(x) || x.Addrtaken() {
				reject(fn, "string list result requires an immutable first parameter")
			} else {
				fact := pkg.OwnershipSummaries[fn]
				fact.Result = freshResult
				saveSummary(pkg, fn, fact)
				fn.Pragma |= ir.Noinline
			}
		}
		copyListElements(fn)
		recordStringRelay(pkg, fn)
	}
	recordViews(pkg, checked)
	recordStringResults(pkg, checked)
	var joinedLoans map[*ir.Func]map[*ir.Name]*joinedLoan
	effects := effects{tables: tables, encoders: encoders, callers: make(map[*ir.Name][]*ir.Name)}
	contracts := make(contractCalls)
	fields := fieldResults(pkg, checked)
	searches := searchResults(checked)
	functions := make(map[*ir.Func]bool)
	for _, fn := range checked {
		functions[fn] = true
		windows.rangeWrites(fn)
		if offset, ok := fields[fn]; ok {
			saveSummary(pkg, fn, ir.OwnershipSummary{Result: fieldResult, FieldOffset: offset})
		} else {
			recordResultParam(pkg, fn)
		}
		recordPrefix(pkg, fn)
		recordStride(pkg, fn)
		if n := receiverFieldCount(fn); n != 0 {
			fact := pkg.OwnershipSummaries[fn]
			fact.ReceiverFields = receiverFields(fn, n)
			saveSummary(pkg, fn, fact)
		}
		if fn.Sym().Linkname == "" && fn.Pragma&^ir.Noinline == 0 && concreteBody(fn) {
			ir.WithFunc(fn, func() {
				if pkg.OwnershipSummaries[fn].Result != viewResult && lowerFixedFactory(pkg, fn) {
					fact, ok := fixedFactorySummary(fn)
					if !ok {
						reject(fn, "cannot verify fixed slice factory")
						return
					}
					fact.SliceField = pkg.OwnershipSummaries[fn].SliceField
					saveSummary(pkg, fn, fact)
				} else if pkg.OwnershipSummaries[fn].SliceField != 0 {
					reject(fn, "record factory requires a fixed slice allocation")
				}
			})
		}
	}
	recordSliceResults(pkg, checked, handlers)
	// A suspended helper may return fresh owners. Cancellation needs
	// their transfer contracts before choosing the result convention.
	if base.Errors() != before {
		return
	}
	deadlines := make(selectDeadlines)
	for _, fn := range checked {
		ir.WithFunc(fn, func() {
			lowerPrivateSends(fn)
			factoryCalls = append(factoryCalls, stageSendOperands(fn, deadlines)...)
		})
	}
	var results cancelResults
	planCancellation(pkg, &results, contextWaits)
	if base.Errors() != before {
		return
	}
	// Staging happens before local return summaries are available.
	// Never treat a relay or a field borrow as a private allocation.
	// The final audit below also requires a verified fresh result.
	for _, call := range factoryCalls {
		if !freshPointerCall(call, true) {
			reject(call, "pointer replacement requires a fresh result")
		}
	}
	if base.Errors() != before {
		return
	}
	receives := make(sliceReceives)
	parallelStores := make(map[*ir.Func]ir.NameSet)
	for _, fn := range checked {
		var parallel ir.NameSet
		ir.WithFunc(fn, func() {
			parallel = stageSliceStores(fn, ownerSlots[fn], promoted)
			factoryCalls = append(factoryCalls, lowerTemporaryOwners(fn, receives)...)
		})
		if len(parallel) != 0 {
			parallelStores[fn] = parallel
		}
	}
	tables.recordLookups(pkg, checked)
	effects.indices = planIndices(pkg, lengths)
	checkStaticReceivers(pkg, checked)
	stable := stableAddresses(pkg, checked, functions)
	recursive := recursiveEntries(checked)
	writers, signals := planExits(pkg, handlers, functions, recursive)
	if base.Errors() != before {
		return // lowering requires a complete plan
	}
	for _, fn := range checked {
		if pkg.OwnershipCancel[fn] && signals[fn] != nil {
			reject(fn, "a cancellable helper cannot also propagate a panic")
			return
		}
	}
	inferSliceResults(pkg, checked, signals)
	channelCaps := messageCaps{local: functions, private: maps.Clone(privateCaps), known: make(map[*ir.Name]bool)}
	for _, fn := range checked {
		// Include owners introduced for immediate arguments and discarded results.
		if sliceResultCaps(fn, privateCaps, &resultSlices, parallelStores[fn], &channelCaps) {
			if flow := windows.checkAppendCapacity(fn, privateCaps, converted); flow != nil {
				capacityChecks = append(capacityChecks, flow)
			}
		}
	}

	if base.Errors() != before {
		return
	}
	signals.declare(pkg, checked)
	if len(signals) != 0 {
		handlers.observations.escaping = make(map[*ir.Func][]panicOrigin)
	}
	if base.Errors() != before {
		return
	}

	writers.declare(pkg)
	phases := planCompute(checked, functions, recursive)
	children := planChildren(checked, functions, &tasks)
	protocol := planChannel(checked, &tasks, children)
	// A failed join proof leaves no valid worker or channel plan.
	// Lowering with empty plans would misdiagnose each launch and use.
	if base.Errors() != before {
		return
	}
	cancellation := make(cancellationProof)
	for _, fn := range checked {
		if base.Ctxt.OwnershipAssembly != nil && fn.Body == nil && FrameIntrinsic(fn.Sym().Pkg.Path, fn.Sym().Name) {
			markIntrinsic(pkg, fn)
			continue
		}
		if fn == intrinsic {
			continue
		}
		if base.Ctxt.Pkgpath == "math" && FloatOperation(fn.Sym().Name) {
			installFloatOperation(fn)
			continue
		}
		if installScalarBits(fn) {
			continue
		}
		if base.Ctxt.Pkgpath == "testing/internal/testdeps" && !fn.IsPackageInit() {
			installTestOperation(fn)
			continue
		}
		if op := IOOperation(base.Ctxt.Pkgpath, fn.Sym().Name); op != "" {
			installIOOperation(fn, op)
			continue
		}
		if signedClock(fn) || base.Ctxt.Pkgpath == "time" && !fn.IsPackageInit() && (len(fn.Body) == 0 || TimeOperation(fn.Sym().Name) || timerMethod(fn)) {
			installTimer(fn)
			continue
		}
		if base.Flag.Std && base.Ctxt.Pkgpath == "syscall" && fn.Sym().Name == "Exit" {
			continue // declaration and scalar ABI verified by planFileOperations
		}
		if target := files[fn]; target != "" {
			installFileOperation(fn, target, &effects, errnoTable)
			continue
		}
		if base.Ctxt.Pkgpath == "sync/atomic" && len(fn.Body) == 0 && !fn.IsPackageInit() {
			if fn.Sym().Name == "lock" || fn.Sym().Name == "unlock" {
				installMutexOperation(fn, &effects)
			} else if base.Flag.Std && fn.Pragma == 0 && valueMethod(fn) != "" {
				markIntrinsic(pkg, fn)
			} else {
				checkAtomic(pkg, fn)
			}
			continue
		}
		if base.Flag.Std && base.Ctxt.Pkgpath == "sync" && fn.Sym().Name == "OnceFunc" {
			if !onceFactory(fn) || fn.Pragma != 0 || fn.Body != nil {
				reject(fn, "invalid OnceFunc declaration")
			}
			markIntrinsic(pkg, fn)
			continue
		}
		if base.Flag.Std && base.Ctxt.Pkgpath == "sync" && fn.Pragma == 0 && (mapMethod(fn) != "" || poolMethod(fn) != "") {
			markIntrinsic(pkg, fn)
			continue
		}
		if base.Ctxt.Pkgpath == "sync" && syncOperation(fn) != "" {
			checkSyncOperation(pkg, fn)
			continue
		}
		if base.Ctxt.Pkgpath == "sync" && len(fn.Body) == 0 && !fn.IsPackageInit() {
			installMutexOperation(fn, &effects)
			continue
		}
		if fn.IsPackageInit() && len(fn.Body) == 0 {
			continue
		}
		// The parser adds nocheckptr to go:nosplit. Checked functions
		// already require nosplit. Keep pointer checks enabled.
		if base.Flag.Std && fn.Pragma&ir.Nosplit != 0 {
			fn.Pragma &^= ir.NoCheckPtr
		}
		if fn.RangeParent != nil || fn.Type().Recv() != nil && (!supportedMethod(fn) || markerSignature(fn.Type()) && !literalMethod(fn) ||
			recordTextSignature(fn.Type()) && !literalReturns(fn)) ||
			fn.Sym().Linkname != "" ||
			fn.Pragma&^(ir.Noinline|ir.Nosplit) != 0 {
			reject(fn, "unsupported function declaration or initializer")
			continue
		}
		if call := instanceWrapper(fn); call != nil && functions[directTarget(call)] {
			call.NoInline = true
			fn.Pragma |= ir.Nosplit
			continue
		}
		if fn.Type().NumResults() > 1 && (fn.OClosure != nil || !copyResults(fn.Type()) && !pkg.OwnershipSummaries[fn].View.Dynamic && !returnsOwnedSlice(fn)) {
			reject(fn, "multiple results require a named function returning scalars, static strings or small pointer-free aggregates")
			continue
		}
		summary := pkg.OwnershipSummaries[fn]
		switch summary.Result {
		case freshResult:
			if cloneResult(fn) {
				fn.Pragma |= ir.Nosplit
				continue
			}
		case fixedSliceResult, viewResult:
			if !summary.View.Dynamic {
				fn.Pragma |= ir.Nosplit
				continue // the entire body is a verified allocation or projection
			}
		}
		c := checker{fn: fn, tables: tables, tableLengths: lengths, signals: signals, handlers: handlers, functions: functions, effects: &effects, ownerState: ownerState{live: make(map[*ir.Name]int)}, growing: growingSlices(fn)}
		c.orders = orders[fn]
		c.cancellation = cancellation
		c.cancelSlots = results.slots
		c.readGuards = counts.guards
		c.packetSlices = packets
		c.receives = receives
		c.deadlines = deadlines
		c.promoted = promoted
		c.privateCaps = privateCaps
		c.lengthWindows = windows
		c.contractCalls = contracts
		c.frame = frameBindings(fn, stable, resultSlices)
		if c.frame != nil && returnsBorrowedViews(fn) {
			ir.WithFunc(fn, func() {
				bindReturnViews(fn)
				bindViewWindows(fn)
			})
		}
		c.searchIndices(searches)
		c.indexFacts(fn)
		c.late = late
		c.protocol = protocol
		c.ownerSlots = ownerSlots[fn]
		c.resultSlices = resultSlices
		c.moveLengths = c.inferMoveLengths()
		for _, x := range fn.Dcl {
			if x.Class == ir.PAUTO && x.Curfn == fn && bufferRecord(x.Type()) {
				c.buffers.bind(x, c.frame)
			}
		}
		var pending []*ir.AssignStmt
		if c.frame != nil {
			recordFrame(fn)
			// Complete the frame's set of owners before inferring loans.
			pending = checkFrameUses(fn, c.frame, c.buffers.inputs)
		}
		before := base.Errors()
		c.joined = inferJoinedLoans(fn, packets, c.ownerSlots, c.frame)
		for _, as := range pending {
			dst, _ := as.X.(*ir.Name)
			if plan := c.joined[dst]; plan == nil || plan.sources[as].root != copySource(as.Y) {
				reject(as.Y, "a view of an owned allocation must be borrowed immediately")
			}
		}
		if c.ownerSlots != nil {
			c.ownerSlots.checkLookups(c.joined)
		}
		c.localBorrows = localBorrows(fn, c.joined)
		c.reborrows = c.inferReborrows()
		if c.frame != nil {
			// Keep only borrows whose storage the frame audit
			// can reconstruct independently after escape analysis.
			for v, l := range c.reborrows {
				frameLoan := view(l.root.Type()) && c.frame[l.root] != nil
				localView := view(v.Type()) && (l.root.Type().IsArray() || borrowedStorage(l.root, false) || stackSliceDef(l.root) != nil)
				_, grows := c.growing[l.root]
				growingView := grows && view(v.Type()) && c.promoted[l.root] == localSlice && zeroSliceLocal(l.root)
				if !frameLoan && !localView && !growingView {
					delete(c.reborrows, v)
				}
			}
		}
		c.recordStackViews()
		if base.Errors() != before {
			continue
		}
		c.planPointerStorage(stable)
		c.nullable = nullableSlots(fn, c.pending)
		if (c.localBorrows != nil || len(c.reborrows) != 0 || len(c.joined) != 0) && c.borrowRoots == nil {
			c.borrowRoots = make(map[*ir.Name]*ir.Name)
		}
		c.stored = planClosures(fn)
		for _, plan := range c.stored {
			for _, cap := range plan.Captures {
				if pointer(cap.Type) && cap.Outer.Class == ir.PAUTO {
					if c.captureDrops == nil {
						c.captureDrops = make(map[*ir.Name]*ir.Name)
					}
					c.captureDrops[cap.Outer] = nil
				}
			}
		}
		c.optionalInputs = c.loopInputs()
		c.checkStringLists()
		c.recordLoans()
		c.strings = c.localStrings()
		c.backingRoots = backingRoots(fn, c.stringRoots, c.listRoots)
		c.checkRecordReceiver()
		c.workers.phases = phases
		c.workers.children = children
		c.initHandoff(&tasks)
		if ch := tasks.completion[fn]; ch != nil {
			if !c.shared[ch] {
				reject(fn, "missing WaitGroup completion channel")
			}
			root := tasks.joinRoot[fn]
			if root == nil || root == fn {
				c.completion = ch
				c.joinChildren = root != nil
			}
		}
		if base.Errors() != before {
			continue
		}
		for i, f := range fn.Type().ParamsResults() {
			if smallAggregate(f.Type) || stringList(f.Type) && returnsList(fn) || i < fn.Type().NumParams() && (stringList(f.Type) || EmptyStruct(f.Type)) {
				continue
			}
			if x, ok := f.Nname.(*ir.Name); ok && c.shared[x] {
				continue
			}
			if x, ok := f.Nname.(*ir.Name); ok && tables[x] != nil {
				continue
			}
			if i < fn.Type().NumParams() && borrowedRecord(f.Type) {
				// recordLoans has checked this exclusive parameter.
				continue
			}
			if i < fn.Type().NumParams() && BorrowableMapType(f.Type) && localMapType(f.Type) {
				c.mapParameter(f)
				continue
			}
			if i >= fn.Type().NumParams() && summary.Result == rowResult {
				continue
			}
			if !copyValue(f.Type) && !pointer(f.Type) && !view(f.Type) {
				reject(fn, "unsupported parameter or result type")
			}
		}
		for _, f := range fn.Type().Results() {
			if view(f.Type) && !summary.View.Dynamic && !returnsOwnedSlice(fn) {
				reject(fn, "cannot return a slice borrow")
			}
		}
		for _, n := range fn.Dcl {
			if n.Class == ir.PPARAM && (pointer(n.Type()) || view(n.Type()) || stringList(n.Type())) {
				c.live[n] = -1 // borrowed from caller
				if k := handlers.lengths[n]; k > 0 {
					c.requireLength(n, k)
				}
			}
		}
		for _, captured := range fn.ClosureVars {
			switch {
			case pointer(captured.Type()) || view(captured.Type()):
				c.live[captured] = -1
			case captured.Type().IsChan():
				// ClosureVars is available before walk constructs fn.Closures.
				reject(captured, "private channel cannot be captured")
			case !ValueCapture(captured.Type()):
				reject(captured, "unsupported closure capture")
			}
		}
		ir.WithFunc(fn, func() {
			var plan *releasePlan
			if c.frame == nil {
				plan = planRelease(fn)
			}
			var guards ir.Nodes
			if guard := c.intervalGuard(summary.View); guard != nil {
				guards.Append(guard)
			}
			c.intervals = proveIntervals(fn, summary.View)
			if guard := c.prefixGuard(); guard != nil {
				guards.Append(guard)
			}
			if r := pkg.OwnershipSummaries[fn].IntRange; r != nil {
				guards.Append(rangeGuard(fn, r))
			}
			c.localLife = c.planLocalLifetimes()
			if c.canSuspend() {
				c.charged = quantumLoops(fn)
			}
			var inputs boundInputs
			c.boundInputs = &inputs
			c.initialCounts = decoderCounts(fn, c.allocationCounts(converted))
			c.timers.signals = contextWaits[fn]
			c.timers.plan(fn)
			fn.Body = c.block(fn.Body)
			if base.Errors() == 0 {
				c.timers.finish(fn)
			}
			c.boundInputs = nil
			if base.Errors() == 0 && !inputs.verify(fn) {
				reject(fn, "integer binding changed while lowering a bounds proof")
			}
			if c.quantum != nil {
				guards.Append(typecheck.Stmt(ir.NewAssignStmt(fn.Pos(), c.quantum, ir.NewInt(fn.Pos(), parallelWork))))
			}
			if base.Errors() == 0 && !c.moveLengths.verify(pkg, fn) {
				reject(fn, "cannot verify slice lengths after ownership transfer")
			}
			verifyAppendReturns(pkg, fn)
			if len(guards) != 0 {
				fn.Body = append(guards, fn.Body...)
			}
			if signals[fn] != nil && !signals.owner(fn) && !signals.value(fn) && !c.dead {
				fn.Body.Append(typecheck.Stmt(ir.NewReturnStmt(fn.Endlineno, ir.Nodes{ir.NewBool(fn.Endlineno, false)})))
			}
			factoryCalls = append(factoryCalls, c.factoryCalls...)
			if trap := traps[fn]; trap != nil {
				// The final (unreachable) return provides the declared result.
				// Every invalid tag terminates first, including zero.
				fn.Body = slices.Insert(fn.Body, len(fn.Body)-1, trap)
			}
			fn.Body = append(c.deferInit, fn.Body...)
			if len(c.captureDrops) != 0 {
				if pkg.OwnershipBorrowDrops == nil {
					pkg.OwnershipBorrowDrops = make(map[*ir.Func]map[*ir.Name]*ir.Name)
				}
				pkg.OwnershipBorrowDrops[fn] = c.captureDrops
				if base.Errors() == 0 {
					checkCaptureBindings(fn, c.captureDrops)
				}
			}
			if base.Errors() == 0 {
				if len(tasks.stores) != 0 && fn.Sym().Name == "main" {
					tasks.guard(fn)
				}
				c.finishWorkers()
				c.finishChannels()
			}
			if base.Errors() == 0 && !c.buffers.check(fn, true) {
				reject(fn, "cannot verify the backing array borrow after lowering")
			}
			if base.Errors() == 0 && (len(c.heldEntries) != 0 || len(c.entryLoans) != 0 && !verifyEntries(fn, c.entryLoans)) {
				reject(fn, "cannot verify map entry lifetime")
			}
			if len(c.listStorage) != 0 && base.Errors() == 0 {
				if pkg.OwnershipLists == nil {
					pkg.OwnershipLists = make(map[*ir.Func]map[*ir.Name]*ir.AssignStmt)
				}
				pkg.OwnershipLists[fn] = c.listStorage
				fn.Pragma |= ir.Noinline
			}
			if len(c.intervals) != 0 && base.Errors() == 0 {
				if !c.intervals.verify(fn, summary.View) {
					reject(fn, "slice interval changed after ownership checking")
				}
				if pkg.OwnershipIntervals == nil {
					pkg.OwnershipIntervals = make(map[*ir.Func]map[*ir.SliceExpr]ir.OwnershipInterval)
				}
				pkg.OwnershipIntervals[fn] = c.intervals
			}
			if len(c.divisors) != 0 && base.Errors() == 0 {
				c.divisors.verifyDivisors(fn)
			}
			if len(c.advances) != 0 && base.Errors() == 0 {
				if c.verifyAdvances() {
					c.recordCursors(pkg)
				} else {
					reject(fn, "cannot prove remaining length for slice advance")
				}
			}
			if len(c.growing) != 0 && base.Errors() == 0 {
				if c.frame == nil && (len(c.reborrows) != 0 || len(c.earlyDrops) != 0) {
					c.verifyGrowingViews()
				}
				if len(c.retainedSlices) != 0 && !verifySliceSaves(pkg, fn) {
					reject(fn, "cannot verify retained slice storage")
				}
				if problem := verifyHeaderSlices(fn, c.growing, c.takes, c.earlyDrops); problem != "" {
					reject(fn, "slice lifetime verification failed: "+problem)
				}
			}
			if len(c.countSizes) != 0 && base.Errors() == 0 {
				c.verifyCountSizes()
			}
			if len(c.savedLengths) != 0 && base.Errors() == 0 {
				c.verifySavedLengths()
			}
			if len(c.joined) != 0 {
				if joinedLoans == nil {
					joinedLoans = make(map[*ir.Func]map[*ir.Name]*joinedLoan)
				}
				joinedLoans[fn] = c.joined
				if c.frame != nil {
					recordSelections(pkg, fn, c.joined)
				}
			}
			if len(c.reservations) != 0 && base.Errors() == 0 {
				if problem := c.reservations.verify(fn.Body); problem != "" {
					reject(fn, "conditional owner verification failed: "+problem)
				}
			}
			if len(c.strings) != 0 && base.Errors() == 0 {
				if problem := verifySnapshots(fn, c.strings, c.earlyDrops, ownedText(fn)); problem != "" {
					reject(fn, "string lifetime verification failed: "+problem)
				}
			}
			if len(c.earlyDrops) != 0 && (pkg.OwnershipFrameCalls[fn] != nil || len(c.listStorage) != 0) && base.Errors() == 0 {
				if pkg.OwnershipEarlyDrops == nil {
					pkg.OwnershipEarlyDrops = make(map[*ir.Func]map[ir.Node]*ir.Name)
				}
				pkg.OwnershipEarlyDrops[fn] = c.earlyDrops
			}
			verifyExtensionGuards(fn, c.extensions)
			if len(c.localLife.drops) != 0 && base.Errors() == 0 {
				if problem := c.localLife.verify(fn.Body); problem != "" {
					reject(fn, "local lifetime verification failed: "+problem)
				} else if len(c.localLife.branches) != 0 {
					drops = append(drops, branchLifetimes{fn, c.localLife})
				}
			}
			if plan != nil && base.Errors() == 0 {
				a := releaseAudit{
					releasePlan: plan, lowered: true, early: c.localLife.drops,
					cancellation: cancellation, cancellable: pkg.OwnershipCancel[fn], signals: signals,
				}
				a.body(fn.Body)
				if a.problem != "" {
					base.FatalfAt(a.at.Pos(), "ownership release verification for %v: %s", plan.owner, a.problem)
				}
				if base.Flag.LowerM > 1 {
					base.WarnfAt(plan.def.Pos(), "ownership: verified release of %v in %v on %d exits", plan.owner, fn, a.exits)
				}
			}
		})
		if c.localBorrows != nil {
			if pkg.OwnershipLocalBorrows == nil {
				pkg.OwnershipLocalBorrows = make(map[*ir.Func]map[*ir.Name]ir.OwnershipLocalBorrow)
			}
			pkg.OwnershipLocalBorrows[fn] = c.localBorrows
		}
		if recursive[fn].param != nil && base.Errors() == 0 {
			guardRecursion(fn)
			if n := recursive[fn].frames; n != 0 {
				if pkg.OwnershipDepth == nil {
					pkg.OwnershipDepth = make(map[*ir.Func]uint64)
				}
				pkg.OwnershipDepth[fn] = n
			}
		}
		fn.Pragma |= ir.Nosplit
	}
	if base.Errors() == 0 {
		for as := range packets {
			reject(as, "missing record backing array after channel lowering")
		}
	}
	// An ordinary compiler can inline even with -N. An importing caller
	// could then select a different buffer policy from the callee, or
	// another package could inline this package's unoptimized append.
	if base.Flag.N != 0 && base.Flag.LowerL != 0 &&
		(len(pkg.Imports) != 0 || types.LocalPkg.Name != "main" && len(pkg.OwnershipAppends) != 0) {
		base.Errorf("ownership: use -N -l together to preserve slice capacities across package boundaries")
	}
	if base.Errors() == 0 {
		if (len(cancellation) != 0 || len(pkg.OwnershipCancel) != 0) && !cancellation.verify(pkg.Funcs, pkg.OwnershipCancel) {
			base.Errorf("ownership: incomplete scheduler cancellation path")
			return
		}
		if !results.verify(cancellation) {
			base.Errorf("ownership: invalid scheduler result storage")
			return
		}
		handlers.observations.summarize(pkg, signals)
		signals.verify(pkg.Funcs, handlers)
		if intrinsic != nil {
			verifyIntrinsicCalls(pkg, intrinsic)
		}
		contracts.verify(pkg)
		effects.verifyLookups(pkg)
		effects.indices.verify(pkg, lengths)
		if checkLocks {
			tasks.auditMutexes(pkg)
		}
		if checkAtomics {
			auditAtomics(pkg)
		}
	}
	writes := effects.check()
	if base.Errors() == 0 && len(joinedLoans) > 0 {
		reads := effects.sharedArguments(writes)
		for _, fn := range checked {
			if plans := joinedLoans[fn]; plans != nil && !verifyJoinedLoans(fn, plans, reads) {
				reject(fn, "cannot verify the lifetime of a joined borrow")
			}
		}
	}
	if base.Errors() == 0 {
		windows.recordViews(pkg, checked)
		for _, flow := range capacityChecks {
			flow.resolve()
		}
	}
	if base.Errors() == 0 && base.Flag.LowerL != 0 && len(pkg.OwnershipAppends) != 0 {
		for _, fn := range pkg.Funcs {
			windows.checkAppendCapacity(fn, nil, nil)
		}
	}
	base.Ctxt.Ownership = base.Errors() == 0
	if base.Ctxt.Ownership {
		recordSummaries(pkg, checked, writes, windows)
		phases.work.publish(pkg)
		recordKeyEffects(pkg, checked, effects.keyStores)
		for _, fn := range checked {
			checkLocalKeys(fn, pkg.OwnershipMaps[fn], effects.keyMoves)
			for _, v := range pkg.OwnershipByteViews[fn] {
				if !validByteView(fn, v, pkg.OwnershipSummaries[v.Target]) {
					if stringBytes(v.Conv) {
						reject(v.Conv, "byte slice parameter may mutate or retain the string bytes or observe capacity")
					} else {
						reject(v.Conv, "string parameter may retain borrowed bytes")
					}
				}
			}
		}
		// Recheck provisional local facts after every body has been
		// checked. A borrowed result cannot replace its own backing owner.
		for _, call := range factoryCalls {
			if !freshPointerCall(call, false) {
				reject(call, "unverified pointer factory result")
			}
		}
	}
	if base.Errors() == 0 && len(effects.words) != 0 {
		for _, fn := range pkg.Funcs {
			ir.WithFunc(fn, func() { effects.expandGenericReads(fn) })
		}
	}
	if base.Errors() == 0 && base.Flag.N == 0 && base.Flag.LowerL != 0 {
		contracts.expandWords(pkg)
	}
	if base.Errors() == 0 {
		signals.bindPrivateShapes(pkg, handlers)
	}
	return drops
}

type checker struct {
	initialCounts initialCounts
	boundedText   map[*ir.CallExpr]ir.Node
	ownerState
	orders       callOrders
	takes        pointerTakes
	packetSlices map[*ir.AssignStmt]packetView
	receives     sliceReceives
	timers       localTimers
	deadlines    selectDeadlines
	promoted     promotedSlices
	tables       frozenTables
	tableLengths tableLengths
	strings      snapshotDefs // snapshots and borrowed string results
	extensions   map[*ir.AssignStmt]*ir.IfStmt
	savedLengths map[*ir.AssignStmt]bool
	countSizes   []*ir.AssignStmt
	localLife    localLifetimes

	earlyDrops   map[ir.Node]*ir.Name // last uses beneath newer acquisitions
	tableLoans   tableLoans
	listRoots    map[*ir.Name]*ir.Name // backing array of each immutable list view
	listStorage  map[*ir.Name]*ir.AssignStmt
	backingRoots map[*ir.Name][]*ir.Name
	buffers      bufferLoans
	textInputs   map[*ir.StructKeyExpr]bool // fields borrowing a caller-owned string
	stringRoots  map[*ir.Name]*ir.Name      // storage backing each immutable view
	ownerSlots   *ownerSlotPlan
	factoryCalls []*ir.CallExpr
	localBorrows map[*ir.Name]ir.OwnershipLocalBorrow
	arrayIndices arrayFacts
	reborrows    map[*ir.Name]loan
	conflicts    map[*ir.Name]borrowConflict
	joined       map[*ir.Name]*joinedLoan
	entryLoans   []entryBinding
	heldEntries  map[*ir.IfStmt]*entryLoan
	borrowRoots  map[*ir.Name]*ir.Name // live local borrows in the current lexical scope
	stored       map[*ir.Name]*ir.OwnershipClosure
	captureDrops map[*ir.Name]*ir.Name

	completion      *ir.Name // private WaitGroup channel, signaled last
	joinChildren    bool
	protocol        channelProtocol
	rangeReceive    *ir.AssignStmt // synthetic receive of the innermost pointer drain
	receiveGuards   map[*ir.IfStmt]receiveGuard
	workers         workerPlan
	shared          map[ir.Node]bool // initialized channel locals or worker formals
	channels        map[*ir.Name]*localChannel
	channelQueries  map[ir.Node]int64
	deferSlots      ir.NameSet // addressable locals declared outside loops
	deferFrameBytes int64      // fixed loop-defer storage reserved in this function
	defers          []deferredCall
	handlers        recoverySites
	cancellation    cancellationProof
	charged         map[ir.Node]bool
	quantum         *ir.Name // finite loop budget shared by this frame
	cancelSlots     map[*ir.CallExpr]ir.Nodes
	signals         unwindPlan
	canRecover      bool
	guardedLogic    *ir.LogicalExpr
	termGuards      []termGuard
	deferInit       ir.Nodes                    // initialize registration flags before any branches
	late            map[*ir.CallExpr]int        // leading arguments read at exit
	sliceArgs       map[int]*ir.Name            // owner by argument position in the current defer
	loopViews       map[*ir.Name]*ir.Name       // one reusable release slot per backing owner
	savedViews      map[*ir.AssignStmt]*ir.Name // backing owner for a header live across growth
	lengthWindows   lengthWindows
	resultSlices    ir.NameSet                 // arrays that leave their allocation frame
	privateCaps     map[*ir.Name]bool          // capacity changed by source lowering
	retainedSlices  map[*ir.Name]bool          // backing storage saved for a view or deferred argument
	deferredSlots   map[*ir.Name]retainedOwner // replaceable slots and their latest deferred readers
	deferMarks      ir.Nodes                   // activate borrowed inputs after evaluating this defer's arguments
	deferredDrops   []*ir.Name                 // function cleanup slots discovered in the current statement
	effects         *effects
	contractCalls   contractCalls
	fn              *ir.Func
	functions       map[*ir.Func]bool
	depth           int
	controlDepth    int // start of the current straight-line region
	loops           []loopScope
	switchScope     *switchScope
	guarded         map[*ir.Name]bool // cleanup slots that may be empty
	optionalInputs  map[ir.Node][]*ir.Name
	reservations    reservations
	slotDepth       map[*ir.Name]int // declaration depth of reusable cleanup slots
	nullable        ir.NameSet
	checkedDeref    map[*ir.StarExpr]*ir.Name
	pending         map[*ir.Name]bool  // deferred initialization candidates
	frame           frameDefs          // source definitions with independent, static drops
	fixed           map[*ir.Name]int64 // immutable slice headers with a certified allocation size
	readGuards      map[*ir.BinaryExpr]*ir.Name
	moveLengths     moveLengths
	extents         map[*ir.Name]extent
	extentStack     []savedExtent // bounds valid only in the current block or expression
	resliced        map[*ir.Name]bool
	cursors         map[*ir.Name]bool // mutable strings, true for checked suffix advances
	advances        map[*ir.AssignStmt]int64
	intervals       intervalWindows
	indices         []indexFact
	limits          []sliceLimit
	intLimits       []intLimit
	divisors        presenceReads
	boundInputs     *boundInputs
	windows         []windowBound
	lengthOrder     []lengthPair          // stable rate*len(short)+extra <= len(long) in the current scope
	rangeBounds     map[*ir.Name]ir.Node  // fresh range index to its header or stable trip count
	growing         map[*ir.Name]*ir.Name // slice owners and their allocation records
	escaping        map[ir.Node]bool
	bindings        []*ir.Name // declarations to retire when leaving a block
	heap            []*ir.Name // owners to release in reverse acquisition order
}

type loopScope struct {
	label             *types.Sym
	next, exit        ownerState // continue and break targets
	depth, firstOwner int
	rangeRoot         *ir.Name // backing array borrowed for the entire iteration
	defers            *rangeDefers
}

// Follow returns, sends, keys that need a stable address and the original
// occupants of replaceable slots to their allocations. Each generation of
// a slot uses the same cleanup convention. Check transfers separately.
func (c *checker) planPointerStorage(stable ir.NameSet) {
	fn := c.fn
	c.escaping = make(map[ir.Node]bool)
	visited := make(map[*ir.Name]bool)
	mark := func(v ir.Node) {
		for {
			if arg := relaySource(v); arg != nil {
				v = arg
				continue
			}
			p, ok := v.(*ir.Name)
			if !ok {
				break
			}
			if visited[p] {
				return
			}
			visited[p] = true
			as, ok := p.Defn.(*ir.AssignStmt)
			if !ok || as.Y == nil {
				return
			}
			v = as.Y
		}
		if v.Op() == ir.ONEW {
			c.escaping[v] = true
		}
	}
	reserve := func(p *ir.Name) {
		if c.deferredSlots == nil {
			c.deferredSlots = make(map[*ir.Name]retainedOwner)
		}
		c.deferredSlots[p] = retainedOwner{}
	}
	store := func(at, x ir.Node) {
		mark(x)
		if p, ok := x.(*ir.Name); ok {
			if p.Defn != at {
				reserve(p)
			}
			if _, declared := c.pending[p]; declared {
				c.pending[p] = true
			}
		}
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.ReturnStmt:
			if len(n.Results) != 1 || !n.Results[0].Type().IsPtr() {
				return
			}
			mark(n.Results[0])
		case *ir.SendStmt:
			if p := sentOwner(fn, n); p != nil {
				mark(p)
			}
		case *ir.GoDeferStmt:
			if n.Op() == ir.ODEFER && c.frame != nil {
				if call, ok := n.Call.(*ir.CallExpr); ok {
					for _, arg := range call.Args {
						if p, ok := arg.(*ir.Name); ok && view(p.Type()) && c.frame[p] != nil {
							// Use the same record for fixed, sized and cloned
							// allocations, including those that never grow.
							if c.growing == nil {
								c.growing = make(map[*ir.Name]*ir.Name)
							}
							c.growing[p] = nil
						}
					}
				}
			}
		case *ir.AssignStmt:
			if p, ok := n.X.(*ir.Name); ok && p.Defn == n && stable.Has(p) {
				mark(p)
			}
			// A slice backed by a private worker allocation has
			// the same release obligation even if it is never sent.
			if v := c.packetSlices[n]; v.owner != nil && v.input == nil && v.layout.factory == nil {
				mark(v.owner)
			}
			// A synthetic retirement ends this slot's lifetime. It
			// never stores another owner, so it cannot by itself
			// require a common heap representation across stores.
			if c.ownerSlots != nil {
				if p := c.ownerSlots.drops[n]; p != nil {
					// A pending argument can outlive the leaf or map
					// entry without changing its storage class.
					if pointer(p.Type()) {
						reserve(p)
					}
					return
				}
			}
			// A selected loan cannot turn its source into a heap owner.
			if p, ok := n.X.(*ir.Name); ok && c.joined[p] != nil {
				return
			}
			if n.Y == nil && len(n.Init()) == 1 {
				if p, ok := n.X.(*ir.Name); ok && p.Type() != nil && pointer(p.Type()) {
					if c.pending == nil {
						c.pending = make(map[*ir.Name]bool)
					}
					c.pending[p] = false
				}
			}
			if idx, ok := n.X.(*ir.IndexExpr); ok && pointer(idx.Type()) &&
				(idx.Op() == ir.OINDEXMAP || idx.Op() == ir.OINDEX && pointerSlice(idx.X.Type()) && !reusePointerElement(idx)) {
				mark(n.Y)
			}
			if call, ok := n.Y.(*ir.CallExpr); ok && call.Op() == ir.OAPPEND && len(call.Args) > 1 && !call.IsDDD && pointerSlice(call.Type()) {
				for _, arg := range call.Args[1:] {
					mark(arg)
				}
			}
			if p := replacementSlot(n); p != nil {
				store(n, p)
				mark(n.Y)
			}
		case *ir.AssignListStmt:
			if pointerAssignment(n) {
				for i, dst := range n.Lhs {
					if !pointer(dst.Type()) {
						continue
					}
					store(n, dst)
					mark(n.Rhs[i])
				}
			}
		}
	})
}

func heapNew(v ir.Node) ir.Node {
	t := v.Type().Elem()
	return typecheck.Call(v.Pos(), typecheck.LookupRuntime("ownershipAlloc", t), []ir.Node{ir.NewUintptr(v.Pos(), t.Size())}, false)
}

func (c *checker) bind(n *ir.AssignStmt, allowOwner bool) ir.Node {
	p, ok := n.X.(*ir.Name)
	if ok && allowOwner && c.bindRow(p, n) {
		return n
	}
	if l, ok := c.reborrows[p]; ok && p.Defn == n && allowOwner {
		if pointerSlice(l.root.Type()) && c.rangeBorrows(l.root) {
			reject(n, "indexed borrow overlaps a live range value")
			return n
		}
		if c.borrowAt(n.Y, n) != l {
			reject(n, "cannot establish the source of this pointer borrow")
			return n
		}
		c.borrowRoots[p] = l.root
		c.bindings = append(c.bindings, p)
		return n
	}
	if b, found := c.localBorrows[p]; found && b.Def == n {
		if !allowOwner {
			reject(n, "local pointer borrow requires a lexical binding")
			return n
		}
		if !c.validLocalBinding(n.Y, b) {
			reject(n, "local pointer borrow requires a stable field or array element")
			return n
		}
		c.borrowRoots[p] = b.Root
		c.bindings = append(c.bindings, p)
		return n
	}
	source := n.Y
	if arg := relaySource(n.Y); arg != nil {
		if root, ok := arg.(*ir.Name); ok && c.frame[root] != nil && movedPointer(n) != root {
			reject(n, "cannot transfer or reassign an owner in a fixed allocation frame")
			return n
		}
		if !ok || len(n.Y.Init()) != 0 {
			reject(n, "pointer relay requires a named owner destination")
			return n
		}
		c.call(n.Y.(*ir.CallExpr), false)
		source = arg
		if arg == p && p.Class == ir.PAUTO && p.Curfn == c.fn && c.live[p] > 0 {
			return n // the call executes, but the owner and its drop do not move
		}
	}
	if !allowOwner || !ok || p.Class != ir.PAUTO || p.Defn != n || n.Y == nil || !pointer(p.Type()) {
		reject(n, "pointer binding requires a fresh owner")
		return n
	}
	if prev, ok := source.(*ir.Name); ok {
		if c.frame[prev] != nil && (c.frame[p] != n || c.live[prev] != c.depth || p.Addrtaken()) {
			reject(n, "cannot transfer or reassign an owner in a fixed allocation frame")
			return n
		}
		depth, i, ok := c.move(n, prev)
		if !ok {
			return n
		}
		c.declare(p)
		if i < 0 {
			return n // stack storage needs no cleanup
		}
		if depth == c.depth && c.slotDepth[prev] == 0 {
			c.heap[i] = p
			if slot := c.captureDrops[prev]; slot != nil {
				clear := ir.NewAssignStmt(n.Pos(), slot, ir.NewNilExpr(n.Pos(), prev.Type()))
				return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), ir.Nodes{n, clear}))
			}
			return n
		}
		// Keep the old slot for paths that bypass this move and
		// for any later replacement, even within the same scope.
		// Its pointer doubles as the drop flag. The new owner is released
		// at the end of its scope unless it too is moved or returned.
		c.guardDrop(prev)
		c.heap = append(c.heap, p)
		clear := ir.NewAssignStmt(n.Pos(), c.dropSlot(prev), ir.NewNilExpr(n.Pos(), prev.Type()))
		return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), ir.Nodes{n, clear}))
	}
	if !c.acquire(n.Y, c.escaping[n.Y]) {
		if conflict := c.conflicts[p]; conflict.at != nil {
			reject(conflict.at, "access to "+conflict.root.Sym().Name+" conflicts with live borrow "+p.Sym().Name+" declared at "+base.FmtPos(n.Pos()))
			c.conflicts[p] = borrowConflict{}
			return n
		}
		reject(n, "pointer binding requires a fresh owner")
		return n
	}
	if c.escaping[n.Y] {
		n.Y = heapNew(n.Y)
	}
	var result ir.Node = n
	if n.Y.Op() == ir.OCALLFUNC {
		if c.signals.owner(directTarget(n.Y)) {
			result = c.guardAcquisition(n, nil)
		}
		if c.frame != nil {
			call := n.Y.(*ir.CallExpr)
			if c.frame[p] != n || p.Addrtaken() || !framePointer(call, true) {
				reject(n, "pointer ownership in a fixed allocation frame requires a stable allocation or a fresh factory with scalar arguments")
				return n
			}
			recordFrameCall(c.fn, p, call, nil)
		}
		c.heap = append(c.heap, p)
	}
	c.declare(p)
	return result
}

// move removes a name from the set of usable owners. Its destination
// determines what happens to the corresponding lexical drop slot.
func (c *checker) move(at ir.Node, p *ir.Name) (depth, slot int, ok bool) {
	if c.pinned[p] || c.observed[p] {
		reject(at, "cannot move an owner borrowed by defer")
		return 0, -1, false
	}
	depth = c.live[p]
	if depth <= 0 {
		reject(at, "cannot move a borrow or a moved owner")
		return 0, -1, false
	}
	slot = slices.Index(c.heap, p)
	if len(c.loops) != 0 && depth <= c.loops[len(c.loops)-1].depth && !c.carry(p, depth, slot) {
		reject(at, "cannot move an enclosing owner across a loop backedge")
		return 0, -1, false
	}
	// Keep the declaration depth for a later store. Only a live
	// cleanup obligation with an empty-slot guard allows reuse.
	if slot >= 0 && c.independentSlot(p) {
		_, deferred := c.deferredSlots[p]
		// A transferred slice leaves its allocation record empty.
		// Cleanup already tests the record independently of the
		// stale header, including on cancellation and early return.
		if deferred && c.frame == nil || c.frame[p] != nil && c.growing[p] != nil && c.resultSlices.Has(p) {
			c.trackSlot(p, depth)
		}
	}
	if c.effects != nil && len(typecheck.Target.OwnershipMaps[c.fn]) != 0 && p.Type().IsPtr() {
		c.effects.keyMoves.Add(p)
	}
	delete(c.live, p)
	return depth, slot, true
}

func (c *checker) guardDrop(p *ir.Name) {
	if c.guarded == nil {
		c.guarded = make(map[*ir.Name]bool)
	}
	c.guarded[p] = true
}

func (c *checker) declare(p *ir.Name) {
	c.live[p] = c.depth
	c.bindings = append(c.bindings, p)
}

// A literal new that stays in the function uses Go's normal stack placement.
// Returning or sending that owner requires storage from the ownership allocator.
func (c *checker) acquire(v ir.Node, heap bool) bool {
	if !pointer(v.Type()) || len(v.Init()) != 0 {
		return false
	}
	switch v.Op() {
	case ir.ONEW:
		if heap && !validOwnedBytes(v.Type().Elem().Size()) {
			if v.Type().Elem().Size() == 0 {
				reject(v, "zero-sized heap ownership is unsupported")
			} else {
				reject(v, "allocation exceeds the ownership runtime size limit")
			}
			return false
		}
		return true
	case ir.OCALLFUNC:
		if relaySource(v) != nil || fieldGetter(v) != nil {
			return false // an alias never establishes a fresh allocation
		}
		c.call(v.(*ir.CallExpr), false)
		return true
	}
	return false
}
