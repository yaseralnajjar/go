// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/goobj"
	"cmd/internal/obj"
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
	"crypto/sha256"
	"fmt"
	"internal/abi"
	"internal/abi/ownershipabi"
	"internal/buildcfg"
	"slices"
	"strings"
)

const (
	ownershipHandoffEntry = "_rt0_amd64_linux_ownership_handoff"
	ownershipEntry        = "_rt0_amd64_linux_ownership"
	ownershipStackEntry   = "_rt0_amd64_linux_ownership_stack"
)

func (ctxt *Link) selectOwnershipEntry() {
	main := ctxt.LibraryByPkg["main"]
	for _, lib := range ctxt.Library {
		if !lib.Ownership {
			continue
		}
		if a := lib.OwnershipAssembly; a != nil {
			if err := a.Complete(); err != nil {
				Exitf("%s: %v", lib.Pkg, err)
			}
		}
		if main == nil || !main.Ownership {
			Exitf("ownership: checked package %s requires a checked main", lib.Pkg)
		}
		for _, dep := range lib.Imports {
			// Feature storage belongs to the native runtime. No
			// package initializer or callable API crosses this edge.
			if dep.Pkg == "internal/cpu" && !dep.Ownership && ctxt.loader.Lookup("internal/cpu..inittask", 0) == 0 {
				continue
			}
			if !dep.Ownership {
				Exitf("ownership: %s requires checked import %s", lib.Pkg, dep.Pkg)
			}
		}
	}
	if main == nil || !main.Ownership {
		if *flagEntrySymbol == ownershipEntry || ownershipUserStacks() {
			Exitf("ownership entry requires a checked main")
		}
		return
	}
	if err := objabi.CheckOwnershipTarget(buildcfg.GOOS, buildcfg.GOARCH); err != nil {
		Exitf("ownership: %v", err)
	}
	if ctxt.LinkMode != LinkInternal || ctxt.BuildMode != BuildModeExe ||
		ctxt.linkShared || *flagRace || *flagMsan || *flagAsan || *flagEntrySymbol != "_rt0_amd64_linux" {
		Exitf("ownership requires an uninstrumented, internally linked linux/amd64 executable with the default entry")
	}
	entry := ctxt.ownershipBootstrap(ownershipEntry)
	ctxt.prepareOwnershipInits()
	ctxt.ownershipStringEquality()
	sc := newStackCheck(ctxt, false)
	name := ownershipEntry
	worker := ctxt.loader.Lookup("main.ownership.worker", sym.SymVerABIInternal)
	if worker != 0 && ctxt.loader.SymType(worker).IsText() {
		unit := ctxt.loader.SymUnit(worker)
		if unit == nil || unit.Lib != main || ctxt.loader.IsFromAssembly(worker) {
			Exitf("ownership: invalid worker adapter")
		}
		name = ownershipHandoffEntry
		ctxt.ownershipBootstrap(name)
	} else if sc.check(entry) > sc.nosplitLimit() {
		name = ownershipStackEntry
		ctxt.ownershipBootstrap(name)
	}
	ctxt.ownership = true
	*flagEntrySymbol = name
}

func (ctxt *Link) ownershipBootstrap(name string) loader.Sym {
	ldr := ctxt.loader
	entry := ldr.Lookup(name, sym.SymVerABI0)
	if entry == 0 || !ldr.SymType(entry).IsText() || !ldr.IsFromAssembly(entry) ||
		ldr.SymUnit(entry) == nil || ldr.SymUnit(entry).Lib.Pkg != "runtime" {
		Exitf("ownership: checked executable requires the ownership runtime; use go build -ownership")
	}
	return entry
}

// Generic dictionaries reference type descriptors shared with the runtime.
// Use the nosplit version for both predeclared and user-defined strings.
// Only the zero-capture equality descriptor changes, before dead code and
// stack checks. Direct calls to the ordinary runtime stay unsupported.
func (ctxt *Link) ownershipStringEquality() {
	ldr := ctxt.loader
	desc := ldr.Lookup("runtime.strequal·f", 0)
	if desc == 0 {
		return
	}
	eq := ldr.Lookup("runtime.strequal", sym.SymVerABIInternal)
	checked := ldr.Lookup("runtime.ownershipStringEqual", sym.SymVerABIInternal)
	rs := ldr.Relocs(desc)
	if eq == 0 || checked == 0 || ldr.SymSize(desc) != int64(ctxt.Arch.PtrSize) || rs.Count() != 1 {
		Exitf("ownership: missing string equality descriptor")
	}
	r := rs.At(0)
	if r.Type() != objabi.R_ADDR || int(r.Siz()) != ctxt.Arch.PtrSize || r.Off() != 0 || r.Add() != 0 || r.Sym() != eq {
		Exitf("ownership: invalid string equality descriptor")
	}
	ldr.MakeSymbolUpdater(desc).SetRelocSym(0, checked)
}

// Check the executable code reachable after dead-code elimination. Prefer
// reporting the edge from checked code that introduced a runtime dependency.
func (ctxt *Link) checkOwnershipText() {
	ldr := ctxt.loader
	entry := ldr.Lookup(*flagEntrySymbol, sym.SymVerABI0)
	settls := ldr.Lookup("runtime.settls", sym.SymVerABI0)
	g0 := ldr.Lookup("runtime.g0", 0)
	m0 := ldr.Lookup("runtime.m0", 0)
	large := ownershipUserStacks()
	handoff := *flagEntrySymbol == ownershipHandoffEntry
	lookup := func(name string) loader.Sym { return ldr.Lookup("runtime.ownership"+name, sym.SymVerABIInternal) }
	run, dispatch, park := lookup("RunMain"), lookup("Dispatch"), lookup("Park")
	allocStack, freeStack, protectStack := lookup("StackAlloc"), lookup("StackFree"), lookup("ProtectStack")
	tramp, shared := lookup("MainTrampoline"), lookup("SharedChan")
	claim, alloc := lookup("Claim"), lookup("Alloc")
	poolUpdate := ldr.Lookup("runtime.(*ownershipBitmap).update", sym.SymVerABIInternal)
	poolLoad := ldr.Lookup("runtime.(*ownershipBitmap).load", sym.SymVerABIInternal)
	serial := ldr.Lookup("runtime.ownershipSerial", 0)
	cells, pages := ldr.Lookup("runtime.ownershipCells", 0), ldr.Lookup("runtime.ownershipPages", 0)
	cellBits, pageBits := ldr.Lookup("runtime.ownershipUsed", 0), ldr.Lookup("runtime.ownershipPagesUsed", 0)
	spans := ldr.Lookup("runtime.ownershipSpanUsed", 0)
	claimCell, retireCell, free := lookup("ClaimCell"), lookup("RetireCell"), lookup("Free")
	spread, clone, sliceBytes := lookup("AppendSlice"), lookup("CloneSlice"), lookup("SliceBytes")
	dropPtrs, dropRows, round := lookup("DropPointers"), lookup("DropRows"), lookup("RoundSlice")
	grow, resize, claimSpan := lookup("GrowSlice"), lookup("Resize"), lookup("ClaimSpan")
	takeString, transferStorage := lookup("TakeString"), lookup("TransferStorage")
	bitmapUsers := []loader.Sym{alloc, free, claim, claimCell, retireCell, claimSpan}
	mapEntry := func(s loader.Sym) bool {
		return s != 0 && ldr.SymVersion(s) == sym.SymVerABIInternal && ownershipMapEntry(ldr.SymName(s))
	}
	varlen := ldr.Lookup("runtime.memequal_varlen", sym.SymVerABIInternal)
	returnSlice := lookup("ReturnSlice")
	moveSlice := lookup("MoveSlice")
	checkSlice := lookup("CheckSlice")
	makeSlice, sliceSize, sliceCount := lookup("MakeSlice"), lookup("SliceSize"), lookup("SliceCount")
	nextCap := ldr.Lookup("runtime.nextslicecap", sym.SymVerABIInternal)
	mainG := ldr.Lookup("runtime.ownershipMainG", 0)
	clearStack := lookup("ClearFixedStack")
	popStack := ldr.Lookup("runtime.(*ownershipStackRun).popRetired", sym.SymVerABIInternal)
	takeStack, retireStack, flushStacks := lookup("TakeFixedStack"), lookup("RetireFixedStack"), lookup("FlushStacks")
	idleStacks := ldr.Lookup("runtime.ownershipIdleStacks", 0)
	cycleStacks := lookup("CycleStacks")
	reserveChannels, releaseChannels := lookup("ReserveChannels"), lookup("ReleaseChannels")
	channelAt, findChannel := lookup("ChannelAt"), lookup("FindChannel")
	channelTable := ldr.Lookup("runtime.ownershipChannels", 0)
	stackSizes := ldr.Lookup("runtime.ownershipStackSizes", 0)
	stackCheck, openStack := lookup("StackCheck"), lookup("OpenStack")
	shrink := lookup("ShrinkStack")
	stackTarget, stackGuard := lookup("StackTarget"), lookup("StackGuard")
	stackLimit, reserveStack := lookup("StackLimit"), lookup("ReserveStack")
	stackLimits := ldr.Lookup("runtime.ownershipStackLimits", 0)
	lock, unlock := lookup("MutexLock"), lookup("MutexUnlock")
	read, readDone := lookup("RWMutexRLock"), lookup("RWMutexRUnlock")
	write, writeDone := lookup("RWMutexLock"), lookup("RWMutexUnlock")
	rwWait, rwWake := lookup("RWMutexWait"), lookup("RWMutexWake")
	printLock, printUnlock := lookup("PrintLock"), lookup("PrintUnlock")
	process := ldr.Lookup("runtime.ownershipProcess", 0)
	testArgs, testFail := lookup("TestArgs"), lookup("TestFail")
	// Unlike the hosted testing package, the checked test driver has
	// no PanicOnExit0 hook. Never let early exit report a passing run.
	if testArgs != 0 && ldr.AttrReachable(testArgs) {
		if exit := ldr.Lookup("syscall.Exit", sym.SymVerABIInternal); exit != 0 && ldr.AttrReachable(exit) {
			Exitf("ownership: process exit bypasses the checked test driver")
		}
	}
	output := ldr.Lookup("runtime.ownershipOutput", 0)
	pollBuffer := lookup("PollBuffer")
	initPollWake, waitMixed := lookup("InitPollWake"), lookup("WaitMixed")
	pollWake := ldr.Lookup("runtime.ownershipPollWake", 0)
	pollInterrupt := lookup("SysPollInterrupt")
	pollRestorer := ldr.Lookup("runtime.sigreturn__sigaction", sym.SymVerABI0)
	pollSlot, pollFiles, queuePoll := lookup("PollSlot"), lookup("PollFiles"), lookup("QueuePoll")
	epollWait, selectWait := lookup("EpollWaitFD"), lookup("SelectFD")
	pollWait, pollNotify := lookup("PollWait"), lookup("PollNotify")
	pollSequence := ldr.Lookup("runtime.ownershipPollSequence", 0)
	pollTicket, pollSubmit := lookup("PollTicket"), lookup("PollSubmit")
	pollMasks, selectionAt := lookup("PollMasks"), lookup("SelectionAt")
	scratchAt := lookup("ScratchAt")
	features := ldr.Lookup("runtime.ownershipWorkerFeatures", 0)
	mainMasks := ldr.Lookup("runtime.ownershipMainMasks", 0)
	mainInterest := ldr.Lookup("runtime.ownershipMainInterest", 0)
	fileState := ldr.Lookup("runtime.ownershipFileState", 0)
	waitFile, immediateFile, endFile := lookup("WaitFile"), lookup("ImmediateFile"), lookup("EndFile")
	fileReady, submit := lookup("FileReady"), lookup("Submit")
	startFile, releaseThread := lookup("StartFile"), lookup("ReleaseThread")
	takeThread := lookup("TakeThread")
	finishFile, collectFiles := lookup("FinishFile"), lookup("CollectFiles")
	continueFile, recallFile := lookup("ContinueFile"), lookup("RecallFile")
	borrowFile, reofferFile := lookup("BorrowFile"), lookup("ReofferFile")
	fileDone := ldr.Lookup("runtime.ownershipFileDone", 0)
	startThread, stopThread := lookup("StartThread"), lookup("StopThread")
	yield, quantum := lookup("Yield"), lookup("Quantum")
	delay, deadline, localCause := lookup("Delay"), lookup("Deadline"), lookup("LocalCause")
	sleep, timerSlot := lookup("Sleep"), lookup("TimerSlot")
	waitDeadline := lookup("WaitDeadline")
	timerCell, popTimer := lookup("TimerCell"), lookup("PopTimer")
	setTimer, wakeTimers := lookup("SetTimer"), lookup("WakeTimers")
	pipeReady := ldr.Lookup("runtime.ownershipPipeReady", 0)
	futex := ldr.Lookup("runtime.futex", sym.SymVerABI0)
	pause := ldr.Lookup("runtime.procyieldAsm", sym.SymVerABI0)
	gogo := ldr.Lookup("runtime.gogo", sym.SymVerABI0)
	schedule, shutdown := lookup("Schedule"), lookup("Shutdown")
	startMain, startWorker := lookup("StartMain"), lookup("StartWorker")
	workerTramp, spawn, exchange := lookup("WorkerTrampoline"), lookup("Spawn"), lookup("Exchange")
	tryBuffer, transfer, bufferSlot := lookup("TryBuffer"), lookup("Transfer"), lookup("BufferSlot")
	lookupChannel, compute := lookup("LookupChannel"), lookup("Compute")
	spawnChild, childArg := lookup("SpawnChild"), lookup("ChildArg")
	registerChild, retireChild := lookup("RegisterChild"), lookup("RetireChild")
	joinChildren := lookup("JoinChildren")
	caller, receive, closeChan := lookup("Caller"), lookup("Receive"), lookup("Close")
	workerExchange, core := lookup("WorkerExchange"), lookup("ExchangeCore")
	drainPointer := lookup("DrainPointer")
	sendSlice, receiveSlice, offerSlice := lookup("SendSlice"), lookup("ReceiveSlice"), lookup("OfferSlice")
	checkSliceChannel, openMessage := lookup("CheckSliceChannel"), lookup("OpenMessage")
	ptrExchange, ptrWorker, ptrCore := lookup("ExchangePointer"), lookup("WorkerExchangePointer"), lookup("ExchangePointerCore")
	adapter := ldr.Lookup("main.ownership.worker", sym.SymVerABIInternal)
	main := ldr.Lookup("main.main", sym.SymVerABIInternal)
	inits := ldr.Lookup("runtime.ownershipInits", 0)
	workerG := ldr.Lookup("runtime.ownershipWorkerG", 0)
	selections := ldr.Lookup("runtime.ownershipWorkerSelections", 0)
	workerAt, waitOwner := lookup("WorkerAt"), lookup("WaitOwner")
	growWorkers, releaseWorkers := lookup("GrowWorkers"), lookup("ReleaseWorkers")
	blocks := ldr.Lookup("runtime.ownershipWorkerBlocks", 0)
	overflow := ldr.Lookup("runtime.ownershipOverflow", 0)
	next, links := lookup("Next"), lookup("SelectorLinks")
	state := ldr.Lookup("runtime.ownershipHandoff", 0)
	batchActive := ldr.Lookup("runtime.ownershipBatchActive", 0)
	pollBudget := ldr.Lookup("runtime.ownershipPollBudget", 0)
	aux := ldr.Lookup("runtime.ownershipAux", 0)
	primary := ldr.Lookup("runtime.ownershipPrimary", 0)
	trimThreads, trimFiles := lookup("TrimThreads"), lookup("TrimFiles")
	parallel, fork, join := lookup("TryParallel"), lookup("Fork"), lookup("Join")
	serve, stop := lookup("Serve"), lookup("StopThreads")
	threadWait, threadSignal := lookup("WaitThread"), lookup("SignalThread")
	queue := ldr.Lookup("runtime.ownershipP", 0)
	waitState := ldr.Lookup("runtime.ownershipNativeWait", 0)
	waitMatch, waitCancel := lookup("WaitMatch"), lookup("WaitCancel")
	waitPut, waitTake, waitRemove := lookup("WaitPut"), lookup("WaitTake"), lookup("WaitRemove")
	var wantWaitCalls, wantWakes int
	ready, publish, take := lookup("Ready"), lookup("Publish"), lookup("Take")
	put := ldr.Lookup("runtime.runqputbatch", sym.SymVerABIInternal)
	get := ldr.Lookup("runtime.runqget", sym.SymVerABIInternal)
	record := ldr.Lookup("main.ownership.args", 0)
	// Privileged operations must be actual calls. Data and launch PCs
	// have separate rules because they are necessarily taken by address.
	callers := map[loader.Sym][]loader.Sym{
		gogo: {dispatch, park}, run: {entry}, dispatch: {run},
		park: {tramp, waitFile, endFile}, allocStack: {run}, freeStack: {run}, protectStack: {allocStack}, openStack: {allocStack, stackCheck, takeStack}, stackTarget: {stackCheck},
		stackGuard: {allocStack, freeStack}, selectionAt: {pollMasks}, scratchAt: {selectionAt, pollMasks}, workerAt: {stackLimit, pollSlot}, stackLimit: {allocStack, freeStack, stackCheck}, reserveStack: {allocStack, takeStack},
		clearStack: {freeStack, takeStack}, popStack: {takeStack},
		takeStack: {allocStack}, retireStack: {freeStack}, flushStacks: {takeStack, retireStack, schedule}, ldr.Lookup("runtime.(*ownershipStackRange).extend", sym.SymVerABIInternal): {retireStack},
	}
	var dataUsers map[loader.Sym][]loader.Sym
	var requiredCalls map[[2]loader.Sym]bool
	mainGUsers := []loader.Sym{pollMasks, pollSlot, run, allocStack, freeStack, stackCheck, stackLimit, endFile}
	var workers []loader.Sym
	workerID, info, probe := lookup("WorkerID"), lookup("ChanInfo"), lookup("ChanReady")
	if handoff {
		register, await, selection, selectPeer := lookup("Register"), lookup("Await"), lookup("SelectionSlot"), lookup("SelectPeer")
		workers = ctxt.ownershipWorkerTargets(adapter, main, shared, record, workerID, childArg, lookup("Fatal"))
		for _, worker := range workers {
			callers[worker] = []loader.Sym{adapter}
		}
		callers[info] = append([]loader.Sym{main}, workers...)
		callers[probe] = callers[info]
		claimSelection := lookup("ClaimSelection")
		callers[claimSelection] = []loader.Sym{selectPeer}
		callers[lookup("Choose")] = append(slices.Clone(callers[info]), claimSelection, wakeTimers)
		timerClaim, timerWait := lookup("TimerClaim"), lookup("TimerWait")
		signalDeadline, signalCause := lookup("SignalDeadline"), lookup("SignalCause")
		signalLink := lookup("SignalLink")
		callers[signalLink] = []loader.Sym{main}
		callers[timerWait] = workers
		callers[timerClaim] = append(slices.Clone(callers[info]), timerWait, signalDeadline, signalLink)
		callers[signalDeadline] = []loader.Sym{main}
		callers[signalCause] = callers[info]
		childCause := lookup("ChildCause")
		callers[childCause] = callers[info]
		waiters := append(slices.Clone(callers[info]), timerWait)
		callers[register], callers[await] = waiters, waiters
		indexSelect := lookup("IndexSelect")
		callers[indexSelect] = []loader.Sym{lookup("SelectPut"), lookup("Unselect")}
		callers[lookup("SelectPut")] = []loader.Sym{await}
		callers[lookup("Unselect")] = []loader.Sym{await, selectPeer, wakeTimers}
		callers[selection] = []loader.Sym{register, await}
		callers[selectionAt] = []loader.Sym{selection, pollMasks}
		findSelector := lookup("FindSelector")
		callers[findSelector] = []loader.Sym{selectPeer}
		callers[selectPeer] = []loader.Sym{probe, closeChan, waitMatch}
		callers[workerID] = []loader.Sym{adapter}
		callers[childArg] = []loader.Sym{adapter}
		callers[spawnChild] = workers
		callers[lookup("ChildLoop")] = workers
		callers[joinChildren] = workers
		callers[registerChild] = []loader.Sym{spawnChild}
		callers[retireChild] = []loader.Sym{schedule}
		callers[compute] = append(slices.Clone(workers), spawnChild)
		callers[workerExchange] = append(slices.Clone(workers), joinChildren)
		callers[exchange] = []loader.Sym{main}
		callers[core] = []loader.Sym{exchange, workerExchange, receive}
		callers[receive] = waiters
		callers[closeChan] = append(slices.Clone(callers[info]), timerClaim)
		callers[sendSlice], callers[receiveSlice] = callers[info], callers[info]
		callers[offerSlice] = append(slices.Clone(callers[info]), sendSlice)
		callers[checkSliceChannel] = []loader.Sym{offerSlice, receiveSlice}
		callers[openMessage] = []loader.Sym{sendSlice, receiveSlice}
		callers[drainPointer] = append(slices.Clone(callers[info]), receiveSlice)
		callers[caller] = []loader.Sym{receive, drainPointer, closeChan, exchange, workerExchange, ptrExchange, ptrWorker, sendSlice}
		callers[lookupChannel] = []loader.Sym{caller, probe, info, register, timerClaim, timerWait, signalCause, childCause, signalLink, signalDeadline}
		callers[ptrExchange] = []loader.Sym{main}
		callers[ptrWorker] = workers
		callers[ptrCore] = []loader.Sym{ptrExchange, ptrWorker, drainPointer, sendSlice}
		reachable := func(s loader.Sym) bool { return s != 0 && ldr.AttrReachable(s) }
		callers[schedule], callers[shutdown] = []loader.Sym{entry}, []loader.Sym{entry}
		callers[startMain] = []loader.Sym{schedule}
		callers[parallel] = []loader.Sym{schedule}
		callers[startWorker] = []loader.Sym{schedule, parallel}
		callers[submit] = []loader.Sym{parallel, schedule}
		callers[fileReady] = []loader.Sym{schedule}
		callers[fork], callers[join] = []loader.Sym{startThread}, []loader.Sym{stopThread}
		// Require each private call site once per caller. Source order
		// across independent control-flow paths is immaterial.
		requiredCalls = make(map[[2]loader.Sym]bool)
		if reachable(timerWait) {
			if !reachable(timerClaim) || !reachable(receive) {
				Exitf("ownership: missing callback timer continuation")
			}
			requiredCalls[[2]loader.Sym{timerWait, timerClaim}] = false
			requiredCalls[[2]loader.Sym{timerWait, receive}] = false
		}
		for callee, users := range map[loader.Sym][]loader.Sym{
			queuePoll: {schedule, pollFiles}, pollBuffer: {pollFiles, fileReady},
			initPollWake: {schedule}, waitMixed: {fileReady},
			waitDeadline: {pollFiles, fileReady},
			startFile:    {schedule}, takeThread: {parallel, startFile}, releaseThread: {trimFiles, trimThreads},
			finishFile: {serve}, collectFiles: {fileReady}, continueFile: {serve}, recallFile: {fileReady},
			borrowFile: {continueFile}, reofferFile: {continueFile},
			startThread: {submit, startFile}, stopThread: {stop, releaseThread},
			threadSignal: {serve, startThread, stopThread, fileReady},
			trimThreads:  {schedule, stop}, trimFiles: {schedule, stop},
			growWorkers: {spawn}, releaseWorkers: {schedule, shutdown}, lookup("DropArgs"): {schedule, shutdown},
			lookup("RecycleWorker"): {schedule, retireChild},
			releaseChannels:         {shutdown},
		} {
			callers[callee] = users
			for _, user := range users {
				requiredCalls[[2]loader.Sym{user, callee}] = false
			}
		}
		// Dispatch can free several workers and main can cycle the
		// idle stack cache. Only shutdown releases the main stack and
		// ends a cycle left open by cancellation.
		requiredCalls[[2]loader.Sym{shutdown, freeStack}] = false
		requiredCalls[[2]loader.Sym{shutdown, cycleStacks}] = false
		callers[serve], callers[stop] = []loader.Sym{fork}, []loader.Sym{schedule}
		callers[threadWait] = []loader.Sym{serve, schedule}
		callers[dispatch] = []loader.Sym{schedule, serve, continueFile}
		requiredCalls[[2]loader.Sym{continueFile, dispatch}] = false
		if reachable(delay) {
			Exitf("ownership: scheduled time.Sleep requires a direct call in main or a worker")
		}
		timerUp := lookup("TimerUp")
		callers[timerUp] = []loader.Sym{setTimer, popTimer}
		callers[timerSlot] = []loader.Sym{sleep, setTimer, timerUp, wakeTimers, popTimer, waitDeadline}
		callers[timerCell] = []loader.Sym{timerUp, popTimer}
		callers[park] = []loader.Sym{tramp, workerTramp, core, ptrCore, lookupChannel, await, compute, spawnChild, joinChildren, waitFile, endFile, sleep, yield, quantum}
		callers[allocStack] = []loader.Sym{startMain, startWorker}
		callers[freeStack] = []loader.Sym{schedule, shutdown}
		callers[shrink] = []loader.Sym{schedule}
		callers[protectStack] = []loader.Sym{allocStack, shrink}
		callers[lookup("StackRetain")] = []loader.Sym{shrink}
		callers[ldr.Lookup("runtime.madvise", sym.SymVerABI0)] = []loader.Sym{shrink}
		callers[adapter] = []loader.Sym{workerTramp}
		callers[cycleStacks] = []loader.Sym{main, shutdown}
		callers[spawn] = []loader.Sym{main, spawnChild}
		callers[shared] = []loader.Sym{main, adapter}
		callers[ready] = []loader.Sym{core, ptrCore, schedule, closeChan, wakeTimers, retireChild, pollFiles}
		callers[publish], callers[take] = []loader.Sym{schedule, ready, next, collectFiles}, []loader.Sym{next}
		callers[next] = []loader.Sym{schedule}
		callers[waitOwner] = []loader.Sym{waitMatch}
		callers[links] = []loader.Sym{lookup("SelectPut"), lookup("Unselect"), findSelector}
		callers[workerAt] = []loader.Sym{pollSlot, shutdown, stackLimit, selection, findSelector, links, schedule, parallel, serve, compute, spawnChild, lookup("ChildLoop"), joinChildren, registerChild, retireChild, workerExchange, ptrWorker, waitMatch, waitCancel, caller, spawn, workerID, childArg, timerSlot, timerCell, wakeTimers, yield, quantum, collectFiles}
		callers[put], callers[get] = []loader.Sym{publish}, []loader.Sym{take}
		ctxt.checkOwnershipQueueLeaf(get, "run", "67e45102cb6231610ca12a909a05bae313c774fa79728fc735ac4d891e3c91c3")
		ctxt.checkOwnershipQueueLeaf(put, "run", "fef719527d52d8706283a255be7b641b3570b31ac9376dea22f4f9b336954941")
		callers[lookup("BufferInit")] = []loader.Sym{shared}
		callers[reserveChannels] = []loader.Sym{shared}
		callers[lookup("BufferRelease")] = []loader.Sym{releaseChannels}
		callers[findChannel] = []loader.Sym{lookupChannel, tryBuffer, info, checkSliceChannel}
		callers[lookup("TryCount")] = []loader.Sym{info}
		callers[tryBuffer] = []loader.Sym{workerExchange, receive, ptrWorker, drainPointer, sendSlice}
		callers[transfer] = []loader.Sym{tryBuffer}
		// ChannelAt and FindChannel may inline. A caller holding a
		// validated handle needs no direct access to the table.
		clearOffers := ldr.Lookup("runtime.(*ownershipSelection).clearOffers", sym.SymVerABIInternal)
		callers[clearOffers] = []loader.Sym{await, claimSelection, wakeTimers}
		callers[channelAt] = []loader.Sym{timerClaim, shared, releaseChannels, closeChan, core, ptrCore, waitMatch, waitCancel, await, findSelector, claimSelection, indexSelect}
		callers[bufferSlot] = []loader.Sym{lookup("BufferRelease"), waitMatch, transfer}
		callers[waitMatch], callers[waitCancel] = []loader.Sym{core, ptrCore, closeChan}, []loader.Sym{schedule}
		callers[waitPut], callers[waitTake], callers[waitRemove] = []loader.Sym{waitMatch}, []loader.Sym{waitMatch}, []loader.Sym{waitCancel}
		// Close and either form of receive can retire an empty ring.
		// Each reachable path needs its own checked release site.
		retireRing := lookup("RetireRing")
		callers[retireRing] = []loader.Sym{core, ptrCore, closeChan}
		for _, user := range callers[retireRing] {
			if reachable(user) {
				requiredCalls[[2]loader.Sym{user, retireRing}] = false
				wantWakes++
			}
		}
		if wantWakes != 0 {
			wantWaitCalls = 1
			ctxt.checkOwnershipWaitLeaf(waitPut, "enqueue", "b21dcba44442e2426080f8db68825df53aa20de44028218794ae71bbe990cd7e")
			ctxt.checkOwnershipWaitLeaf(waitTake, "dequeue", "3cd8f63726b448f775e57dc850234b3cbd69dc508edc280a87bc43d891bc3f3b")
		}
		ctxt.checkOwnershipWaitLeaf(waitRemove, "dequeueSudoG", "da1745ee3f2e120c53c65b445ef933934fa914c1646e382d13c67e2cbc06d1a5")
		// Keep data references separate from direct calls. Only these
		// routines may address the scheduler's private storage.
		dataUsers = map[loader.Sym][]loader.Sym{
			aux:          {submit, serve, schedule, stop, trimThreads, startFile, takeThread, collectFiles},
			primary:      {schedule, lookupChannel, spawnChild, joinChildren, compute, sleep, yield},
			fileDone:     {finishFile, fileReady, borrowFile, reofferFile, recallFile, waitMixed},
			pollWake:     {initPollWake, waitMixed, finishFile, pollFiles, fileReady},
			queue:        {publish, take, schedule, continueFile},
			waitState:    {waitMatch, waitCancel, schedule},
			channelTable: append(slices.Clone(callers[channelAt]), reserveChannels, channelAt, findChannel, lookupChannel, tryBuffer, info, checkSliceChannel),
			record:       {main, adapter},
			workerG:      {workerAt, waitOwner},
			blocks:       {pollBuffer, workerAt, growWorkers, releaseWorkers, waitOwner, scratchAt},
			selections:   {scratchAt},
			features:     {schedule, growWorkers, releaseWorkers, scratchAt, selectionAt, pollMasks, pollBuffer, queuePoll},
			overflow:     {publish, next},
			pollBudget:   {schedule, publish, yield, continueFile},
			batchActive:  {schedule, continueFile, compute, lookupChannel, info, spawnChild, joinChildren, workerExchange, receive, ptrWorker, drainPointer, sendSlice, sleep, yield},
			state:        {lookup("RecycleWorker"), waitDeadline, pollBuffer, entry, links, lookup("Choose"), lookup("SelectPut"), lookup("Unselect"), register, await, selection, findSelector, schedule, shutdown, parallel, spawn, spawnChild, workerID, compute, lookupChannel, shared, probe, info, waitMatch, core, ptrCore, caller, closeChan, timerSlot, setTimer, timerUp, wakeTimers, timerCell, popTimer, yield, quantum, fileReady, startFile, takeThread, collectFiles, trimFiles, continueFile, pollFiles, queuePoll},
		}
		mainGUsers = []loader.Sym{pollMasks, pollSlot, cycleStacks, allocStack, freeStack, stackCheck, stackLimit, shrink, schedule, shutdown, parallel, startMain, spawn, shared, exchange, ptrExchange, sendSlice, waitMatch, waitCancel, caller, selection, findSelector, timerSlot, sleep, yield, quantum, serve, submit, collectFiles, endFile}
	}
	var clears, reuses, pops, scrubs int
	var takes, retirements, retryFlushes, rangeFlushes, schedulerFlushes int
	var childParks, childSpawns, childRegisters, childYields int
	var treeParks, treeRetires, treeWakes, treeSignals int
	var reentry loader.Sym
	var mainCalls, spawnCalls, adapterCalls, puts, gets, waitPuts, waitTakes, waitRemoves int
	var matchWakes, cancelWakes, launchPuts, wakePuts, refills int
	var claims, reservations int
	var forks, joins, childCalls, returns, yields int
	var serves, stops, waits, completions int
	cpuCheck := lookup("CheckCPU")
	initCPU := lookup("InitCPU")
	cpu := ctxt.ownershipPaths("CPU startup")
	cpu.add("runtime.ownershipInitCPU", "internal/cpu.OwnershipDetect", "internal/cpu.OwnershipDerive", "runtime.ownershipCPUOptions")
	const cpuid = "internal/cpu.cpuid"
	cpu.add("internal/cpu.OwnershipDetect", "internal/cpu.getGOAMD64level", cpuid, cpuid, cpuid,
		"internal/cpu.xgetbv", cpuid, cpuid, cpuid, cpuid)
	var pollWakes, timerParks, timerWakes, yieldParks, quantumParks int
	var computeJobs, fileJobs, fileChecks, fileWaits, fileWakes, filePuts int
	timers := ctxt.ownershipTimerPaths()
	files := ctxt.ownershipFilePaths()
	tables := ctxt.ownershipPaths("process table")
	tables.add("runtime.ownershipSchedule", "runtime.ownershipComputeLimit")
	tables.add("runtime.ownershipComputeLimit", "runtime.ownershipMaxProcs", "runtime.sched_getaffinity")
	affinity, computeLimit := ldr.Lookup("runtime.ownershipAffinity", 0), lookup("ComputeLimit")
	tables.add("runtime.ownershipInitArgs", "runtime.ownershipStartTable", "runtime.ownershipEnvSize", "runtime.ownershipStartTable")
	tables.add("runtime.ownershipReleaseArgs", "runtime.ownershipDropTable", "runtime.ownershipDropTable")
	initArgs, releaseArgs := lookup("InitArgs"), lookup("ReleaseArgs")
	root := main
	if handoff {
		root = schedule
	} else if large {
		root = run
	}
	var args, env ownershipTable
	entryCalls := []loader.Sym{root}
	if handoff {
		entryCalls = append(entryCalls, shutdown)
	}
	if ctxt.LibraryByPkg["os"] != nil || initArgs != 0 && ldr.AttrReachable(initArgs) || releaseArgs != 0 && ldr.AttrReachable(releaseArgs) {
		args = ctxt.bindOwnershipTable("os.Args", "runtime.ownershipArgTarget")
		env = ctxt.bindOwnershipTable("os.environ", "runtime.ownershipEnvTarget")
		entryCalls = slices.Concat([]loader.Sym{initArgs}, entryCalls, []loader.Sym{releaseArgs})
	}
	entryCalls = append([]loader.Sym{initCPU}, entryCalls...)
	canPark := ctxt.ownershipCanPark()
	checkedCPU := false
	var pollPCs []loader.Sym
	if handoff {
		pollPCs = []loader.Sym{pollInterrupt, pollRestorer}
	}
	// The cancellation result is private to the executable. No data
	// reference, foreign caller or initializer can invoke a helper
	// without an enclosing frame that handles its result.
	cancelHelper := func(s loader.Sym) bool {
		return s != 0 && ldr.SymAttr(s)&goobj.SymFlagOwnershipCancel != 0
	}
	globals := ctxt.ownershipGlobals(args, env)
	var unsupported loader.Sym
	for i := 1; i < ldr.NDef(); i++ {
		s := loader.Sym(i)
		// Debug descriptions can name bootstrap globals. They are not
		// mapped into the running program.
		if !ldr.AttrReachable(s) || ldr.SymType(s).IsDWARF() {
			continue
		}
		unit := ldr.SymUnit(s)
		if unit != nil && !unit.Lib.Ownership && strings.HasPrefix(unit.Lib.Pkg, objabi.OwnershipBootstrapPrefix) {
			Exitf("ownership: bootstrap-only symbol %s is reachable", ldr.SymName(s))
		}
		isText := ldr.SymType(s).IsText()
		cancel := cancelHelper(s)
		if cancel {
			unit := ldr.SymUnit(s)
			if !handoff || !isText || unit == nil || !unit.Lib.Ownership || unit.Lib.Pkg != "main" ||
				ldr.IsFromAssembly(s) || ldr.SymVersion(s) != sym.SymVerABIInternal || slices.Contains(callers[info], s) {
				Exitf("ownership: invalid cancellation helper %s", ldr.SymName(s))
			}
		}
		if isText {
			if !ctxt.ownershipTextOK(s) {
				unsupported = s
				continue
			}
			if handoff {
				info := ldr.FuncInfo(s)
				if info.Valid() {
					info.Preload()
					for k := range int(info.NumInlTree()) {
						switch name := ldr.SymName(info.InlTree(k).Func); name {
						case "runtime.runqget", "runtime.runqputbatch", "runtime.runqempty":
							Exitf("ownership: %s inlines private native queue operation %s", ldr.SymName(s), name)
						case "runtime.(*waitq).enqueue", "runtime.(*waitq).dequeue", "runtime.(*waitq).dequeueSudoG":
							if s != waitPut && s != waitTake && s != waitRemove {
								Exitf("ownership: %s inlines private channel wait queue operation %s", ldr.SymName(s), name)
							}
						}
					}
				}
			}
			if !ldr.IsNoSplit(s) {
				Exitf("ownership: reachable function %s requires a split stack", ldr.SymName(s))
			}
		}
		relocs := ldr.Relocs(s)
		globals.inspect(ldr, s, relocs)
		for j := 0; j < relocs.Count(); j++ {
			r := relocs.At(j)
			if isText && r.Type() == objabi.R_CALLIND && s != ctxt.ownershipInitRunner {
				Exitf("ownership: %s requires an indirect call", ldr.SymName(s))
			}
			target := r.Sym()
			// Marker bytes must never become entry points. Accept only a
			// direct call to the start of a verified leaf, even from Go.
			if target != 0 && ldr.SymType(target).IsText() && ldr.IsFromAssembly(target) {
				if u := ldr.SymUnit(target); u != nil && u.Lib.OwnershipAssembly != nil &&
					(!isText || !ctxt.ownershipCall(s, r)) {
					Exitf("ownership: invalid assembly call from %s to %s", ldr.SymName(s), ldr.SymName(target))
				}
			}
			// The growth policy may survive as an out-of-line arithmetic
			// leaf in debug builds. It needs no executable or data dependency.
			if (s == nextCap || s == stackTarget || s == stackGuard) && (r.Siz() != 0 || target != 0 && ldr.SymType(target).IsText()) {
				Exitf("ownership: %s requires a leaf growth policy", ldr.SymName(s))
			}
			if target == 0 {
				continue
			}
			if target == initCPU || target == initArgs || target == releaseArgs || s == entry && (target == root || handoff && target == shutdown) {
				if s != entry || len(entryCalls) == 0 || entryCalls[0] != target || !ctxt.ownershipCall(s, r) {
					Exitf("ownership: invalid entry call sequence in %s", ldr.SymName(s))
				}
				entryCalls = entryCalls[1:]
			}
			if cpu.private[target] && (!isText || !ctxt.ownershipCall(s, r) || !cpu.consume(s, target)) {
				Exitf("ownership: invalid CPU startup call from %s to %s", ldr.SymName(s), ldr.SymName(target))
			}
			if to := ldr.SymUnit(target); to != nil && unit != nil && unit.Lib.Ownership {
				switch to.Lib.Pkg {
				case "internal/cpu":
					if !isText || !ownershipCPURead(ldr, r) {
						Exitf("ownership: %s cannot access private CPU symbol %s", ldr.SymName(s), ldr.SymName(target))
					}
				case "internal/abi":
					Exitf("ownership: %s cannot access native ABI symbol %s", ldr.SymName(s), ldr.SymName(target))
				}
			}
			if (target == args.slot || target == env.slot) && s != initArgs && s != releaseArgs {
				Exitf("ownership: %s references private argument storage", ldr.SymName(s))
			}
			if target == affinity && s != computeLimit {
				Exitf("ownership: %s references private CPU affinity storage", ldr.SymName(s))
			}
			if tables.private[target] && (!isText || !ctxt.ownershipCall(s, r) || !tables.consume(s, target)) {
				Exitf("ownership: unexpected process table operation %s from %s", ldr.SymName(target), ldr.SymName(s))
			}
			if target == delay || target == deadline || target == localCause {
				unit := ldr.SymUnit(s)
				if !isText || !ctxt.ownershipCall(s, r) || unit == nil || !unit.Lib.Ownership || ldr.IsFromAssembly(s) {
					Exitf("ownership: unexpected timer operation %s from %s", ldr.SymName(target), ldr.SymName(s))
				}
			}
			if timers.tracks(s, target) && (!isText || !ctxt.ownershipCall(s, r) || !timers.consume(s, target)) {
				Exitf("ownership: unexpected timer operation %s from %s", ldr.SymName(target), ldr.SymName(s))
			}
			if files.tracks(s, target) {
				if !isText || !ctxt.ownershipCall(s, r) || !files.consume(s, target) {
					Exitf("ownership: unexpected file operation %s from %s", ldr.SymName(target), ldr.SymName(s))
				}
			}

			// reflectdata emits a two-word equality closure for aggregate
			// types in generic dictionaries. Only its read-only address
			// slot may name the leaf. Checked code cannot call it.
			if target == varlen && (ldr.SymType(s) != sym.SRODATA || ldr.SymSize(s) != 16 ||
				r.Type() != objabi.R_ADDR || r.Off() != 0 || r.Add() != 0 || r.Siz() != 8) {
				Exitf("ownership: invalid variable-length equality reference in %s", ldr.SymName(s))
			}
			// Only the scheduler may install this handler and restorer.
			// Require the two PC-relative LEAQs in sigaction field order.
			if target == pollInterrupt || target == pollRestorer {
				off := int(r.Off())
				code := ldr.Data(s)
				if s != initPollWake || len(pollPCs) == 0 || target != pollPCs[0] ||
					r.Type() != objabi.R_PCREL || r.Add() != 0 || r.Siz() != 4 ||
					off < 3 || off+4 > len(code) || code[off-3]&0xfb != 0x48 || code[off-2] != 0x8d || code[off-1]&0xc7 != 0x05 {
					Exitf("ownership: invalid poll signal reference to %s in %s", ldr.SymName(target), ldr.SymName(s))
				}
				pollPCs = pollPCs[1:]
			}
			if target == cpuCheck {
				if checkedCPU || s != entry || r.Off() != 1 || !ctxt.ownershipCall(s, r) {
					Exitf("ownership: invalid startup CPU check")
				}
				checkedCPU = true
			}
			// Only checked locks and the thread rendezvous use futex.
			// No checked caller can select its address, operation or count.
			if target == futex && (s != lock && s != unlock && s != rwWait && s != rwWake && s != threadWait && s != threadSignal && s != fileReady && s != finishFile || !isText || !ctxt.ownershipCall(s, r)) {
				Exitf("ownership: invalid futex call in %s", ldr.SymName(s))
			}
			if target == pause && (s != lock && s != borrowFile || !isText || !ctxt.ownershipCall(s, r)) {
				Exitf("ownership: invalid spin delay in %s", ldr.SymName(s))
			}
			if target == fileState && (!isText || s != endFile && (!handoff || s != schedule && s != collectFiles)) {
				Exitf("ownership: private file scheduler state in %s", ldr.SymName(s))
			}
			if target == pipeReady && (!isText || ldr.SymName(s) != "runtime.ownershipIgnorePipe") {
				Exitf("ownership: %s references private file state", ldr.SymName(s))
			}
			// Only the two entries without a scheduler can select ordinary
			// bitmap stores. The load may be inlined into a pool caller.
			if target == serial && (s != entry || handoff) && s != poolUpdate && s != waitFile && s != immediateFile && s != epollWait && s != selectWait && s != pollWait && s != pollNotify && s != endFile && !slices.Contains(bitmapUsers, s) {
				Exitf("ownership: %s references private allocation mode", ldr.SymName(s))
			}
			// Slice growth can test whether its old storage belongs to the
			// static pages. It has no access to either allocation bitmap.
			if (target == cells || target == cellBits) && s != alloc && s != free ||
				(target == pages && s != grow || target == pageBits) && s != alloc && s != free && s != claimSpan ||
				target == spans && s != claimSpan && s != free {
				Exitf("ownership: %s references private pool storage %s", ldr.SymName(s), ldr.SymName(target))
			}
			if target == process && s != entry && s != initArgs && s != lookup("StandardPollable") && s != testArgs && s != testFail {
				Exitf("ownership: %s references private process state", ldr.SymName(s))
			}
			if target == testArgs || target == testFail {
				unit := ldr.SymUnit(s)
				want := "testing/internal/testdeps.HasArgs"
				if target == testFail {
					want = "testing/internal/testdeps.Fail"
				}
				if !isText || unit == nil || !unit.Lib.Ownership || unit.Lib.Pkg != "testing/internal/testdeps" || ldr.SymName(s) != want || ldr.IsFromAssembly(s) || !ctxt.ownershipCall(s, r) {
					Exitf("ownership: invalid test operation in %s", ldr.SymName(s))
				}
			}
			if target == output && s != printLock && s != printUnlock {
				Exitf("ownership: %s references private print state", ldr.SymName(s))
			}
			if target == rwWait || target == rwWake {
				ok := target == rwWait && (s == read || s == write) || target == rwWake && (s == readDone || s == writeDone)
				if !isText || !ok || !ctxt.ownershipCall(s, r) {
					Exitf("ownership: invalid reader-writer lock transition in %s", ldr.SymName(s))
				}
			}
			if target == lock || target == unlock || target == read || target == readDone || target == write || target == writeDone {
				unit := ldr.SymUnit(s)
				var want string
				switch target {
				case lock:
					want = "sync.lock"
				case unlock:
					want = "sync.unlock"
				case read:
					want = "sync.rlock"
				case readDone:
					want = "sync.runlock"
				case write:
					want = "sync.rwlock"
				case writeDone:
					want = "sync.rwunlock"
				}
				fromSync := unit != nil && unit.Lib.Pkg == "sync" && unit.Lib.Ownership && !ldr.IsFromAssembly(s) && ldr.SymName(s) == want
				fromAtomic := unit != nil && unit.Lib.Pkg == "sync/atomic" && unit.Lib.Ownership && !ldr.IsFromAssembly(s) &&
					(target == lock && ldr.SymName(s) == "sync/atomic.lock" || target == unlock && ldr.SymName(s) == "sync/atomic.unlock")
				fromPrint := unit != nil && unit.Lib.Pkg == "runtime" && (s == printLock && target == lock || s == printUnlock && target == unlock)
				if !isText || !ctxt.ownershipCall(s, r) || !fromSync && !fromAtomic && !fromPrint {
					Exitf("ownership: invalid mutex call in %s", ldr.SymName(s))
				}
			}
			if target == stackCheck || r.Type() == objabi.R_OWNERSHIPDEPTH {
				// ownershipStackChecks pairs depth records with actual guards.
				unit := ldr.SymUnit(s)
				if !isText || unit == nil || !unit.Lib.Ownership || ldr.IsFromAssembly(s) || target != stackCheck ||
					r.Type() != objabi.R_OWNERSHIPDEPTH && !ctxt.ownershipCall(s, r) {
					Exitf("ownership: invalid stack check in %s", ldr.SymName(s))
				}
			}
			if target == idleStacks && s != allocStack && s != freeStack && (!handoff || s != cycleStacks && s != schedule && s != shutdown) {
				Exitf("ownership: %s references private worker stack storage", ldr.SymName(s))
			}
			if target == pollSequence && pollSequence != 0 && s != pollTicket && s != pollSubmit {
				Exitf("ownership: unexpected poll sequence access in %s", ldr.SymName(s))
			}
			if target == mainInterest && mainInterest != 0 && s != pollSlot || target == mainMasks && mainMasks != 0 && s != pollMasks {
				Exitf("ownership: %s references private poll storage", ldr.SymName(s))
			}
			if target == stackLimits && stackLimits != 0 && s != stackLimit {
				Exitf("ownership: %s references private stack reservations", ldr.SymName(s))
			}
			if target == stackSizes && s != allocStack && s != freeStack && s != clearStack && s != stackCheck && (!handoff || s != shrink) {
				Exitf("ownership: %s references private stack sizes", ldr.SymName(s))
			}
			if target == ctxt.ownershipInitRunner && (s != main || !ctxt.ownershipCall(s, r)) ||
				target == inits && s != ctxt.ownershipInitRunner {
				Exitf("ownership: %s references private package initialization state", ldr.SymName(s))
			}
			if target == returnSlice || target == moveSlice || target == makeSlice || target == clone || target == spread || target == grow || target == dropPtrs || target == dropRows || mapEntry(target) || ownershipStringEntryPoint(ldr.SymName(target)) {
				unit := ldr.SymUnit(s)
				internal := unit != nil && unit.Lib.Pkg == "runtime" &&
					(s == spread && target == grow || s == returnSlice && target == makeSlice ||
						ldr.SymName(s) == "runtime.ownershipTakeString" && ldr.SymName(target) == "runtime.ownershipBytesString" ||
						ownershipIndexCall(ldr.SymName(s), ldr.SymName(target)))
				if !isText || unit == nil || !unit.Lib.Ownership && !internal || ldr.IsFromAssembly(s) || !ctxt.ownershipCall(s, r) {
					Exitf("ownership: %s requires private allocator operation %s", ldr.SymName(s), ldr.SymName(target))
				}
			}
			if ownershipPrivateMapText(ldr.SymName(target)) {
				unit := ldr.SymUnit(s)
				if unit == nil || unit.Lib.Pkg != "runtime" || !isText || ldr.IsFromAssembly(s) ||
					(!mapEntry(s) && !ownershipPrivateMapText(ldr.SymName(s))) ||
					!ctxt.ownershipCall(s, r) {
					Exitf("ownership: %s requires private map operation %s", ldr.SymName(s), ldr.SymName(target))
				}
			}
			if target == round && (s != sliceBytes && s != grow && s != clone && s != initArgs || !ctxt.ownershipCall(s, r)) ||
				target == sliceSize && (s != clone && s != grow && s != makeSlice && s != checkSlice && s != dropRows || !ctxt.ownershipCall(s, r)) ||
				target == checkSlice && (s != grow && s != returnSlice && s != moveSlice && s != offerSlice || !ctxt.ownershipCall(s, r)) ||
				(target == sliceBytes || target == sliceCount) && (s != clone && s != grow || !ctxt.ownershipCall(s, r)) ||
				(target == poolUpdate || target == poolLoad) && (!slices.Contains(bitmapUsers, s) || !ctxt.ownershipCall(s, r)) ||
				target == claim && (s != alloc && s != claimCell || !ctxt.ownershipCall(s, r)) ||
				target == claimCell && (s != alloc || !ctxt.ownershipCall(s, r)) ||
				target == retireCell && (s != claimCell && s != free || !ctxt.ownershipCall(s, r)) ||
				target == claimSpan && (s != grow && s != makeSlice || !ctxt.ownershipCall(s, r)) ||
				target == transferStorage && (s != returnSlice && s != takeString || !ctxt.ownershipCall(s, r)) ||
				target == resize && (s != grow && s != transferStorage || !ctxt.ownershipCall(s, r)) ||
				target == nextCap && (s != grow || !ctxt.ownershipCall(s, r)) {
				Exitf("ownership: %s requires private allocator operation %s", ldr.SymName(s), ldr.SymName(target))
			}
			if s != entry && (target == settls || target == g0 || target == m0) {
				Exitf("ownership: %s requires bootstrap-only symbol %s", ldr.SymName(s), ldr.SymName(target))
			}
			if large {
				if s == clearStack && ldr.SymName(target) == "runtime.memclrNoHeapPointers" && ctxt.ownershipCall(s, r) {
					scrubs++
				}
				switch target {
				case popStack:
					pops++
				case clearStack:
					if s == freeStack {
						clears++
					} else {
						reuses++
					}
				case takeStack:
					takes++
				case retireStack:
					retirements++
				case flushStacks:
					switch s {
					case schedule:
						schedulerFlushes++
					case retireStack:
						rangeFlushes++
					case takeStack:
						retryFlushes++
					}
				}
			}
			if handoff {
				edge := [2]loader.Sym{s, target}
				if seen, ok := requiredCalls[edge]; ok {
					if seen {
						Exitf("ownership: duplicate scheduler call from %s to %s", ldr.SymName(s), ldr.SymName(target))
					}
					requiredCalls[edge] = true
				}
				switch target {
				case main:
					if s == tramp && ctxt.ownershipCall(s, r) {
						mainCalls++
					} else if !ctxt.ownershipMainJump(s, r, j) {
						reentry = s
					}
				case transfer:
					claims++
				case bufferSlot:
					if s == transfer {
						reservations++
					}
				case submit:
					if s == schedule {
						fileJobs++
					} else {
						computeJobs++
					}
				case fileReady:
					fileChecks++
				case futex:
					if s == fileReady {
						fileWaits++
					} else if s == finishFile {
						fileWakes++
					}
				case fork:
					forks++
				case join:
					joins++
				case serve:
					serves++
				case stop:
					stops++
				case threadWait:
					if s == serve {
						waits++
					} else {
						completions++
					}
				case dispatch:
					if s == serve {
						childCalls++
					}
				case park:
					switch s {
					case quantum:
						quantumParks++
					case yield:
						yieldParks++
					case sleep:
						timerParks++
					case lookupChannel:
						returns++
					case compute:
						yields++
					case spawnChild:
						childParks++
					case joinChildren:
						treeParks++
					}
				case workerExchange:
					if s == joinChildren {
						treeSignals++
					}
				case registerChild:
					childRegisters++
				case retireChild:
					treeRetires++
				case ready:
					if s == retireChild {
						treeWakes++
					} else if s == pollFiles {
						pollWakes++
					} else if s == wakeTimers {
						timerWakes++
					} else if s == schedule {
						cancelWakes++
					} else {
						matchWakes++
					}
				case publish:
					if s == schedule {
						launchPuts++
					} else if s == collectFiles {
						filePuts++
					} else if s == next {
						refills++
					} else {
						wakePuts++
					}
				case put:
					puts++
				case get:
					gets++
				case waitPut:
					waitPuts++
				case waitTake:
					waitTakes++
				case waitRemove:
					waitRemoves++
				case spawn:
					if s == spawnChild {
						childSpawns++
					} else {
						spawnCalls++
					}
				case compute:
					if s == spawnChild {
						childYields++
					}
				case adapter:
					adapterCalls++
				}
				if users, private := dataUsers[target]; private && !slices.Contains(users, s) {
					Exitf("ownership: %s references private worker state %s", ldr.SymName(s), ldr.SymName(target))
				}
			}
			if handoff && (target == sleep || target == yield || target == quantum || cancelHelper(target)) &&
				(!isText || !ctxt.ownershipCall(s, r) || !cancel && !slices.Contains(callers[info], s)) {
				Exitf("ownership: %s cannot propagate cancellation from %s", ldr.SymName(s), ldr.SymName(target))
			}
			allowed, privateCall := callers[target]
			// The direct file path shares a dormant scheduler check with
			// the stack entries. Keep the transition private on every entry.
			if canPark && (privateCall && (!slices.Contains(allowed, s) || !ctxt.ownershipCall(s, r)) ||
				target == mainG && !slices.Contains(mainGUsers, s) ||
				target == tramp && (s != run && (!handoff || s != startMain) || r.Type() != objabi.R_PCREL || r.Add() != 0) ||
				handoff && target == workerTramp && (s != startWorker || r.Type() != objabi.R_PCREL || r.Add() != 0) ||
				ctxt.ownershipGogoBody(target) && s != gogo) {
				Exitf("ownership: %s requires a private stack transition via %s", ldr.SymName(s), ldr.SymName(target))
			}
			if isText && ldr.AttrReachable(target) && ldr.SymType(target).IsText() && !ctxt.ownershipTextOK(target) {
				Exitf("ownership: %s requires unsupported function %s", ldr.SymName(s), ldr.SymName(target))
			}
		}
	}
	if len(entryCalls) != 0 {
		Exitf("ownership: incomplete entry call sequence in %s", *flagEntrySymbol)
	}
	if len(pollPCs) != 0 {
		Exitf("ownership: incomplete poll signal setup")
	}
	if checkedCPU != (buildcfg.GOAMD64 > 1) {
		Exitf("ownership: startup CPU check does not match GOAMD64")
	}
	// Only the buffered path can finish a transfer within a batch.
	// It has one ring claim and one slot reservation. All other paths
	// require the transition back to the scheduler M.
	if handoff && tryBuffer != 0 && ldr.AttrReachable(tryBuffer) && (claims != 1 || reservations != 1) {
		Exitf("ownership: incomplete or duplicate parallel buffer transfer")
	}
	if handoff && (treeRetires != 1 || treeWakes != 1 || joinChildren != 0 && ldr.AttrReachable(joinChildren) && (treeParks != 2 || treeSignals != 1)) {
		Exitf("ownership: incomplete or duplicate descendant join transitions")
	}
	if handoff && spawnChild != 0 && ldr.AttrReachable(spawnChild) &&
		(childParks != 1 || childSpawns != 1 || childRegisters != 1 || childYields != 1) {
		Exitf("ownership: incomplete or duplicate nested worker transitions")
	}
	if handoff && (computeJobs != 1 || fileJobs != 1 || fileChecks != 1 || fileWaits != 1 || fileWakes != 1 || filePuts != 1) {
		Exitf("ownership: incomplete helper submission or file completion")
	}
	if handoff && (forks != 1 || joins != 1 || childCalls != 1 ||
		serves != 1 || stops != 1 || waits != 1 || completions != 1 ||
		lookupChannel != 0 && ldr.AttrReachable(lookupChannel) && returns != 1 ||
		compute != 0 && ldr.AttrReachable(compute) && yields != 1) {
		Exitf("ownership: incomplete or duplicate parallel worker transitions")
	}
	if handoff && (matchWakes != wantWakes || cancelWakes != 1 || launchPuts != 4 || wakePuts != 1 || refills != 1) {
		Exitf("ownership: incomplete or duplicate runnable publication")
	}
	if handoff && (puts != 1 || gets != 1) {
		Exitf("ownership: native run queue requires one direct publisher and consumer")
	}
	// Dead-code elimination can erase every launch, for example
	// when a range has zero trips. Only the private growth edge can
	// disappear with it. A reachable child launcher or growth helper
	// without a main launch is still an inconsistent scheduler.
	if handoff && spawnCalls == 0 {
		if spawn != 0 && ldr.AttrReachable(spawn) || growWorkers != 0 && ldr.AttrReachable(growWorkers) {
			Exitf("ownership: no reachable worker launch in main")
		}
		delete(requiredCalls, [2]loader.Sym{spawn, growWorkers})
	}
	for edge, seen := range requiredCalls {
		if !seen {
			Exitf("ownership: missing scheduler call from %s to %s", ldr.SymName(edge[0]), ldr.SymName(edge[1]))
		}
	}

	// A fixed worker stack can come from an inaccessible reservation.
	// Require both halves of its lifecycle, including partial runs
	// left behind by cancellation or a failed reservation.
	if large && (clears != 1 || reuses != 1 || pops != 1 || scrubs != 1) {
		Exitf("ownership: incomplete or duplicate worker stack reuse")
	}
	if large && (takes != 1 || retirements != 1 || retryFlushes != 1 || rangeFlushes != 1 || handoff && schedulerFlushes != 2) {
		Exitf("ownership: incomplete or duplicate worker stack management")
	}
	if handoff && (waitRemoves != 1 || waitPuts != wantWaitCalls || waitTakes != wantWaitCalls) {
		Exitf("ownership: incomplete native channel wait queue calls")
	}
	if handoff && yield != 0 && ldr.AttrReachable(yield) && yieldParks != 2 {
		Exitf("ownership: incomplete loop suspension")
	}
	if handoff && quantum != 0 && ldr.AttrReachable(quantum) && quantumParks != 1 {
		Exitf("ownership: incomplete compute quantum suspension")
	}
	timers.finish()
	if handoff && pollWakes != 1 {
		Exitf("ownership: invalid descriptor readiness transition")
	}
	if handoff && (timerWakes != 1 || sleep != 0 && ldr.AttrReachable(sleep) && timerParks != 2) {
		Exitf("ownership: incomplete timer suspension or wakeup")
	}
	globals.checkRecords(ldr)
	files.finish()
	cpu.finish()
	tables.finish()
	if unsupported != 0 {
		Exitf("ownership: generated code requires unsupported function %s", ldr.SymName(unsupported))
	}
	if handoff {
		if spawnCalls > len(workers) || adapterCalls != 1 {
			Exitf("ownership: inconsistent worker launches and adapter calls")
		}
		for _, worker := range workers {
			ctxt.checkOwnershipGoroutine(worker, "worker", globals)
		}
		// Package initialization must finish before the first launch.
		// A call back into main could replay the initializer list with
		// workers already reading published values. Check this separately
		// from the stack bound, which can admit some recursive calls.
		if reentry != 0 {
			Exitf("ownership: %s may not reenter main.main in a worker program", ldr.SymName(reentry))
		}
		if mainCalls != 1 {
			Exitf("ownership: worker program requires one main entry")
		}
		ctxt.checkOwnershipGoroutine(main, "main", globals)
		// PollFiles and its helpers are part of every scheduler. Only the
		// syscall entry points can introduce a descriptor wait. Channel
		// registrations enter through SelectionSlot independently.
		var mask uintptr
		for _, use := range []struct {
			entry loader.Sym
			bit   uintptr
		}{
			{lookup("SelectionSlot"), ownershipabi.WorkerSelect},
			{selectWait, ownershipabi.WorkerMasks},
			{epollWait, ownershipabi.WorkerEpoll},
			{pollWait, ownershipabi.WorkerEpoll},
		} {
			if use.entry != 0 && ldr.AttrReachable(use.entry) {
				mask |= use.bit
			}
		}
		ctxt.setOwnershipTable(features, "worker feature", []uint64{uint64(ownershipabi.WorkerAll)}, []int{int(mask)})
	}
}

// A generic worker can receive a read-only dictionary of type descriptors.
// The reader also reserves zero words for unused itab slots. Reject
// references to mutable data, functions and nested dictionaries.
func (ctxt *Link) ownershipWorkerDictionary(r loader.Reloc) bool {
	ldr := ctxt.loader
	d := r.Sym()
	if r.Type() != objabi.R_PCREL || r.Add() != 0 || r.Siz() != 4 || !ldr.SymType(d).IsRODATA() ||
		!strings.Contains(ldr.SymName(d), "."+objabi.GlobalDictPrefix+".") {
		return false
	}
	word := int64(ctxt.Arch.PtrSize)
	if ldr.SymSize(d)%word != 0 {
		return false
	}
	for _, b := range ldr.Data(d) {
		if b != 0 {
			return false
		}
	}
	rs := ldr.Relocs(d)
	var end int64
	for i := 0; i < rs.Count(); i++ {
		ref := rs.At(i)
		t := ref.Sym()
		if t == 0 || !ldr.IsGoType(t) || !ldr.SymType(t).IsRODATA() || ref.Add() != 0 {
			return false
		}
		if ref.Type() == objabi.R_USEIFACE && ref.Siz() == 0 {
			continue
		}
		off := int64(ref.Off())
		if ref.Type() != objabi.R_ADDR || int64(ref.Siz()) != word || off < end || off%word != 0 {
			return false
		}
		end = off + word
	}
	return end != 0 && end <= ldr.SymSize(d)
}

// Recover every direct worker before checking incoming edges. The adapter
// borrows no storage and cannot own any payload at a suspension.
func (ctxt *Link) ownershipWorkerTargets(adapter, main, shared, record, workerID, childArg, fatal loader.Sym) []loader.Sym {
	ldr := ctxt.loader
	var workers []loader.Sym
	float32Value := ldr.Lookup("runtime.ownershipFloat32Value", sym.SymVerABIInternal)
	float64Value := ldr.Lookup("runtime.ownershipFloat64Value", sym.SymVerABIInternal)
	var handles, ids, words, floats int
	if adapter == 0 || !ldr.AttrReachable(adapter) || !ldr.SymType(adapter).IsText() {
		Exitf("ownership: missing live worker adapter")
	}
	rs := ldr.Relocs(adapter)
	for i := 0; i < rs.Count(); i++ {
		r := rs.At(i)
		target := r.Sym()
		if target == 0 {
			continue
		}
		kind := ldr.SymType(target)
		refs := ldr.Relocs(target)
		switch {
		case kind.IsText():
			if !ctxt.ownershipCall(adapter, r) {
				Exitf("ownership: worker adapter requires a direct call")
			}
			switch target {
			case shared:
				handles++
				continue
			case float32Value, float64Value:
				floats++
				if floats > words {
					Exitf("ownership: invalid child floating-point snapshot")
				}
				continue
			case childArg:
				words++
				if ids != 1 {
					Exitf("ownership: invalid child snapshot")
				}
				continue
			case workerID:
				ids++
				continue
			case fatal:
				continue
			}
			unit := ldr.SymUnit(target)
			if target == main || target == adapter || unit == nil || !unit.Lib.Ownership ||
				ldr.IsFromAssembly(target) || ldr.SymVersion(target) != sym.SymVerABIInternal {
				Exitf("ownership: invalid worker adapter call to %s", ldr.SymName(target))
			}
			// The adapter constructs every handle immediately before its
			// direct call. Require the checked arity at each entry.
			fi := ldr.FuncInfo(target)
			// No handle is ambiguous with an ordinary function. Require
			// independent evidence that this is a launch-only entry.
			var valueWorker uint8
			if handles == 0 {
				valueWorker = 1
			}
			if !fi.Valid() || fi.OwnershipValueWorker() != valueWorker || handles > ownershipabi.MaxWorkerChannels ||
				int((fi.FuncFlag()&ownershipabi.WorkerChannelMask)/ownershipabi.WorkerChannelUnit) != handles {
				Exitf("ownership: inconsistent shared channel arguments for %s", ldr.SymName(target))
			}
			// A scalar consumes at least one byte in the target ABI.
			// The adapter proof binds each read to its precise parameter,
			// and the runtime also checks the full arity at every read.
			if words != 0 && words > fi.Args()-handles*ctxt.Arch.PtrSize {
				Exitf("ownership: oversized child snapshot for %s", ldr.SymName(target))
			}
			handles, words, floats = 0, 0, 0
			workers = append(workers, target)
		case target == record:
			if (kind != sym.SNOPTRBSS && !kind.IsNOPTRDATA()) || refs.Count() != 0 {
				Exitf("ownership: worker capture record must contain only scalars")
			}
		case kind.IsRODATA() && refs.Count() == 0:
			// A scalar constant cannot carry a reference into either stack.
		case ctxt.ownershipWorkerDictionary(r):
			// Static type descriptors for a checked instantiation.
		default:
			Exitf("ownership: worker adapter references unsupported data %s", ldr.SymName(target))
		}
	}
	// The adapter contains one target per source site. Several joined
	// groups may reuse the same physical set of worker slots.
	if len(workers) == 0 || handles != 0 || words != 0 ||
		(ids > 1 || len(workers) > 1 && ids != 1) {
		Exitf("ownership: inconsistent worker adapter handles or dispatch")
	}
	return workers
}

// Each G must return or reach a rendezvous in finite time so that it
// cannot starve a runnable peer. A suspended worker can also be
// cancelled when main returns. A helper that sleeps must propagate
// cancellation to the root. Each frame drops its own outstanding owners.
// Workers cannot reach unguarded mutable state or unsafe imports. The only
// mutable capture record contains scalar fields and has pinned callers.
func (ctxt *Link) checkOwnershipGoroutine(root loader.Sym, role string, globals ownershipGlobals) {
	ldr := ctxt.loader
	seen := map[loader.Sym]bool{root: true}
	todo := []loader.Sym{root}
	for len(todo) != 0 {
		fn := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		info := ldr.FuncInfo(fn)
		if !info.Valid() || info.FuncFlag()&ownershipabi.FuncFlagUnbounded != 0 {
			Exitf("ownership: %s reaches potentially unbounded function %s", role, ldr.SymName(fn))
		}
		if role == "worker" && info.FuncFlag()&ownershipabi.FuncFlagGlobal != 0 && !globals.published(fn) {
			Exitf("ownership: worker reaches package state in %s", ldr.SymName(fn))
		}
		rs := ldr.Relocs(fn)
		for i := 0; i < rs.Count(); i++ {
			target := rs.At(i).Sym()
			if target == 0 || seen[target] || !ldr.SymType(target).IsText() {
				continue
			}
			seen[target] = true
			unit := ldr.SymUnit(target)
			if unit != nil && unit.Lib.Ownership {
				if role == "worker" && ldr.SymName(target) == "main.main" {
					Exitf("ownership: worker may not call main.main")
				}
				todo = append(todo, target)
				continue
			}
			name := ldr.SymName(target)
			if role != "worker" || ownershipWorkerLeaf(name) || ownershipMapEntry(name) || ownershipStringEntryPoint(name) {
				continue
			}
			if ownershipFileEntry(name) != nil || name == "runtime.ownershipErrnoText" {
				// Checked descriptor wrappers retain the caller's frame until return.
				continue
			}
			switch name {
			case "runtime.ownershipSigpipe":
				// The file path audit requires a direct call from os.raiseSigpipe.
			case "runtime.ownershipPollWait", "runtime.ownershipPollNotify", "runtime.ownershipPollTicket", "runtime.ownershipStandardPollable":
				// Only the checked internal/poll wrappers can reach these scalar operations.
			case "runtime.ownershipMutexLock", "runtime.ownershipMutexUnlock",
				"runtime.ownershipRWMutexLock", "runtime.ownershipRWMutexUnlock",
				"runtime.ownershipRWMutexRLock", "runtime.ownershipRWMutexRUnlock":
				// The compiler forbids suspension in a critical section.
			case "runtime.ownershipReadTime", "runtime.ownershipNow":
				// Private clock reads use only the calling worker's stack.
			case "runtime.ownershipYield", "runtime.ownershipQuantum", "runtime.ownershipSleep", "runtime.ownershipDeadline", "runtime.ownershipLocalCause", "runtime.ownershipSignalCause", "runtime.ownershipChildCause", "runtime.ownershipTimerClaim", "runtime.ownershipTimerWait", "runtime.ownershipChildLoop", "runtime.ownershipSpawnChild", "runtime.ownershipJoinChildren", "runtime.ownershipCompute", "runtime.ownershipStackCheck", "runtime.ownershipClose", "runtime.ownershipReceive", "runtime.ownershipChanReady", "runtime.ownershipChoose", "runtime.ownershipRegister", "runtime.ownershipAwait", "runtime.ownershipChanInfo", "runtime.ownershipWorkerExchange", "runtime.ownershipWorkerExchangePointer", "runtime.ownershipDrainPointer", "runtime.ownershipSendSlice", "runtime.ownershipOfferSlice", "runtime.ownershipReceiveSlice", "runtime.ownershipAlloc", "runtime.ownershipFree", "runtime.ownershipReturnSlice", "runtime.ownershipMoveSlice", "runtime.ownershipMakeSlice", "runtime.ownershipCloneSlice", "runtime.ownershipReplacePointer", "runtime.ownershipSwapPointers", "runtime.ownershipTakePointer", "runtime.ownershipDropPointers", "runtime.ownershipDropRows", "runtime.ownershipAppendSlice", "runtime.ownershipGrowSlice":
				// Compiler-generated operations on the worker's own storage.
			default:
				Exitf("ownership: worker reaches unsupported operation %s from %s", name, ldr.SymName(fn))
			}
		}
	}
}

// These runtime leaves retain no checked storage. Type dictionaries may
// introduce an equality leaf even when the function handles only scalars.
func ownershipWorkerLeaf(name string) bool {
	switch name {
	case "runtime.ownershipPrintLock", "runtime.ownershipPrintUnlock",
		"runtime.ownershipWrite", "runtime.ownershipWriteln", "runtime.ownershipWriteInt", "runtime.ownershipWriteBool",
		"syscall.Exit", "runtime.ownershipFatal", "runtime.memmove", "runtime.memclrNoHeapPointers",
		"runtime.cmpstring", "runtime.memequal", "runtime.decoderune", "runtime.ownershipStringEqual",
		"runtime.ownershipFloat32Bits", "runtime.ownershipFloat32Value", "runtime.ownershipFloat64Bits", "runtime.ownershipFloat64Value",
		"runtime.f32equal", "runtime.f64equal", "runtime.c64equal", "runtime.c128equal", "runtime.memequal0", "runtime.memequal8", "runtime.memequal16", "runtime.memequal32", "runtime.memequal64", "runtime.memequal128":
		return true
	}
	return false
}

func ownershipUserStacks() bool {
	return *flagEntrySymbol == ownershipStackEntry || *flagEntrySymbol == ownershipHandoffEntry
}

// The amd64 assembler emits a private read-only jump table for a
// dense switch, including the dispatch after a wide select. Each slot
// names an interior PC in main, never the function entry. Validate the
// storage and offset as well as the compiler's file-local symbol.
func (ctxt *Link) ownershipMainJump(table loader.Sym, r loader.Reloc, index int) bool {
	ldr := ctxt.loader
	main := r.Sym()
	word := ctxt.Arch.PtrSize
	entries := ldr.Relocs(table)
	return r.Type() == objabi.R_ADDR && int(r.Siz()) == word && int(r.Off()) == index*word &&
		r.Add() > 0 && r.Add() < ldr.SymSize(main) &&
		ldr.IsFileLocal(table) && ldr.SymType(table).IsRODATA() &&
		ldr.SymUnit(table) == ldr.SymUnit(main) &&
		ldr.SymSize(table) == int64(entries.Count()*word) &&
		strings.HasPrefix(ldr.SymName(table), ldr.SymName(main)+".jump")
}

// A saved continuation needs a hardware-pushed return PC. On amd64 both
// CALL rel32 and JMP rel32 may carry R_CALL; only E8 is a near CALL.
func (ctxt *Link) ownershipCall(s loader.Sym, r loader.Reloc) bool {
	off := int(r.Off())
	code := ctxt.loader.Data(s)
	return r.Type() == objabi.R_CALL && r.Add() == 0 && r.Siz() == 4 &&
		off >= 1 && off <= len(code)-4 && code[off-1] == 0xe8
}

// These helpers operate on private map storage. Only the runtime map operations
// and their own direct calls may reach them, including after partial inlining.
// Pointer map entries may use only the matching scalar index. Keep the
// call graph closed even if a runtime helper survives inlining.
func ownershipIndexCall(from, to string) bool {
	// A merge can only read the source cursor and update the destination.
	if from == "runtime.ownershipIntMapCopy" {
		return to == "runtime.ownershipIntMapNext" || to == "runtime.ownershipIntMapStore"
	}
	for _, kind := range []string{"Int", "String"} {
		index := "runtime.ownership" + kind + "Map"
		owner := "runtime.ownership" + kind + "PointerMap"
		switch from {
		case owner + "Pin":
			return to == index+"Load"
		case owner + "Load":
			return to == index+"Load" || to == "runtime.ownershipPointerMapValue"
		case owner + "Store":
			return to == index+"Load" || to == index+"Store"
		case owner + "Delete":
			return to == index+"Load" || to == index+"Delete"
		case owner + "Clear":
			return to == index+"Clear"
		}
	}
	return false
}

func ownershipStringEntryPoint(name string) bool {
	switch name {
	case "runtime.ownershipConcat", "runtime.ownershipBytesString", "runtime.ownershipRunesString", "runtime.ownershipTakeString", "runtime.ownershipFreeString", "runtime.ownershipStoreString", "runtime.ownershipFreeList":
		return true
	}
	return false
}

func ownershipMapEntry(name string) bool {
	switch name {
	case "runtime.ownershipPointerMapValue",
		"runtime.ownershipIntPointerMapPin", "runtime.ownershipIntPointerMapLoad", "runtime.ownershipIntPointerMapStore", "runtime.ownershipIntPointerMapDelete", "runtime.ownershipIntPointerMapClear",
		"runtime.ownershipStringPointerMapPin", "runtime.ownershipStringPointerMapLoad", "runtime.ownershipStringPointerMapStore", "runtime.ownershipStringPointerMapDelete", "runtime.ownershipStringPointerMapClear",
		"runtime.ownershipIntMapLoad", "runtime.ownershipIntMapNext", "runtime.ownershipIntMapStore", "runtime.ownershipIntMapDelete", "runtime.ownershipIntMapClear", "runtime.ownershipIntMapCopy",
		"runtime.ownershipStringMapLoad", "runtime.ownershipStringMapNext", "runtime.ownershipStringMapStore", "runtime.ownershipStringMapAdd", "runtime.ownershipStringMapDelete", "runtime.ownershipStringMapClear":
		return true
	}
	return false
}

func ownershipPrivateMapText(name string) bool {
	switch name {
	case "runtime.(*ownershipPointerSlot).pin", "runtime.(*ownershipPointerSlot).load", "runtime.(*ownershipPointerSlot).store", "runtime.(*ownershipPointerSlot).release",
		"runtime.(*ownershipPointerMap).slot", "runtime.(*ownershipPointerMap).grow", "runtime.(*ownershipPointerMap).insert",
		"runtime.(*ownershipPointerMap).replace", "runtime.(*ownershipPointerMap).remove", "runtime.(*ownershipPointerMap).clear",
		"runtime.ownershipStringHash", "runtime.(*ownershipStringEntry).equal", "runtime.(*ownershipStringEntry).dropKey", "runtime.(*ownershipStringMap).entry",
		"runtime.(*ownershipStringMap).find", "runtime.(*ownershipStringMap).slot", "runtime.(*ownershipStringMap).grow",
		"runtime.ownershipIntMapMix", "runtime.ownershipIntMapUnmix", "runtime.ownershipIntMapBytes", "runtime.(*ownershipIntMap).find", "runtime.(*ownershipIntMap).entry",
		"runtime.(*ownershipIntMap).grow", "runtime.(*ownershipMapNode).child", "runtime.(*ownershipMapTree).node",
		"runtime.(*ownershipMapTree).leaf", "runtime.(*ownershipMapTree).insert",
		"runtime.(*ownershipMapTree).take", "runtime.(*ownershipMapTree).release", "runtime.(*ownershipMapTree).split",
		"runtime.(*ownershipMapTree).bucketAt", "runtime.(*ownershipMapTree).bucket":
		return true
	}
	return false
}

func (ctxt *Link) ownershipTextOK(s loader.Sym) bool {
	ldr := ctxt.loader
	// Linker updates can materialize object symbols in external payloads.
	// SymUnit follows their original object, irrespective of representation.
	unit := ldr.SymUnit(s)
	if unit == nil {
		return false
	}
	if unit.Lib.Ownership {
		// Preload checked every byte and declaration before resolving
		// symbols. Only the ABI0 entries can originate in assembly.
		return !ldr.IsFromAssembly(s) || unit.Lib.OwnershipAssembly != nil && ldr.SymVersion(s) == sym.SymVerABI0
	}
	if unit.Lib.Pkg == "internal/cpu" {
		return ownershipCPUText(ldr, s)
	}
	// These upstream amd64 leaf routines read the two byte ranges and
	// retain neither pointer. Startup probes optional vector support
	// before making the first call into checked code.
	if unit.Lib.Pkg == "internal/bytealg" && ldr.IsFromAssembly(s) {
		switch ldr.SymName(s) {
		case "runtime.cmpstring", "runtime.memequal", "runtime.memequal_varlen":
			return ldr.SymVersion(s) == sym.SymVerABIInternal
		case "cmpbody", "memeqbody":
			return ldr.IsFileLocal(s)
		}
	}
	if unit.Lib.Pkg != "runtime" {
		return false
	}
	if ownershipMapEntry(ldr.SymName(s)) || ownershipPrivateMapText(ldr.SymName(s)) || ownershipStringEntryPoint(ldr.SymName(s)) {
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	}
	name := ldr.SymName(s)
	// The Sys prefix alone cannot distinguish SysinfoFD from a
	// kernel entry. Direct queries must pass the leaf audit below.
	if fd := ownershipFileEntry(name); fd != nil && fd.Result != objabi.FDRawInt {
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	}
	if op, ok := strings.CutPrefix(name, "runtime.ownershipSys"); ok {
		relocs := ldr.Relocs(s)
		return ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal && relocs.Count() == 0 &&
			ownershipFileLeafAMD64(op, ldr.Data(s))
	}
	switch ldr.SymName(s) {
	case "runtime.sigreturn__sigaction":
		relocs := ldr.Relocs(s)
		return *flagEntrySymbol == ownershipHandoffEntry && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABI0 && relocs.Count() == 0 &&
			string(ldr.Data(s)) == "\x48\xc7\xc0\x0f\x00\x00\x00\x0f\x05\xcd\x03"
	case "runtime.ownershipPollSubmit", "runtime.ownershipInitPollWake", "runtime.ownershipWaitMixed", "runtime.ownershipWaitDeadline", "runtime.ownershipPollGroup", "runtime.ownershipPollProject", "runtime.ownershipPollMatch", "runtime.ownershipPollIndex", "runtime.ownershipPollBuffer", "runtime.ownershipQueuePoll", "runtime.ownershipPollFiles", "runtime.ownershipYield", "runtime.ownershipQuantum", "runtime.ownershipSleep", "runtime.ownershipSetTimer", "runtime.ownershipTimerSlot", "runtime.ownershipTimerCell", "runtime.ownershipTimerUp", "runtime.ownershipPopTimer", "runtime.ownershipWakeTimers":
		return *flagEntrySymbol == ownershipHandoffEntry && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipReadTime", "runtime.ownershipDeadline", "runtime.ownershipLocalCause", "runtime.ownershipNow", "runtime.ownershipWaitUntil", "runtime.ownershipDelay":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipInitCPU", "runtime.ownershipCPUOptions",
		"runtime.ownershipInitArgs", "runtime.ownershipReleaseArgs", "runtime.ownershipStartTable", "runtime.ownershipDropTable",
		"runtime.ownershipEnvSize", "runtime.ownershipStandardPollable", "runtime.ownershipTestArgs", "runtime.ownershipTestFail":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipWall", "runtime.ownershipClock", "runtime.ownershipClockSleep":
		relocs := ldr.Relocs(s)
		return ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal && relocs.Count() == 0 && ownershipClockLeafAMD64(name, ldr.Data(s))
	case "runtime.ownershipPollTicket", "runtime.ownershipPollWait", "runtime.ownershipPollNotify", "runtime.ownershipPollMode", "runtime.ownershipCopySets", "runtime.ownershipPollMasks", "runtime.ownershipPollSlot", "runtime.ownershipSocketAddress", "runtime.ownershipWaitFile", "runtime.ownershipImmediateFile", "runtime.ownershipWaitPoll", "runtime.ownershipEndFile", "runtime.ownershipFileResult", "runtime.ownershipErrnoText", "runtime.ownershipIgnorePipe", "runtime.ownershipSigpipe":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.memclrNoHeapPointers":
		// The stock amd64 leaf reads only the CPU feature table.
		rs := ldr.Relocs(s)
		for i := 0; i < rs.Count(); i++ {
			r := rs.At(i)
			if r.Type() != objabi.R_PCREL || ldr.SymName(r.Sym()) != "internal/cpu.X86" {
				return false
			}
		}
		return ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.decoderune", "runtime.ownershipUTF8", "runtime.f32equal", "runtime.f64equal", "runtime.c64equal", "runtime.c128equal",
		"runtime.ownershipFloat32Bits", "runtime.ownershipFloat32Value", "runtime.ownershipFloat64Bits", "runtime.ownershipFloat64Value":
		// reflectdata also uses c64equal and c128equal for pairs
		// of adjacent floats. Like the UTF-8 helpers and conversions,
		// these must be leaves with no references to code or data.
		relocs := ldr.Relocs(s)
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal && relocs.Count() == 0
	case "runtime.ownershipRunInits", "runtime.(*ownershipBitmap).load", "runtime.(*ownershipBitmap).update", "runtime.ownershipClaim", "runtime.ownershipClaimCell", "runtime.ownershipRetireCell", "runtime.ownershipClaimSpan", "runtime.ownershipTransferStorage", "runtime.ownershipReturnSlice", "runtime.ownershipMoveSlice", "runtime.ownershipMakeSlice", "runtime.ownershipCloneSlice", "runtime.ownershipReplacePointer", "runtime.ownershipSwapPointers", "runtime.ownershipTakePointer", "runtime.ownershipDropPointers", "runtime.ownershipDropRows", "runtime.ownershipAppendSlice", "runtime.ownershipGrowSlice", "runtime.ownershipRoundSlice", "runtime.ownershipSliceBytes", "runtime.ownershipSliceCount", "runtime.ownershipCheckSlice", "runtime.ownershipSliceSize", "runtime.nextslicecap":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipStartMain", "runtime.ownershipStartWorker", "runtime.ownershipWorkerTrampoline", "runtime.ownershipFork", "runtime.ownershipJoin":
		return *flagEntrySymbol == ownershipHandoffEntry && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipReserveChannels", "runtime.ownershipReleaseChannels", "runtime.ownershipFindChannel", "runtime.ownershipChannelAt",
		"runtime.ownershipCycleStacks", "runtime.ownershipBufferInit", "runtime.ownershipRetireRing", "runtime.ownershipBufferRelease", "runtime.ownershipBufferSlot", "runtime.ownershipTryBuffer", "runtime.ownershipTryCount", "runtime.ownershipTransfer",
		"runtime.ownershipStartThread", "runtime.ownershipStopThread", "runtime.ownershipStartFile", "runtime.ownershipTakeThread", "runtime.ownershipReleaseThread", "runtime.ownershipFinishFile", "runtime.ownershipCollectFiles",
		"runtime.ownershipSubmit", "runtime.ownershipFileReady", "runtime.ownershipRecallFile", "runtime.ownershipBorrowFile", "runtime.ownershipReofferFile", "runtime.ownershipContinueFile", "runtime.ownershipServe", "runtime.ownershipStopThreads", "runtime.ownershipTrimThreads", "runtime.ownershipTrimFiles", "runtime.ownershipWaitThread", "runtime.ownershipSignalThread",
		"runtime.ownershipChildLoop", "runtime.ownershipSpawnChild", "runtime.ownershipJoinChildren", "runtime.ownershipCompute", "runtime.ownershipRegisterChild", "runtime.ownershipRetireChild", "runtime.ownershipTryParallel", "runtime.ownershipLookupChannel", "runtime.ownershipCaller", "runtime.ownershipClose", "runtime.ownershipTimerClaim", "runtime.ownershipTimerWait", "runtime.ownershipSignalLink", "runtime.ownershipSignalDeadline", "runtime.ownershipChildCause", "runtime.ownershipSignalCause", "runtime.ownershipReceive", "runtime.ownershipSchedule", "runtime.ownershipShutdown", "runtime.ownershipWorkerID", "runtime.ownershipChildArg", "runtime.ownershipChanReady", "runtime.ownershipChoose", "runtime.ownershipRegister", "runtime.ownershipAwait", "runtime.ownershipChanInfo", "runtime.ownershipSpawn", "runtime.ownershipReady", "runtime.ownershipSharedChan", "runtime.ownershipExchange", "runtime.ownershipWorkerExchange", "runtime.ownershipExchangeCore",
		"runtime.ownershipExchangePointer", "runtime.ownershipWorkerExchangePointer", "runtime.ownershipDrainPointer", "runtime.ownershipExchangePointerCore",
		"runtime.ownershipSendSlice", "runtime.ownershipOfferSlice", "runtime.ownershipReceiveSlice", "runtime.ownershipOpenMessage", "runtime.ownershipCheckSliceChannel":
		return *flagEntrySymbol == ownershipHandoffEntry && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.(*ownershipSelection).clearOffers", "runtime.ownershipSelectPut", "runtime.ownershipUnselect", "runtime.ownershipIndexSelect", "runtime.ownershipSelectionSlot", "runtime.ownershipFindSelector", "runtime.ownershipClaimSelection", "runtime.ownershipSelectPeer", "runtime.ownershipWaitMatch", "runtime.ownershipWaitCancel", "runtime.ownershipWaitPut", "runtime.ownershipWaitTake", "runtime.ownershipWaitRemove":
		return *flagEntrySymbol == ownershipHandoffEntry && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipComputeLimit", "runtime.ownershipMaxProcs",
		"runtime.ownershipShrinkStack", "runtime.ownershipStackRetain", "runtime.ownershipNext", "runtime.ownershipSelectorLinks", "runtime.ownershipGrowWorkers", "runtime.ownershipWaitOwner", "runtime.ownershipDropArgs", "runtime.ownershipRecycleWorker", "runtime.ownershipReleaseWorkers":
		return *flagEntrySymbol == ownershipHandoffEntry && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipTake":
		return *flagEntrySymbol == ownershipHandoffEntry && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipPublish", "runtime.runqget", "runtime.runqputbatch":
		return *flagEntrySymbol == ownershipHandoffEntry && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipRunMain":
		return *flagEntrySymbol == ownershipStackEntry && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipPark":
		return ctxt.ownershipCanPark() && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipDispatch", "runtime.ownershipMainTrampoline", "runtime.ownershipProtectStack", "runtime.ownershipOpenStack", "runtime.ownershipReserveStack":
		return ownershipUserStacks() && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipWorkerAt", "runtime.ownershipSelectionAt", "runtime.ownershipScratchAt":
		// Serial polling wrappers also contain the dormant poll slot
		// lookup. The caller audit keeps the worker directory private.
		return ctxt.ownershipCanPark() && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipClearFixedStack", "runtime.(*ownershipStackRun).popRetired",
		"runtime.ownershipTakeFixedStack", "runtime.ownershipRetireFixedStack", "runtime.ownershipFlushStacks", "runtime.(*ownershipStackRange).extend",
		"runtime.ownershipStackAlloc", "runtime.ownershipStackFree", "runtime.ownershipStackCheck", "runtime.ownershipStackTarget", "runtime.ownershipStackGuard", "runtime.ownershipStackLimit":
		return ownershipUserStacks() && !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipMutexLock", "runtime.ownershipMutexUnlock",
		"runtime.ownershipRWMutexLock", "runtime.ownershipRWMutexUnlock",
		"runtime.ownershipRWMutexRLock", "runtime.ownershipRWMutexRUnlock":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.ownershipRWMutexWait", "runtime.ownershipRWMutexWake":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.madvise", "runtime.sched_getaffinity":
		relocs := ldr.Relocs(s)
		return *flagEntrySymbol == ownershipHandoffEntry && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABI0 && relocs.Count() == 0
	case "syscall.Exit":
		return !ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.exit":
		// Upstream ABI0 leaf: load the status from the first slot and
		// invoke Linux exit_group. Never accept per-thread exit here.
		rs := ldr.Relocs(s)
		return ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABI0 && rs.Count() == 0 &&
			string(ldr.Data(s)) == "\x8b\x7c\x24\x08\xb8\xe7\x00\x00\x00\x0f\x05\xc3"
	case "runtime.futex", "runtime.procyieldAsm", "runtime.rt_sigaction":
		relocs := ldr.Relocs(s)
		return ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABI0 && relocs.Count() == 0
	case "runtime.gogo":
		return ctxt.ownershipCanPark() && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABI0
	case "gogo":
		return ctxt.ownershipCanPark() && ctxt.ownershipGogoBody(s)
	case "runtime.ownershipCheckCPU":
		return buildcfg.GOAMD64 > 1 && ldr.IsFromAssembly(s) && ldr.SymVersion(s) == sym.SymVerABIInternal
	case "runtime.settls":
		// The bootstrap uses the assembly ABI0 leaf directly, before TLS
		// is available. An ABI wrapper cannot be used at this point.
		relocs := ldr.Relocs(s)
		return ldr.SymVersion(s) == sym.SymVerABI0 && ldr.IsFromAssembly(s) && relocs.Count() == 0
	case *flagEntrySymbol, "runtime.ownershipAlloc", "runtime.ownershipFree",
		"runtime.ownershipResize", "runtime.ownershipMap", "runtime.ownershipUnmap":
		return true
	}
	return ownershipWorkerLeaf(ldr.SymName(s))
}

// The admitted upstream 1.27.5 amd64/v1 leaves have no relocations, so
// the checked text bytes also identify every memory access and branch.
func (ctxt *Link) checkOwnershipQueueLeaf(s loader.Sym, kind, hash string) {
	ldr := ctxt.loader
	if s == 0 || !ldr.AttrReachable(s) {
		Exitf("ownership: missing native %s queue entry", kind)
	}
	info := ldr.FuncInfo(s)
	relocs := ldr.Relocs(s)
	unit := ldr.SymUnit(s)
	if unit == nil || unit.Lib.Pkg != "runtime" || ldr.IsFromAssembly(s) || !info.Valid() ||
		info.Locals() != 0 || !ldr.IsNoSplit(s) || relocs.Count() != 0 ||
		fmt.Sprintf("%x", sha256.Sum256(ldr.Data(s))) != hash {
		Exitf("ownership: unverified native %s queue entry %s", kind, ldr.SymName(s))
	}
}

// Check the compiled specialization and the stock methods whose inlined
// field accesses it contains. Only dequeue may include the select CAS.
func (ctxt *Link) checkOwnershipWaitLeaf(s loader.Sym, method, hash string) {
	ctxt.checkOwnershipQueueLeaf(s, "channel wait", hash)
	ldr := ctxt.loader
	info := ldr.FuncInfo(s)
	info.Preload()
	want := []string{"runtime.ownershipWaitQueue", "runtime.(*waitq)." + method}
	if method == "dequeue" {
		want = append(want, "internal/runtime/atomic.(*Uint32).CompareAndSwap")
	}
	if int(info.NumInlTree()) != len(want) {
		Exitf("ownership: unverified native wait queue inline tree in %s", ldr.SymName(s))
	}
	for i, name := range want {
		call := info.InlTree(i)
		parent := int32(-1)
		if i == 2 {
			parent = 1
		}
		if call.Parent != parent || ldr.SymName(call.Func) != name {
			Exitf("ownership: unverified native wait queue inline call in %s", ldr.SymName(s))
		}
	}
}

// gogo's private assembly body is the only code permitted to restore SP.
// Only runtime.gogo can branch to it.
func (ctxt *Link) ownershipGogoBody(s loader.Sym) bool {
	ldr := ctxt.loader
	if !ldr.IsFileLocal(s) || ldr.SymName(s) != "gogo" || !ldr.IsFromAssembly(s) {
		return false
	}
	unit := ldr.SymUnit(s)
	return unit != nil && unit.Lib.Pkg == "runtime"
}

// All checked Go functions in the larger executable run below the main
// trampoline. The initialization runner calls checked code only on that
// same stack. Other runtime helpers retain the ordinary nosplit bound.
func (ctxt *Link) ownershipMainStackText(s loader.Sym) bool {
	ldr := ctxt.loader
	unit := ldr.SymUnit(s)
	return unit != nil && (unit.Lib.Ownership || s == ctxt.ownershipInitRunner ||
		unit.Lib.Pkg == "runtime" && (ldr.SymName(s) == "runtime.ownershipMainTrampoline" || ldr.SymName(s) == "runtime.ownershipWorkerTrampoline"))
}

// gogo switches stacks without a normal call edge. Account for the
// trampoline as a separate root and for the zero return PC below stack.hi.
// Compute independent reservations for main and for the worker adapter.
// The adapter's height already covers every possible worker body.
func (ctxt *Link) checkOwnershipStackHeights(sc *stackCheck, systemLimit int) {
	ldr := ctxt.loader
	for _, s := range ctxt.Textp {
		// loadfips puts two one-byte section markers among the functions.
		switch ldr.SymType(s) {
		case sym.STEXTFIPSSTART, sym.STEXTFIPSEND:
			continue
		}
		info := ldr.FuncInfo(s)
		if ldr.AttrExternal(s) || !info.Valid() || ldr.Pcsp(s) == 0 ||
			(info.FuncFlag()&abi.FuncFlagSPWrite != 0 && !ctxt.ownershipGogoBody(s)) {
			Exitf("ownership: cannot establish stack usage of %s", ldr.SymName(s))
		}
	}
	small := ctxt.loader.Lookup(ownershipEntry, sym.SymVerABI0)
	if *flagEntrySymbol == ownershipStackEntry && sc.check(small) <= systemLimit {
		ctxt.Errorf(small, "ownership: stack entry selection changed during linking")
		return
	}
	// The bootstrap decision used the uncut graph. Recompute heights
	// only after validating the recursive entry points on the final text.
	if guarded := ctxt.ownershipStackChecks(); len(guarded) != 0 {
		sc = newStackCheck(ctxt, false)
		sc.ownershipGuarded = guarded
	}
	heights := ownershipHeights{stackCheck: sc, large: make(map[loader.Sym]int)}
	userLimit := ownershipabi.MaxStackSize - sc.callSize
	var sizes [2]struct{ initial, step, limit int }
	var workerClear int
	for i, root := range [...]struct{ role, trampoline string }{{"main", "runtime.ownershipMainTrampoline"}, {"worker", "runtime.ownershipWorkerTrampoline"}} {
		if root.role == "worker" && *flagEntrySymbol != ownershipHandoffEntry {
			sizes[i].initial = sizes[0].initial
			continue
		}
		tramp := ldr.Lookup(root.trampoline, sym.SymVerABIInternal)
		height := heights.checkBound(tramp)
		if height > userLimit {
			if height == ownershipUnbounded {
				ctxt.Errorf(tramp, "ownership: unbounded call chain on %s stack", root.role)
			} else {
				ctxt.Errorf(tramp, "ownership: %d-byte call chain exceeds the %d-byte %s stack", height+sc.callSize, ownershipabi.MaxStackSize, root.role)
			}
			heights.reportOwnershipChain(tramp, userLimit)
			return
		}
		const page = ownershipabi.StackPageSize
		depth := height + sc.callSize
		reservation := (depth + page - 1) & -page
		sizes[i].initial = max(ownershipabi.StackSize, reservation)
		sizes[i].step, sizes[i].limit = heights.recursiveBudget(tramp, sizes[i].initial)
		// Use the full trampoline graph, including every launch target.
		// A recursive edge cuts the graph, so its depth cannot establish
		// a fixed bound on the bytes touched by an entire activation.
		if root.role == "worker" && sizes[i].step == 0 {
			// The reservation needs whole pages for mprotect.
			// A reused stack has the same fixed maximum depth on
			// every dispatch, including the initial return slot.
			const align = ownershipabi.StackClearAlign
			workerClear = (depth + align - 1) & -align
		}
	}
	for _, s := range ctxt.Textp {
		limit := systemLimit
		if ctxt.ownershipMainStackText(s) {
			limit = userLimit
		}
		if heights.checkBound(s) > limit {
			ctxt.Errorf(s, "ownership: call chain exceeds its %d-byte stack budget including the return address", limit+sc.callSize)
			heights.reportOwnershipChain(s, limit)
			return
		}
	}
	ctxt.setOwnershipStackSizes([7]int{
		sizes[0].initial, sizes[0].step, sizes[0].limit,
		sizes[1].initial, sizes[1].step, sizes[1].limit,
		workerClear,
	})
}

// The ordinary check stores heights in int16. Only recompute saturated
// entries, using the same PC/SP and relocation walk. A distinct in-progress
// sentinel keeps recursion separate from finite heights above 32 KiB.
type ownershipHeights struct {
	*stackCheck
	large map[loader.Sym]int
}

const ownershipUnbounded = 1 << 30

func (sc *ownershipHeights) checkBound(s loader.Sym) int {
	if s == 0 {
		return 0
	}
	h := sc.check(s)
	if h < int(stackCheckCycle) {
		return h
	}
	if size, ok := sc.large[s]; ok {
		return size
	}
	sc.large[s] = ownershipUnbounded
	// computeHeight retains the local high-water mark when no call
	// dominates it. Saturated callees give a lower bound for that test.
	height, edges := sc.computeHeight(s, true)
	for _, e := range edges {
		child := sc.checkBound(e.target)
		if e.growth < 0 || e.growth >= ownershipUnbounded-child {
			return ownershipUnbounded
		}
		height = max(height, child+e.growth)
	}
	sc.large[s] = height
	return height
}

// Only stacks that can reach a guarded entry need room to grow. Use the
// same call edges as the height check, including package initialization.
func (sc *ownershipHeights) recursiveBudget(root loader.Sym, initial int) (step, limit int) {
	if len(sc.ownershipGuarded) == 0 {
		return 0, 0
	}
	var frames uint64
	seen := map[loader.Sym]bool{root: true}
	work := []loader.Sym{root}
	for len(work) != 0 {
		s := work[len(work)-1]
		work = work[:len(work)-1]
		if guard := sc.ownershipGuarded[s]; guard != nil {
			step = max(step, sc.callSize+sc.checkBound(s))
			// Sum once per function, even for mutually recursive calls.
			// An absent bound keeps the full reservation for this root.
			if guard.frames == 0 {
				frames = ownershipabi.MaxStackGrowth
			} else {
				frames = min(ownershipabi.MaxStackGrowth, frames+guard.frames)
			}
			// computeHeight cuts these edges. Their targets may have
			// larger frames, so include each in this stack's budget.
			for _, next := range guard.next {
				if !seen[next] {
					seen[next] = true
					work = append(work, next)
				}
			}
		}
		_, edges := sc.computeHeight(s, true)
		for _, e := range edges {
			if e.target != 0 && !seen[e.target] {
				seen[e.target] = true
				work = append(work, e.target)
			}
		}
	}
	return step, ownershipGrowthLimit(initial, step, frames)
}

// The initial segment covers the path to the first check. Charge one
// full step per live frame, including the last check's lookahead. Both
// factors fit in 31 bits even when linking on a 32-bit host.
func ownershipGrowthLimit(initial, step int, frames uint64) int {
	if step == 0 {
		return 0
	}
	need := uint64(initial) + frames*uint64(step)
	limit := ownershipabi.MinStackGrowth
	for uint64(limit) < need && limit < ownershipabi.MaxStackGrowth {
		limit *= 2
	}
	return limit
}

// Publish the checked reservation only after the final call graph passes.
func (ctxt *Link) setOwnershipStackSizes(words [7]int) {
	const initial = ownershipabi.StackSize
	defaults := []uint64{initial, 0, 0, initial, 0, 0, initial}
	ctxt.setOwnershipTable(ctxt.loader.Lookup("runtime.ownershipStackSizes", 0), "stack reservation", defaults, words[:])
}

// Validate the runtime defaults as well as the size. For example,
// interchanging a growth step and a reservation would preserve the size.
// Seal each table so allocation and retirement always use the same layout.
func (ctxt *Link) setOwnershipTable(s loader.Sym, name string, defaults []uint64, words []int) {
	ldr := ctxt.loader
	ptr := ctxt.Arch.PtrSize
	if ptr != 8 || len(defaults) != len(words) || s == 0 || !ldr.AttrReachable(s) || ldr.SymType(s) != sym.SNOPTRDATA || ldr.SymUnit(s) == nil ||
		ldr.SymUnit(s).Lib.Pkg != "runtime" || ldr.SymSize(s) != int64(len(words)*ptr) || len(ldr.Data(s)) != len(words)*ptr {
		Exitf("ownership: invalid %s table", name)
	}
	if rs := ldr.Relocs(s); rs.Count() != 0 {
		Exitf("ownership: unexpected relocation in %s table", name)
	}
	for i, want := range defaults {
		if ctxt.Arch.ByteOrder.Uint64(ldr.Data(s)[i*ptr:]) != want {
			Exitf("ownership: invalid %s layout", name)
		}
	}
	sb := ldr.MakeSymbolUpdater(s)
	sb.MakeWritable()
	for i, size := range words {
		sb.SetUint(ctxt.Arch, int64(i*ptr), uint64(size))
	}
	sb.SetType(sym.SRODATA)
}

// Report one maximum-height chain. Reporting every route to a shared
// callee can produce exponentially many lines for an acyclic program.
func (sc *ownershipHeights) reportOwnershipChain(s loader.Sym, remaining int) {
	fmt.Println(sc.symName(s))
	seen := make(map[loader.Sym]bool)
	for s != 0 {
		if seen[s] {
			fmt.Println("    infinite cycle")
			return
		}
		seen[s] = true
		_, edges := sc.computeHeight(s, true)
		if len(edges) == 0 {
			break
		}
		var best stackCheckEdge
		maxHeight := -1
		for _, edge := range edges {
			if h := edge.growth + sc.checkBound(edge.target); h > maxHeight {
				best, maxHeight = edge, h
			}
		}
		remaining -= best.growth
		s = best.target
		if s == 0 {
			fmt.Printf("    grows %d bytes\n", best.growth)
		} else {
			fmt.Printf("    grows %d bytes, calls %s\n", best.growth, sc.symName(s))
		}
	}
	fmt.Printf("    %d bytes over limit\n", -remaining)
}

type ownershipGuard struct {
	frames uint64
	depth  int32
	next   []loader.Sym
}

// Check the machine instructions that allow a recursive edge to bypass
// the slow path. CMPQ SP, guard(R14) and JAE must form a pair, and the
// jump must land exactly after the near call. The amd64 assembler can
// insert one alignment NOP before a five-byte call at a 32-byte boundary.
// No other instructions are permitted between the branch and the call.
func ownershipStackGuard(code []byte, call int) bool {
	if call < 6 || call > len(code)-5 || code[call] != 0xe8 {
		return false
	}
	for n, pad := range [...]string{"", "\x90", "\x66\x90", "\x0f\x1f\x00", "\x0f\x1f\x40\x00", "\x0f\x1f\x44\x00\x00"} {
		i := call - n - 6
		if i < 0 || string(code[call-n:call]) != pad {
			continue
		}
		guard := [6]byte{0x49, 0x3b, 0x66, ownershipabi.RecursiveGuardOffset, 0x73, byte(5 + n)}
		if [6]byte(code[i:]) == guard {
			return true
		}
	}
	return false
}

// Identify checked entries before deciding which calls to cut. Each
// compiler-generated stack check must be the first call.
// Only direct transitions between checked entries receive a fresh budget.
func (ctxt *Link) ownershipStackChecks() map[loader.Sym]*ownershipGuard {
	ldr := ctxt.loader
	check := ldr.Lookup("runtime.ownershipStackCheck", sym.SymVerABIInternal)
	if check == 0 || !ldr.AttrReachable(check) {
		return nil
	}
	guarded := make(map[loader.Sym]*ownershipGuard)
	for _, s := range ctxt.Textp {
		unit := ldr.SymUnit(s)
		if unit == nil || !unit.Lib.Ownership {
			continue
		}
		rs := ldr.Relocs(s)
		var frames uint64
		called := false
		for i := 0; i < rs.Count(); i++ {
			r := rs.At(i)
			if r.Type() == objabi.R_OWNERSHIPDEPTH {
				if frames != 0 || r.Sym() != check || r.Weak() || r.Siz() != 0 || r.Add() <= 0 ||
					r.Add() > ownershipabi.MaxStackGrowth || r.Off() < 0 || int64(r.Off()) >= ldr.SymSize(s) {
					Exitf("ownership: invalid recursion depth in %s", ldr.SymName(s))
				}
				frames = uint64(r.Add())
				continue
			}
			if !r.Type().IsDirectCall() {
				continue
			}
			if r.Sym() == check {
				if called || !ctxt.ownershipCall(s, r) {
					Exitf("ownership: invalid stack check ordering in %s", ldr.SymName(s))
				}
				if !ownershipStackGuard(ldr.Data(s), int(r.Off())-1) {
					Exitf("ownership: invalid recursive stack guard in %s", ldr.SymName(s))
				}
				pcsp := obj.NewPCIter(uint32(ctxt.Arch.MinLC))
				pcsp.Init(ldr.Data(ldr.Pcsp(s)))
				depth := ownershipCallDepth(pcsp, r)
				if depth < 0 {
					Exitf("ownership: invalid stack check depth in %s", ldr.SymName(s))
				}
				guarded[s] = &ownershipGuard{depth: depth}
			}
			called = true
		}
		if frames != 0 {
			if guarded[s] == nil {
				Exitf("ownership: unguarded recursion depth in %s", ldr.SymName(s))
			}
			guarded[s].frames = frames
		}
	}
	for _, s := range ctxt.Textp {
		guard := guarded[s]
		if guard == nil {
			continue
		}
		pcsp := obj.NewPCIter(uint32(ctxt.Arch.MinLC))
		pcsp.Init(ldr.Data(ldr.Pcsp(s)))
		rs := ldr.Relocs(s)
		for i := 0; i < rs.Count(); i++ {
			r := rs.At(i)
			if !r.Type().IsDirectCall() || guarded[r.Sym()] == nil {
				continue
			}
			if !ctxt.ownershipCall(s, r) || ownershipCallDepth(pcsp, r) != guard.depth {
				Exitf("ownership: invalid recursive call in %s", ldr.SymName(s))
			}
			guard.next = append(guard.next, r.Sym())
		}
	}
	return guarded
}

// GetCallerSP measures the frame at the entry check. The next activation
// must start at that same depth, including when arguments spill to memory.
func ownershipCallDepth(pcsp *obj.PCIter, r loader.Reloc) int32 {
	pc := uint32(r.Off() - 1)
	for !pcsp.Done && pc >= pcsp.NextPC {
		pcsp.Next()
	}
	if pcsp.Done || pc < pcsp.PC || pc+5 > pcsp.NextPC {
		return -1
	}
	return pcsp.Value
}
