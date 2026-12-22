// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// Run the timer heap against synthetic deadlines without dispatching
// real goroutines. ID 1 exercises main's separate mailbox. Each pop
// returns an ID so the oracle can check uniqueness even with ties.
func OwnershipTimerOrder(deadlines []uint64, order []uint32, withdraw []uint32) bool {
	h := &ownershipHandoff
	if len(deadlines) > len(ownershipWorkerG)+1 || len(order) != len(deadlines) || h.timers != (ownershipTimers{}) || h.requested != 0 {
		return false
	}
	for i, d := range deadlines {
		if i > 0 {
			h.requested++
			ownershipWorkerG[i-1].goid = uint64(i)
		}
		id := uint32(i + 1)
		_, box := ownershipTimerSlot(id)
		box.word = d
		ownershipSetTimer(id, box)
	}
	for i := range order {
		id := h.timers.root
		if i < len(withdraw) {
			id = withdraw[i]
		}
		if id == 0 || int(id) > len(deadlines) || int(h.timers.size) != len(order)-i {
			return false
		}
		_, box := ownershipTimerSlot(id)
		if box.state != ownershipSleeping || box.channel == 0 || box.channel > h.timers.size || *ownershipTimerCell(box.channel) != id {
			return false
		}
		order[i] = id
		ownershipPopTimer(box)
		box.ownershipWait = ownershipWait{}
	}
	h.requested = 0
	return h.timers == (ownershipTimers{})
}
