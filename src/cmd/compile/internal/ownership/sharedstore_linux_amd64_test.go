// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// Both workers borrow the graph under the same lock. The first four
// messages stay live while the parent redirects both edges of a cycle.
// The final drain must observe the values at publication, independently
// of later writes through the new paths.
func TestSharedGraphQueueLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", sharedGraphSource)
	write(t, dir, "main.go", `package main
import ("sync";"example.org/check/leaf")
func main() {
 var mu sync.Mutex
 var wg sync.WaitGroup
 q:=make(chan *int,8)
 a,b:=&leaf.Link{Value:new(1)},&leaf.Link{Value:new(10)}
 a.Next,b.Next=b,a
 for range 4 {
  wg.Go(func(){mu.Lock();*a.Next.Value++;n:=*a.Next.Value;mu.Unlock();q<-new(n)})
  wg.Wait()
 }
 a.Next,b.Next=b.Next,a.Next
 for range 4 {
  wg.Go(func(){mu.Lock();*a.Next.Value++;n:=*a.Next.Value;mu.Unlock();q<-new(n)})
  wg.Wait()
 }
 close(q)
 sum:=0
 for p:=range q{sum+=*p}
 if sum==64 && *a.Value==5 && *b.Value==14 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerOverlay(t, dir, runtimeLedger(t, true), func(input io.Reader) error {
		moves := newChannelMoves(8)
		// The two guarded leaves are promoted to shared cells. Only
		// the eight independently owned reports need heap storage.
		want := [...]uint64{0, 11, 12, 13, 14, 2, 3, 4, 5}
		stats, err := readLifetimeEvents(input, "ok\n", func(g generation, v uint64) {
			if g.id == 0 || g.id >= uint64(len(want)) || v != want[g.id] {
				t.Errorf("unexpected value %d in generation %d", v, g.id)
			}
		}, moves)
		if err != nil {
			return err
		}
		if stats.acquired != 8 || stats.released != 8 || stats.peakObjects != 8 {
			return fmt.Errorf("unexpected graph queue ledger %+v", stats)
		}
		return moves.check(8)
	})
}
