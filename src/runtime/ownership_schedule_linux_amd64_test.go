// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
)

// Each arrival starts one operation. IDs are assigned in arrival order.
// A negative step cancels the corresponding parked worker. Zero closes
// the channel once no sender can race the close.
const (
	scheduleClose = iota
	scheduleSend
	scheduleRecv
	scheduleSelectSend
	scheduleSelectRecv
)

// The oracle needs neither links nor a ring. The first nonzero waiter
// with the desired operation is the oldest. Direct operations take
// precedence over selectors in the scheduler's current queue policy.
type scheduleModel struct {
	closed            bool
	capacity, arrived int
	wait              [4]int
	queue             []int
}

func (m *scheduleModel) first(op int) int {
	for _, want := range []int{op, op + 2} {
		for i, other := range m.wait {
			if other == want {
				return i + 1
			}
		}
	}
	return 0
}

func (m *scheduleModel) ready(send bool) bool {
	if send {
		return len(m.queue) < m.capacity || m.first(scheduleRecv) != 0
	}
	return m.closed || len(m.queue) != 0 || m.first(scheduleSend) != 0
}

// A full buffer and a parked sender act like an append followed by
// removal of the oldest value. For capacity zero they rendezvous.
func (m *scheduleModel) advance(op int) (peer, value int) {
	m.arrived++
	id := m.arrived
	send := op == scheduleSend || op == scheduleSelectSend
	if !m.ready(send) {
		m.wait[id-1] = op
		return -1, 0
	}
	if send {
		peer = m.first(scheduleRecv)
		if peer == 0 {
			m.queue = append(m.queue, id)
		}
	} else {
		peer = m.first(scheduleSend)
		if peer != 0 {
			m.queue = append(m.queue, peer)
		}
		value = m.queue[0]
		m.queue = m.queue[1:]
	}
	if peer != 0 {
		m.wait[peer-1] = 0
	}
	return
}

// Replaying each prefix keeps the oracle independent of how the runtime
// represents parked nodes. In particular no runtime pointer is copied
// when exploring a different continuation of the same prefix.
func checkSchedule(capacity int, pointers bool, steps []int) (scheduleModel, error) {
	runtime.OwnershipScheduleInit(capacity, pointers)
	m := scheduleModel{capacity: capacity}
	check := func() error {
		for _, send := range []bool{false, true} {
			if m.closed && send {
				continue
			}
			if got := runtime.OwnershipScheduleReady(send); got != m.ready(send) {
				return fmt.Errorf("send=%t ready=%t, model %+v", send, got, m)
			}
		}
		return nil
	}
	if err := check(); err != nil {
		return m, err
	}
	for i, op := range steps {
		switch {
		case op < 0:
			if !runtime.OwnershipScheduleCancel(-op) {
				return m, fmt.Errorf("cancel %d left offers", -op)
			}
			m.wait[-op-1] = 0
		case op == scheduleClose:
			m.closed = true
			runtime.OwnershipScheduleClose()
			for {
				want := m.first(scheduleRecv)
				if want == 0 {
					break
				}
				got, _ := runtime.OwnershipScheduleMatch(0, true)
				if got != want {
					return m, fmt.Errorf("close matched worker %d, want %d", got, want)
				}
				m.wait[want-1] = 0
			}
		default:
			send := op == scheduleSend || op == scheduleSelectSend
			blocked := !m.ready(send)
			peer, value := m.advance(op)
			if blocked && op >= scheduleSelectSend {
				runtime.OwnershipSchedulePark(m.arrived, send)
			} else if got, v := runtime.OwnershipScheduleMatch(m.arrived, send); got != peer || v != value {
				return m, fmt.Errorf("step %d matched (%d,%d), want (%d,%d)", i, got, v, peer, value)
			}
		}
		if err := check(); err != nil {
			return m, fmt.Errorf("step %d: %w", i, err)
		}
	}
	for i, op := range m.wait {
		if op != 0 && !runtime.OwnershipScheduleCancel(i+1) {
			return m, fmt.Errorf("cleanup left offers at %d", i+1)
		}
	}
	for _, want := range m.queue {
		if id, v := runtime.OwnershipScheduleMatch(0, false); id != 0 || v != want {
			return m, fmt.Errorf("drain matched (%d,%d), want (0,%d)", id, v, want)
		}
	}
	if !runtime.OwnershipScheduleFinish() {
		return m, fmt.Errorf("stranded registration or message")
	}
	return m, nil
}

func TestOwnershipSchedules(t *testing.T) {
	for capacity := range 3 {
		for _, pointers := range []bool{false, true} {
			t.Run(fmt.Sprintf("capacity%d/pointers%t", capacity, pointers), func(t *testing.T) {
				var visited int
				var visit func([]int)
				visit = func(steps []int) {
					m, err := checkSchedule(capacity, pointers, steps)
					if err != nil {
						t.Fatalf("%v: %v", steps, err)
					}
					visited++
					if m.arrived < len(m.wait) && (!m.closed || len(m.queue) > 0) {
						for op := scheduleSend; op <= scheduleSelectRecv; op++ {
							if !m.closed || op == scheduleRecv || op == scheduleSelectRecv {
								visit(append(steps, op))
							}
						}
					}
					if !m.closed && m.first(scheduleSend) == 0 {
						visit(append(steps, scheduleClose))
					}
					for i, op := range m.wait {
						if op != 0 {
							visit(append(steps, -(i + 1)))
						}
					}
				}
				visit(nil)
				// Count prefixes as well as complete histories. Cancellation
				// can follow any blocked operation, including the fourth.
				if want := [...]int{27380, 14390, 13106}[capacity]; visited != want {
					t.Fatalf("visited %d schedules, want %d", visited, want)
				}
				t.Logf("%d schedules", visited)
			})
		}
	}
}

// Enumerate registration and exit orders for two roots and up to four
// descendants. The oracle follows parent links from each live worker,
// including through workers that have already exited.
func TestOwnershipTreeSchedules(t *testing.T) {
	const maxID = 6
	check := func(trace []int) {
		var parent [maxID + 1]int
		var done [maxID + 1]bool
		root := func(id int) int {
			for id > 2 {
				id = parent[id]
			}
			return id
		}
		next := 3
		for i, step := range trace {
			live, wake := runtime.OwnershipTreeStep(step, next)
			if step > 0 {
				parent[next] = step
				next++
			} else {
				done[-step] = true
			}
			var want [2]int
			for id := 3; id < next; id++ {
				if !done[id] {
					want[root(id)-1]++
				}
			}
			wantWake := 0
			if step < -2 {
				if r := root(-step); done[r] && want[r-1] == 0 {
					wantWake = r
				}
			}
			if live != want || wake != wantWake {
				t.Fatalf("steps %v: live %v, woke %d, want %v, %d", trace[:i+1], live, wake, want, wantWake)
			}
		}
	}

	// A live worker can register a child or finish. An exited worker
	// cannot act again, even if its descendants are still running.
	var walk func(live, next int, trace []int)
	walk = func(live, next int, trace []int) {
		if live == 0 {
			check(trace)
			return
		}
		for id := 1; id < next; id++ {
			if live&(1<<id) == 0 {
				continue
			}
			if next <= maxID {
				walk(live|1<<next, next+1, append(trace, id))
			}
			walk(live&^(1<<id), next, append(trace, -id))
		}
	}
	walk(1<<1|1<<2, 3, nil)
}

// All possible completion orders must produce the same wake obligation.
// During a loan only the holder may return the P, even if a peer finished
// first. An unclaimed offer must wake on the first completion.
func TestOwnershipFileSchedules(t *testing.T) {
	const n = runtime.OwnershipFileThreads
	defer runtime.OwnershipFileReset(0)
	for _, state := range []uint32{0, runtime.OwnershipFileRecalled, runtime.OwnershipFileOffered, runtime.OwnershipFileBorrowed} {
		var order [n]int
		var permute func(int, int)
		permute = func(i, used int) {
			if i < n {
				for id := range n {
					if used&(1<<id) == 0 {
						order[i] = id
						permute(i+1, used|1<<id)
					}
				}
				return
			}
			runtime.OwnershipFileReset(state)
			var previous uint32
			held := state == runtime.OwnershipFileBorrowed || state == runtime.OwnershipFileRecalled
			for _, id := range order {
				link := runtime.OwnershipFileComplete(id, held && id == 0)
				held = held && id != 0
				var want uint32
				if held {
					want = state
				}
				gate, head := runtime.OwnershipFileSnapshot()
				if link != previous || gate != want || head != uint32(id+1) {
					t.Fatalf("state %d order %v at %d: gate %d head %d link %d, want %d %d %d", state, order, id, gate, head, link, want, id+1, previous)
				}
				previous = head
			}
		}
		permute(0, 0)
	}
}

// Concurrent CAS retries may reorder notifications. Every completion
// must still be reachable exactly once when the P is back.
func TestOwnershipFilePublish(t *testing.T) {
	const n = runtime.OwnershipFileThreads
	defer runtime.OwnershipFileReset(0)
	for trial := range 1024 {
		runtime.OwnershipFileReset(runtime.OwnershipFileBorrowed)
		var links [n]uint32
		var group sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			group.Go(func() {
				<-start
				links[i] = runtime.OwnershipFileComplete(i, i == trial%n)
			})
		}
		group.Go(func() {
			<-start
			runtime.OwnershipFileRecall()
		})
		close(start)
		group.Wait()
		state, head := runtime.OwnershipFileSnapshot()
		seen := 0
		for id := head; id != 0; id = links[id-1] {
			if id > n || seen&(1<<(id-1)) != 0 {
				t.Fatalf("trial %d: invalid completion list from %d: %v", trial, head, links)
			}
			seen |= 1 << (id - 1)
		}
		if state != 0 || seen != 1<<n-1 {
			t.Fatalf("trial %d: gate %d, head %d, links %v", trial, state, head, links)
		}
	}
}

// A wait may expire before or after a worker reoffers the P. The
// scheduler must either own the P or be guaranteed the next park.
// A peer completing during the race must stay on the list.
func TestOwnershipFileRecall(t *testing.T) {
	defer runtime.OwnershipFileReset(0)
	for trial := range 1024 {
		runtime.OwnershipFileReset(runtime.OwnershipFileBorrowed)
		var group sync.WaitGroup
		start := make(chan struct{})
		var offered bool
		group.Go(func() {
			<-start
			offered = runtime.OwnershipFileReoffer()
		})
		group.Go(func() {
			<-start
			runtime.OwnershipFileRecall()
		})
		var peer uint32
		if trial%2 != 0 {
			group.Go(func() {
				<-start
				runtime.OwnershipFileComplete(1, false)
			})
			peer = 2
		}
		close(start)
		group.Wait()
		state, head := runtime.OwnershipFileSnapshot()
		if head != peer {
			t.Fatalf("trial %d: lost peer, got head %d, want %d", trial, head, peer)
		}
		if offered {
			if state != 0 {
				t.Fatalf("trial %d: unclaimed offer after recall, state %d", trial, state)
			}
			continue
		}
		if state != runtime.OwnershipFileRecalled && (state != runtime.OwnershipFileBorrowed || head == 0) {
			t.Fatalf("trial %d: lost loan, state %d, head %d", trial, state, head)
		}
		if runtime.OwnershipFileReoffer() {
			t.Fatalf("trial %d: reoffered after recall", trial)
		}
		link := runtime.OwnershipFileComplete(0, true)
		if state, head := runtime.OwnershipFileSnapshot(); state != 0 || head != 1 || link != peer {
			t.Fatalf("trial %d: return state %d, head %d, link %d", trial, state, head, link)
		}
	}
}
