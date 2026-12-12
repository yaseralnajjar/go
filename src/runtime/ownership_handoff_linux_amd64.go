// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// One exchange can be outstanding per G. In particular a second send must
// not overwrite a value matched to a receiver that has yet to resume.
type ownershipWait struct {
	word  uint64
	state uint8
}

const (
	ownershipIdle = iota
	ownershipSending
	ownershipReceiving
	ownershipMatched
)

type ownershipChannel struct {
	main, worker ownershipWait
	pending      bool
}

var ownershipHandoff ownershipChannel
var ownershipWorkerG g

func ownershipStartMain()
func ownershipStartWorker()
func ownershipDispatch(gp *g)
func ownershipPark(status uint32)
func ownershipWrite(s string)

//go:nosplit
//go:noinline
func ownershipSharedChan() unsafe.Pointer { return unsafe.Pointer(&ownershipHandoff) }

//go:nosplit
//go:noinline
func ownershipSpawn() {
	if getg() != &ownershipMainG || ownershipHandoff.pending || ownershipWorkerG.stack.lo != 0 {
		ownershipFatal()
	}
	ownershipHandoff.pending = true
}

//go:nosplit
//go:nowritebarrierrec
func ownershipExchange(channel unsafe.Pointer, value uint64, sending bool) uint64 {
	if channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	own, peer := &ownershipHandoff.main, &ownershipHandoff.worker
	switch getg() {
	case &ownershipMainG:
	case &ownershipWorkerG:
		own, peer = peer, own
	default:
		ownershipFatal()
	}
	if own.state != ownershipIdle {
		ownershipFatal()
	}
	if sending && peer.state == ownershipReceiving {
		peer.word = value
		peer.state = ownershipMatched
		return 0
	}
	if !sending && peer.state == ownershipSending {
		peer.state = ownershipMatched
		return peer.word
	}
	own.state = ownershipReceiving
	if sending {
		own.state, own.word = ownershipSending, value
	}
	ownershipPark(_Grunnable)
	if own.state != ownershipMatched {
		ownershipFatal()
	}
	result := own.word
	*own = ownershipWait{}
	return result
}

// Only g0 changes another G's status. A matched peer may resume even if the
// matching G has since posted a second operation on the same channel.
//
//go:nosplit
//go:nowritebarrierrec
func ownershipUpdateStatus(gp *g, w *ownershipWait) uint32 {
	status := (*uint32)(unsafe.Pointer(&gp.atomicstatus))
	switch w.state {
	case ownershipSending, ownershipReceiving:
		*status = _Gwaiting
	case ownershipMatched:
		*status = _Grunnable
	}
	return *status
}

//go:nosplit
//go:nowritebarrierrec
func ownershipSchedule() {
	ownershipStartMain()
	for {
		if ownershipUpdateStatus(&ownershipMainG, &ownershipHandoff.main) == _Grunnable {
			ownershipDispatch(&ownershipMainG)
			continue
		}
		if *(*uint32)(unsafe.Pointer(&ownershipMainG.atomicstatus)) == _Gdead {
			break
		}
		if ownershipHandoff.pending {
			ownershipHandoff.pending = false
			ownershipStartWorker()
		}
		if ownershipUpdateStatus(&ownershipWorkerG, &ownershipHandoff.worker) == _Grunnable {
			ownershipDispatch(&ownershipWorkerG)
			if *(*uint32)(unsafe.Pointer(&ownershipWorkerG.atomicstatus)) == _Gdead {
				ownershipStackFree(&ownershipWorkerG)
			}
			continue
		}
		ownershipWrite("fatal error: all goroutines are asleep - deadlock!\n")
		ownershipFatal()
	}
	// Main's return ends the program. Worker stacks contain no owned heap
	// payloads, as verified across the worker's linked call graph.
	ownershipHandoff = ownershipChannel{}
	if ownershipWorkerG.stack.lo != 0 {
		ownershipWorkerG.sched.sp = 0
		ownershipWorkerG.sched.bp = 0
		*(*uint32)(unsafe.Pointer(&ownershipWorkerG.atomicstatus)) = _Gdead
		ownershipStackFree(&ownershipWorkerG)
	}
	ownershipStackFree(&ownershipMainG)
}
