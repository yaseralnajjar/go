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
	checkSharedReports(t, dir, []uint64{11, 12, 13, 14, 2, 3, 4, 5})
}

// Reuse a captured view for two batches. A worker can park on a
// descriptor before touching the view. The report in the queue must
// survive both the join and the overlapping write by the next worker.
func TestSharedBindingSocketLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "source/read.go", `package source
import "syscall"
func Read(fd int) int {
 var data [1]byte
 n,err:=syscall.Read(fd,data[:])
 if err!=nil || n!=1 {return -1}
 return int(data[0])
}`)
	write(t, dir, "main.go", `package main
import ("sync";"syscall";"example.org/check/source")
func main(){
 pair,err:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if err!=nil{return}
 fd:=pair[0]
 var mu sync.Mutex
 var wg sync.WaitGroup
 q:=make(chan *int,2)
 s:=make([]int,8)
 v:=s[1:5:7]
 saved:=v
 wg.Go(func(){
  n:=source.Read(fd)
  mu.Lock();v[1]=n;x:=v[1];mu.Unlock()
  q<-new(x)
 })
 syscall.Write(pair[1],[]byte{19})
 wg.Wait()
 v=v[1:4]
 wg.Go(func(){
  n:=source.Read(fd)
  mu.Lock();v[0]+=n;x:=v[0];mu.Unlock()
  q<-new(x)
 })
 syscall.Write(pair[1],[]byte{23})
 wg.Wait()
 syscall.Close(pair[0])
 syscall.Close(pair[1])
 close(q)
 total:=0
 for p:=range q{total+=*p}
 if total==61 && saved[1]==42 && s[2]==42 {println("ok")}
}`)
	checkSharedReports(t, dir, []uint64{19, 42})
}

// Each phase produces an owned result while the input aliases remain
// borrowed. A swap must neither retire a queued result nor redirect
// a previously copied header to the new input.
func TestSharedBindingGroupLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"

func main() {
 var mu sync.Mutex
 var wg sync.WaitGroup
 results := make(chan *int, 2)
 s := make([]int, 8)
 a,b := s[:4],s[4:]
 x,y := &a[1],&b[1]
 saved := a
 wg.Go(func() {
  mu.Lock()
  a[0] = 5
  *x = 7
  sum := a[0]+*x
  mu.Unlock()
  results <- new(sum)
 })
 wg.Wait()
 a,b,x,y = b,a,y,x
 wg.Go(func() {
  mu.Lock()
  a[0] = 11
  *x = 13
  sum := a[0]+*x
  mu.Unlock()
  results <- new(sum)
 })
 wg.Wait()
 close(results)
 total:=0
 for report:=range results { total+=*report }
 if total==36 && saved[0]==5 && b[0]==5 && *y==7 && s[4]==11 && s[5]==13 { println("ok") }
}`)
	checkSharedReports(t, dir, []uint64{12, 24})
}

// Only the independently owned reports need heap storage. All of
// them must remain live until main drains the queue.
func checkSharedReports(t *testing.T, dir string, want []uint64) {
	t.Helper()
	checkProfiles(t, dir, "ok\n")
	checkLedgerOverlay(t, dir, runtimeLedger(t, true), func(input io.Reader) error {
		count := uint64(len(want))
		moves := newChannelMoves(8)
		stats, err := readLifetimeEvents(input, "ok\n", func(g generation, v uint64) {
			if g.id == 0 || g.id > count || v != want[g.id-1] {
				t.Errorf("unexpected value %d in generation %d", v, g.id)
			}
		}, moves)
		if err != nil {
			return err
		}
		if stats.acquired != count || stats.released != count || stats.peakObjects != count {
			return fmt.Errorf("unexpected graph queue ledger %+v", stats)
		}
		return moves.check(count)
	})
}
