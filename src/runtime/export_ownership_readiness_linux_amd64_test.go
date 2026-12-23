// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// OwnershipTestPoll holds the same parallel arrays as the worker
// scratch space, isolated from the live scheduler.
type OwnershipTestPoll struct {
	entries [512]ownershipPollFD
	links   [512]ownershipPollLinks
	used    int
}

func (p *OwnershipTestPoll) Reset() { p.used = 0 }
func (p *OwnershipTestPoll) Add(fd int32) int {
	if p.used >= len(p.entries) {
		panic("poll test overflow")
	}
	i := ownershipPollIndex(&p.entries[0], &p.links[0], p.used, fd)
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

func (r *OwnershipTestPollRetry) Miss(n int, now, deadline uint64) {
	r.miss(n, now, deadline)
}
func (r *OwnershipTestPollRetry) Skip(now uint64) bool { return r.skip(now) }
