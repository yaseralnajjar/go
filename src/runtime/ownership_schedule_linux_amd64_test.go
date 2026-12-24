// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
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
	scheduleJoin
)

// The oracle needs neither links nor a ring. The first nonzero waiter
// with the desired operation is the oldest. Direct operations take
// precedence over selectors in the scheduler's current queue policy.
type scheduleModel struct {
	closed                  bool
	capacity, arrived, base int
	wait                    [4]int
	queue                   []int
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
			m.queue = append(m.queue, m.base+id)
		}
	} else {
		peer = m.first(scheduleSend)
		if peer != 0 {
			m.queue = append(m.queue, m.base+peer)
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
		case op == scheduleJoin:
			if m.wait != [4]int{} || !runtime.OwnershipScheduleJoin() {
				return m, fmt.Errorf("join left outstanding workers")
			}
			m.base, m.arrived = m.base+m.arrived, 0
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

// Enumerate two generations of the same four worker slots. Keep all
// complete first generations, including those that fill the buffer.
// The second can park or cancel, rotate old messages or drain them.
func TestOwnershipJoinedSchedules(t *testing.T) {
	decode := func(steps []int, code int) {
		for i := range steps {
			steps[i] = scheduleSend + code%4
			code /= 4
		}
	}
	for capacity := range 3 {
		var steps [9]int
		steps[4] = scheduleJoin
		for first := range 1 << 8 {
			decode(steps[:4], first)
			m := scheduleModel{capacity: capacity}
			for _, op := range steps[:4] {
				m.advance(op)
			}
			if m.wait != [4]int{} {
				continue
			}
			for second := range 1 << 8 {
				decode(steps[5:], second)
				for _, pointers := range []bool{false, true} {
					if _, err := checkSchedule(capacity, pointers, steps[:]); err != nil {
						t.Fatalf("capacity=%d pointers=%t %v: %v", capacity, pointers, steps, err)
					}
				}
			}
		}
	}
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
	check := func(trace []int, reverse bool) {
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
			live, wake := runtime.OwnershipTreeStep(step, next, reverse)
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
				t.Fatalf("reverse %t, steps %v: live %v, woke %d, want %v, %d", reverse, trace[:i+1], live, wake, want, wantWake)
			}
		}
	}

	// A live worker can register a child or finish. An exited worker
	// cannot act again, even if its descendants are still running.
	var walk func(live, next int, trace []int)
	walk = func(live, next int, trace []int) {
		if live == 0 {
			check(trace, false)
			check(trace, true)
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
// Only the last borrower can wake the scheduler while a loan is
// outstanding. An unclaimed offer must wake on the first completion.
func TestOwnershipFileSchedules(t *testing.T) {
	const n = runtime.OwnershipFileThreads
	defer runtime.OwnershipFileReset(0)
	for state := range uint32(2*n + 2) {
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
			holders := int(state >> 1)
			left := holders
			for _, id := range order {
				link := runtime.OwnershipFileComplete(id, id < holders)
				if id < holders {
					left--
				}
				var want uint32
				if left > 0 {
					want = uint32(left)<<1 | state&1
				}
				if runtime.OwnershipFileBorrow(n) {
					t.Fatalf("state %d order %v: admitted a borrower after publication", state, order)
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
		holders := 1 + trial%n
		runtime.OwnershipFileReset(runtime.OwnershipFileOffered)
		for range holders {
			if !runtime.OwnershipFileBorrow(n) {
				t.Fatal("failed to borrow an available processor")
			}
		}
		var links [n]uint32
		var group sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			group.Go(func() {
				<-start
				links[i] = runtime.OwnershipFileComplete(i, (i+trial/n)%n < holders)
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
// A peer completing during the race must stay on the list. A completed
// poll can attempt to borrow again between the reoffer and recall.
func TestOwnershipFileRecall(t *testing.T) {
	defer runtime.OwnershipFileReset(0)
	for trial := range 1024 {
		runtime.OwnershipFileReset(runtime.OwnershipFileBorrowed)
		var group sync.WaitGroup
		start := make(chan struct{})
		var held bool
		group.Go(func() {
			<-start
			held = !runtime.OwnershipFileReoffer()
			if !held && trial&2 != 0 {
				held = runtime.OwnershipFileBorrow(1)
			}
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
		if !held {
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

// Keep admission open as successive callers compete for a full offer.
// Count only the interval strictly inside each successful loan.
func TestOwnershipFileTurnover(t *testing.T) {
	const n = runtime.OwnershipFileThreads
	defer runtime.OwnershipFileReset(0)
	for limit := uint32(1); limit <= n; limit++ {
		runtime.OwnershipFileReset(runtime.OwnershipFileOffered)
		var held atomic.Uint32
		for range limit {
			if !runtime.OwnershipFileBorrow(limit) {
				t.Fatal("could not fill offer")
			}
			held.Add(1)
		}
		if runtime.OwnershipFileBorrow(limit) {
			t.Fatal("exceeded full offer")
		}
		release := func() {
			held.Add(^uint32(0))
			if !runtime.OwnershipFileReoffer() {
				t.Error("open offer recalled")
			}
		}
		var group sync.WaitGroup
		start := make(chan struct{})
		for i := range 2 * n {
			group.Go(func() {
				<-start
				if uint32(i) < limit {
					release()
				}
				for range 256 {
					if runtime.OwnershipFileBorrow(limit) {
						if count := held.Add(1); count > limit {
							t.Errorf("%d concurrent borrowers, limit %d", count, limit)
						}
						release()
					}
				}
			})
		}
		close(start)
		group.Wait()
		if state, head := runtime.OwnershipFileSnapshot(); state != runtime.OwnershipFileOffered || head != 0 || held.Load() != 0 {
			t.Fatalf("limit %d: state %d, head %d, held %d", limit, state, head, held.Load())
		}
		runtime.OwnershipFileRecall()
		if runtime.OwnershipFileBorrow(limit) {
			t.Fatal("borrowed after recall")
		}
	}
}

// Reentry to the kernel returns a processor independently of other
// borrowers. After recall each remaining holder must publish a park.
func TestOwnershipFileAdmission(t *testing.T) {
	const n = runtime.OwnershipFileThreads
	defer runtime.OwnershipFileReset(0)
	for trial := range 1024 {
		limit := uint32(trial%n + 1)
		runtime.OwnershipFileReset(runtime.OwnershipFileOffered)
		var group sync.WaitGroup
		var acquired, parked [n]bool
		var links [n]uint32
		start := make(chan struct{})
		for i := range n {
			group.Go(func() { <-start; acquired[i] = runtime.OwnershipFileBorrow(limit) })
		}
		close(start)
		group.Wait()
		var count uint32
		for _, ok := range acquired {
			if ok {
				count++
			}
		}
		if state, head := runtime.OwnershipFileSnapshot(); count != limit || state != limit*2+1 || head != 0 {
			t.Fatalf("limit %d: admissions %v, state %d head %d", limit, acquired, state, head)
		}
		start = make(chan struct{})
		for i, ok := range acquired {
			if !ok {
				continue
			}
			group.Go(func() {
				<-start
				if !runtime.OwnershipFileReoffer() {
					parked[i] = true
					links[i] = runtime.OwnershipFileComplete(i, true)
				}
			})
		}
		group.Go(func() { <-start; runtime.OwnershipFileRecall() })
		close(start)
		group.Wait()
		state, head := runtime.OwnershipFileSnapshot()
		if state != 0 || runtime.OwnershipFileBorrow(limit) {
			t.Fatalf("trial %d: admission remained open after recall, state %d", trial, state)
		}
		var seen [n]bool
		for id := head; id != 0; id = links[id-1] {
			if id > n || seen[id-1] {
				t.Fatalf("trial %d: invalid completion list from %d: %v", trial, head, links)
			}
			seen[id-1] = true
		}
		if seen != parked {
			t.Fatalf("trial %d: returned %v, want %v", trial, seen, parked)
		}
	}
}

// A round may cover only the descriptor continuations already in the
// ring. Other work and expired deadlines both force submission.
func TestOwnershipFileStage(t *testing.T) {
	for n := 1; n < runtime.OwnershipFileThreads; n++ {
		for _, turns := range []int{0, 1, 2, 8, 256} {
			testFileRound(t, n, turns, 0, false, false)
			for _, steps := range []int{0, turns / 2, turns, turns + 1} {
				testFileRound(t, n, turns, steps, true, false)
				testFileRound(t, n, turns, steps, true, true)
			}
		}
	}
}

func testFileRound(t *testing.T, n, turns, steps int, stage, expired bool) {
	t.Helper()
	check := func(want int) {
		t.Helper()
		got, valid := runtime.OwnershipFileSubmitted(n)
		if !valid || got != want {
			t.Fatalf("n=%d stage=%v turns=%d steps=%d expired=%v: submitted %d, want %d, valid=%v", n, stage, turns, steps, expired, got, want, valid)
		}
	}
	runtime.OwnershipFileStage(n, uint32(turns), stage)
	for step := 0; step <= steps; step++ {
		if stage && turns > 0 && step <= turns {
			check(0)
		} else {
			check(n)
		}
		if step < steps && !runtime.OwnershipFileAdvance(true, false) {
			t.Fatal("unexpected completion")
		}
	}
	if !runtime.OwnershipFileAdvance(false, expired) {
		t.Fatal("unexpected completion at end of round")
	}
	check(n)
	if !runtime.OwnershipFileDrain(n) {
		t.Fatal("job links or slots survived collection")
	}
}

func TestOwnershipFileCollect(t *testing.T) {
	const n = runtime.OwnershipFileThreads
	for holders := range 1 << n {
		var wantReady, wantParks []int
		for i := range n {
			if holders&(1<<i) != 0 {
				wantParks = append(wantParks, i+1)
			} else {
				wantReady = append(wantReady, i+1)
			}
		}
		slices.Reverse(wantReady)
		ready, parks, ok := runtime.OwnershipFileCollect(holders)
		if !ok || !slices.Equal(ready, wantReady) || !slices.Equal(parks, wantParks) {
			t.Fatalf("holders %b: detached %t, ready %v, parks %v, want %v and %v", holders, ok, ready, parks, wantReady, wantParks)
		}
	}
}

// Compare the runtime word with separate admission, inventory and
// publication state. Each helper owns one record until collection.
func FuzzOwnershipFileLoans(f *testing.F) {
	f.Add(uint8(2), []byte{0, 0, 0, 1, 0, 2, 1, 3, 3})
	f.Add(uint8(1), []byte{0, 0, 4, 1, 2, 3, 3})
	f.Fuzz(func(t *testing.T, capacity uint8, steps []byte) {
		const n = runtime.OwnershipFileThreads
		limit := int(capacity)%n + 1
		runtime.OwnershipFileReset(runtime.OwnershipFileOffered)
		defer runtime.OwnershipFileReset(0)
		open := true
		held, done := 0, 0
		for i, step := range steps {
			if i >= 128 || done == n {
				break
			}
			switch step % 5 {
			case 0:
				want := open && done == 0 && held < limit
				if runtime.OwnershipFileBorrow(uint32(limit)) != want {
					t.Fatalf("step %d: want admission %t", i, want)
				}
				if want {
					held++
				}
			case 1:
				if held == 0 {
					continue
				}
				want := open && done == 0
				if runtime.OwnershipFileReoffer() != want {
					t.Fatalf("step %d: want reoffer %t", i, want)
				}
				if want {
					held--
				}
			case 2:
				runtime.OwnershipFileRecall()
				if done == 0 {
					open = false
				}
			case 3, 4:
				holder := step%5 == 3
				if holder {
					if held == 0 {
						continue
					}
					held--
				} else if held+done == n {
					continue
				}
				if link := runtime.OwnershipFileComplete(done, holder); link != uint32(done) {
					t.Fatalf("step %d: link %d, want %d", i, link, done)
				}
				done++
				if held == 0 {
					open = false
				}
			}
			state, head := runtime.OwnershipFileSnapshot()
			if int(head) != done || int(state>>1) != held || (state&1 != 0) != open {
				t.Fatalf("step %d: state %d head %d, want open %t held %d done %d", i, state, head, open, held, done)
			}
		}
	})
}

// A completed compute job stays reserved until the queue consumes its
// result. The idle file list is available to both kinds of work.
func TestOwnershipThreadChoice(t *testing.T) {
	for mask := range 16 {
		file, idle, started, pending := mask&1 != 0, mask&2 != 0, mask&4 != 0, mask&8 != 0
		if pending && !started {
			continue
		}
		want := 0 // allocate
		switch {
		case idle:
			want = 1 // file pool
		case file && started && !pending:
			want = 2 // compute inventory
		}
		if got, intact := runtime.OwnershipThreadChoice(file, idle, started, pending); got != want || !intact {
			t.Fatalf("file=%t idle=%t started=%t pending=%t: helper %d, want %d, inventories intact=%t", file, idle, started, pending, got, want, intact)
		}
	}
}
