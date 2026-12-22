// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"slices"
	"testing"
)

// Instrument the actual mailbox writes in the runtime built for this
// test. A blocked send publishes its payload before parking. It may be
// released by the receiver before the sender resumes. A select publishes
// only the winning offer, on behalf of the waiting G.
func traceChannelMoves(patch func(string, func(string) string), replace func(string, string, string) string) {
	event := func(op int, ptr, box, other, actor string) string {
		return fmt.Sprintf(`
 if %s != nil {
  event = [5]uintptr{%d, uintptr(unsafe.Pointer(%s)), uintptr(unsafe.Pointer(%s)), uintptr(unsafe.Pointer(%s)), uintptr(unsafe.Pointer(%s))}
  `+ledgerWrite+`
 }
 `, ptr, op, ptr, box, other, actor)
	}
	put := func(ptr, box string) string { return event(ledgerPut, ptr, box, "nil", "getg()") }
	take := func(ptr, box string) string { return event(ledgerTake, ptr, box, "nil", "getg()") }
	patch("ownership_handoff_linux_amd64.go", func(src string) string {
		// Share one record across the distinct returns of this nosplit function.
		const core = "func ownershipExchangePointerCore(own *ownershipMailbox, value *notInHeap, sending, draining bool) (*notInHeap, bool) {"
		src = replace(src, core, core+"\n var event [5]uintptr\n")
		const match = "peer.payload = value"
		src = replace(src, match, match+put("value", "peer")+take("result", "peer"))
		const park = "own.payload, own.state = value, ownershipSending"
		src = replace(src, park, park+put("value", "own"))
		// A cancelled sender takes back an unmatched value. Matched senders
		// resume empty. Receiving through a select uses a separate return.
		for _, result := range []string{"result := own.payload", "result, cancelled := own.payload, own.stopping"} {
			src = replace(src, result, result+take("result", "own"))
		}
		// A full buffer gives its head to the receiver and takes the parked
		// sender's value in the same slot. Both pointers must change hands.
		const swap = "peer.payload, msg.payload = msg.payload, peer.payload"
		return replace(src, swap, swap+"\n var event [5]uintptr\n"+event(ledgerRotate, "peer.payload", "peer", "msg", "msg.payload"))
	})
	patch("ownership_select_linux_amd64.go", func(src string) string {
		const win = "peer.payload = s.offers[winner]"
		return replace(src, win, win+"\n var event [5]uintptr\n"+event(ledgerPut, "peer.payload", "peer", "nil", "waiter"))
	})
	patch("ownership_buffer_linux_amd64.go", func(src string) string {
		const push = "m.word, m.payload = word, payload"
		const pop = "word, payload = m.word, m.payload"
		const discard = "ownershipFree(unsafe.Pointer(msg.payload), ch.elemBytes)"
		src = replace(src, push, push+"\n var event [5]uintptr\n"+put("payload", "m"))
		src = replace(src, pop, pop+"\n var event [5]uintptr\n"+take("payload", "m"))
		return replace(src, discard, "var event [5]uintptr\n"+take("msg.payload", "msg")+discard)
	})
}

// Each live, flat payload belongs to one goroutine or one mailbox.
// The allocation ledger independently checks address ranges, generations
// and sizes. These programs allocate only fixed-size channel payloads.
// Reject any other allocation instead of ignoring unclassified storage.
type channelMoves struct {
	size                   uint64
	owners                 map[uint64]uint64 // address -> G, zero while in a mailbox
	slots                  map[uint64]uint64 // mailbox -> address
	puts, takes, rotations uint64
}

func newChannelMoves(size uint64) *channelMoves {
	return &channelMoves{size: size, owners: make(map[uint64]uint64), slots: make(map[uint64]uint64)}
}

func (m *channelMoves) record(op, addr, slot, other, actor uint64) error {
	owner, live := m.owners[addr]
	switch op {
	case ledgerAcquire, ledgerRelease:
		// Allocation events carry the size in the third word.
		if slot != m.size {
			return fmt.Errorf("unexpected payload size %d, want %d", slot, m.size)
		}
		if op == ledgerAcquire {
			if live || addr == 0 || actor == 0 {
				return fmt.Errorf("invalid acquisition of %x for G %x", addr, actor)
			}
			m.owners[addr] = actor
		} else {
			if !live || owner == 0 || owner != actor {
				return fmt.Errorf("G %x released %x owned by %x", actor, addr, owner)
			}
			delete(m.owners, addr)
		}
	case ledgerResize, ledgerTrim:
		return fmt.Errorf("resized fixed channel payload %x", other)
	case ledgerPut:
		if !live || owner == 0 || owner != actor || slot == 0 || m.slots[slot] != 0 || other != 0 {
			return fmt.Errorf("invalid publication of %x by G %x to %x", addr, actor, slot)
		}
		m.owners[addr] = 0
		m.slots[slot] = addr
		m.puts++
	case ledgerTake:
		if !live || owner != 0 || actor == 0 || m.slots[slot] != addr || other != 0 {
			return fmt.Errorf("invalid take of %x by G %x from %x", addr, actor, slot)
		}
		delete(m.slots, slot)
		m.owners[addr] = actor
		m.takes++
	case ledgerRotate:
		// The last field is the second payload for a swap.
		if !live || owner != 0 || actor == 0 || slot == other || m.slots[slot] != actor || m.slots[other] != addr {
			return fmt.Errorf("invalid rotation of %x and %x at %x and %x", addr, actor, slot, other)
		}
		m.slots[slot], m.slots[other] = addr, actor
		m.rotations++
	default:
		return fmt.Errorf("unknown lifetime event %d", op)
	}
	return nil
}

func (m *channelMoves) check(want uint64) error {
	if m.puts != want || m.takes != want || len(m.owners) != 0 || len(m.slots) != 0 {
		return fmt.Errorf("got %d puts, %d takes, %d live payloads, %d occupied slots, want %d transfers and no remaining owners", m.puts, m.takes, len(m.owners), len(m.slots), want)
	}
	return nil
}

func TestChannelMoveLedger(t *testing.T) {
	overlay := runtimeLedger(t, true)
	for _, tc := range []struct {
		name                     string
		size, objects, transfers uint64
		fullBuffer               bool
	}{
		{"pointerselect", 16384, 1, 200000, false},
		{"threadrelay", 16, 4, 4 + (4 << 14), false},
		{"deferpipe", 8, 1 << 15, 1 << 15, true},
		{"streamjoin", 8, 1 << 14, 2 << 14, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src, err := os.ReadFile("testdata/bench/" + tc.name + "/main.go")
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "main.go", string(src))
			checkLedgerOverlay(t, dir, overlay, func(input io.Reader) error {
				moves := newChannelMoves(tc.size)
				stats, err := readLifetimeEvents(input, "ok\n", func(generation, uint64) {}, moves)
				if err != nil {
					return err
				}
				if stats.acquired != tc.objects {
					return fmt.Errorf("got %d allocations, want %d", stats.acquired, tc.objects)
				}
				if tc.fullBuffer && moves.rotations == 0 {
					return fmt.Errorf("no transfers through a full buffer")
				}
				return moves.check(tc.transfers)
			})
		})
	}
}

// Every mutation below preserves the number of allocations and releases.
// Counting them alone would miss a transfer to the wrong goroutine.
func TestChannelMoveReject(t *testing.T) {
	type event [5]uint64
	const (
		first    = 0x1000
		next     = 0x2000
		box      = 0x3000
		ring     = 0x4000
		producer = 1
		consumer = 2
	)
	valid := []event{
		{ledgerAcquire, first, 8, 0, producer},
		{ledgerPut, first, ring, 0, producer},
		{ledgerAcquire, next, 8, 0, producer},
		{ledgerPut, next, box, 0, producer},
		{ledgerRotate, first, box, ring, next},
		{ledgerTake, first, box, 0, consumer},
		{ledgerRelease, first, 8, 0, consumer},
		{ledgerTake, next, ring, 0, consumer},
		{ledgerRelease, next, 8, 0, consumer},
		// Same address, new generation.
		{ledgerAcquire, first, 8, 0, producer},
		{ledgerRelease, first, 8, 0, producer},
	}
	check := func(events []event) error {
		var log bytes.Buffer
		if err := binary.Write(&log, binary.LittleEndian, events); err != nil {
			t.Fatal(err)
		}
		log.WriteString("ok\n")
		moves := newChannelMoves(8)
		if _, err := readLifetimeEvents(&log, "ok\n", func(generation, uint64) {}, moves); err != nil {
			return err
		}
		return moves.check(2)
	}
	if err := check(valid); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		at      int
		replace event // zero removes this operation
	}{
		{"foreign send", 1, event{ledgerPut, first, ring, 0, consumer}},
		{"overwrite", 3, event{ledgerPut, next, ring, 0, producer}},
		{"send twice", 3, event{ledgerPut, first, box, 0, producer}},
		{"missing rotation", 4, event{}},
		{"wrong pair", 4, event{ledgerRotate, next, box, ring, first}},
		{"missing take", 5, event{}},
		{"wrong slot", 5, event{ledgerTake, first, ring, 0, consumer}},
		{"sender frees", 6, event{ledgerRelease, first, 8, 0, producer}},
		{"take twice", 7, event{ledgerTake, first, box, 0, consumer}},
		{"old owner", 10, event{ledgerRelease, first, 8, 0, consumer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := slices.Clone(valid)
			if tc.replace == (event{}) {
				events = slices.Delete(events, tc.at, tc.at+1)
			} else {
				events[tc.at] = tc.replace
			}
			if err := check(events); err == nil {
				t.Fatal("accepted invalid transfer")
			}
		})
	}
}

// A counted launch loop captures each index once. No receiver can run
// before the join, so the channel owns every allocation at close.
func TestCountedChannelMoves(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"

func main(){
 var wg sync.WaitGroup
 c:=make(chan *int,64)
 for i:=0;i<64;i++{
  wg.Go(func(){
   p:=new(int)
   *p=i
   c<-p
  })
 }
 wg.Wait()
 close(c)
 var seen uint64
 for p:=range c {
  if *p>=0 && *p<64 {seen |= 1<<uint(*p)}
 }
 if seen == ^uint64(0) {println("ok")}
}`)
	checkLedgerOverlay(t, dir, runtimeLedger(t, true), func(input io.Reader) error {
		moves := newChannelMoves(8)
		stats, err := readLifetimeEvents(input, "ok\n", func(generation, uint64) {}, moves)
		if err != nil {
			return err
		}
		if stats.peakObjects < 64 {
			return fmt.Errorf("only %d live allocations for 64 queued owners", stats.peakObjects)
		}
		return moves.check(64)
	})
}
