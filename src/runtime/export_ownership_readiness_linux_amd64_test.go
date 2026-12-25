// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// OwnershipTestPoll holds the same parallel arrays as the worker
// scratch space, isolated from the live scheduler.
type OwnershipTestPoll struct {
	entries [ownershipFDSetSize]ownershipPollFD
	links   [ownershipFDSetSize]ownershipPollLinks
	used    int
	bits    ownershipPollBits
}

func (p *OwnershipTestPoll) Reset() { p.used = 0; p.bits.active = 0 }
func (p *OwnershipTestPoll) Add(fd int32) int {
	if p.used >= len(p.entries) {
		panic("poll test overflow")
	}
	i := ownershipPollIndex(&p.entries[0], &p.links[0], p.used, fd, 1)
	if i == p.used {
		p.used++
	}
	return i
}
func (p *OwnershipTestPoll) Entry(i int) (int32, int16) {
	e := p.entries[i]
	return e.fd, e.events
}

type OwnershipTestPollRetry struct{ ownershipPollRetry }

func (r *OwnershipTestPollRetry) Miss(n int, now uint64) {
	r.miss(n, now)
}
func (r *OwnershipTestPollRetry) Skip(now, deadline uint64) bool { return r.skip(now, deadline) }

func (p *OwnershipTestPoll) Pack(m *[48]uint64, width int) int {
	p.used = ownershipPollGroup(&p.bits, (*ownershipMasks)(m), width, &p.entries[0], &p.links[0], p.used)
	return p.used
}

func (p *OwnershipTestPoll) Notify(i int, events int16) {
	p.entries[i].revents = events
}

func (p *OwnershipTestPoll) Probe() int {
	var zero timespec
	return ownershipSysPpoll(&p.entries[0], p.used, &zero)
}

func (p *OwnershipTestPoll) Dispatch(ready int) {
	ownershipPollProject(&p.bits, &p.entries[0], p.used, ready)
}

func (p *OwnershipTestPoll) Wake(m *[48]uint64, width int) (bool, bool) {
	return ownershipPollMatch(&p.bits, (*ownershipMasks)(m), width)
}

func (r *OwnershipTestPollRetry) Idle(now uint64) uint64 {
	r.idle(now, r.delay)
	return r.until
}

// Use the checked runtime's dormant main slot to exercise both orders
// of registration and invalidation under the ordinary test scheduler.
func OwnershipTestPollRegistration(mode, notify int, sameFD bool) (before, after bool) {
	var q ownershipPollSet
	wait := ownershipInterest{fd: 1, events: ownershipPollMode(mode), ticket: ownershipPollTicket()}
	ownershipMainInterest = wait
	if !ownershipPollSubmit(&q, &ownershipMainInterest) {
		panic("fresh interest rejected")
	}
	q.wait.pushBack(&ownershipMainG)
	event := ownershipInterest{fd: 1, events: ownershipPollMode(notify), notify: true}
	if !sameFD {
		event.fd++
	}
	if ownershipPollSubmit(&q, &event) || event != (ownershipInterest{}) {
		panic("notification retained")
	}
	before = q.deadline != 0 && q.deadline == ownershipMainInterest.deadline
	q.wait.pop()
	ownershipMainInterest = ownershipInterest{}
	after = !ownershipPollSubmit(&q, &wait) && wait == (ownershipInterest{})
	return
}
