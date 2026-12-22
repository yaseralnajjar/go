// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"os"
	"testing"
)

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
