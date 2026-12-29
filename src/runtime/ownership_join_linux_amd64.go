// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/atomic"
	"unsafe"
)

// Register the child before the scheduler can dispatch it. Store its
// root directly so no intermediate parent must stay alive for a join.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipRegisterChild(w, child *ownershipWorker) {
	root := w
	if w.treeRoot != 0 {
		root = ownershipWorkerAt(uint64(w.treeRoot) - 1)
		if root.goid != uint64(w.treeRoot) || root == w {
			ownershipFatal()
		}
	}
	if child.goid != 0 || child.treeRoot != 0 || root.treeRoot != 0 || root.goid == 0 ||
		root.descendants&^ownershipWaiting >= ownershipabi.MaxWorkerID {
		ownershipFatal()
	}
	// The P serializes registration and retirement, even
	// when a child registers more work after its parent returns.
	child.treeRoot = uint32(root.goid)
	root.descendants++
}

// Only the root publishes completion for a tree with a dynamic shape.
// The root has finished its user code, but any live descendant can
// still register work. Arm the wait on the same P as registration.
// The last retiring descendant owns the wakeup.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipJoinChildren(channel unsafe.Pointer) bool {
	if ownershipBatchActive {
		ownershipPark(_Grunnable)
		if ownershipBatchActive || ownershipOnHelper() {
			ownershipFatal()
		}
	}
	gp := getg()
	w := ownershipWorkerAt(gp.goid - 1)
	if gp != &w.g || w.treeRoot != 0 || w.descendants&ownershipWaiting != 0 || w.box.state != ownershipIdle || w.box.payload != nil {
		ownershipFatal()
	}
	if w.descendants != 0 {
		w.descendants |= ownershipWaiting
		w.box.state = ownershipJoining
		ownershipPark(_Grunnable)
		if w.box.state == ownershipCancelled {
			return true
		}
		if w.box.state != ownershipMatched || w.descendants != 0 {
			ownershipFatal()
		}
		w.box.ownershipWait = ownershipWait{}
	}
	// Keep the completion send in this operation. No generated path
	// may publish the root before the last descendant has retired.
	_, cancelled := ownershipWorkerExchange(channel, 0, true)
	return cancelled
}

// The directory outlives every worker stack in the generation. A root
// without a join may already have retired. Only a waiting root can
// receive a wakeup. No other worker's mailbox is touched.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipRetireChild(w *ownershipWorker) {
	if w.treeRoot == 0 || uint64(w.treeRoot) == w.goid {
		ownershipFatal()
	}
	root := ownershipWorkerAt(uint64(w.treeRoot) - 1)
	if root.treeRoot != 0 || root.goid != uint64(w.treeRoot) || root.descendants&^ownershipWaiting == 0 {
		ownershipFatal()
	}
	w.treeRoot = 0
	root.descendants--
	if root.descendants == ownershipWaiting {
		if root.box.state != ownershipJoining {
			ownershipFatal()
		}
		root.descendants = 0
		root.box.state = ownershipMatched
		ownershipReady(&root.g)
	} else if root.descendants == 0 && atomic.Load(ownershipStatus(&root.g)) == _Gidle {
		// An unjoined root may have returned before its last child.
		ownershipRecycleWorker(root)
	}
}
