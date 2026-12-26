// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestJoinedStackLifetime(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"one", `for range 1024{wg.Go(add);wg.Wait()};if count.Load()==42*1024{println("pass")}`, "A B -B write -A"},
		{"wide", `for range 2048{wg.Go(add)};wg.Wait();if count.Load()==42*2048{println("pass")}`, "A B -B write -A"},
		{"nested", `for range 32{for range 129{wg.Go(add)};wg.Wait()};if count.Load()==42*32*129{println("pass")}`, "A B -B write -A"},
		{"parent exit before launch", `for _,n:=range [5]int{64,0,1,129,130}{if n>129{if count.Load()==194*42{println("pass")};return};for range n{wg.Go(add)};wg.Wait()}`, "A B write -B -A"},
		{"nested return", `for i:=range 8{for range 129{wg.Go(add)};wg.Wait();if i==3&&count.Load()==42*4*129{println("pass");return}}`, "A B write -B -A"},
		{"many", `for range 32{for range 64{wg.Go(add)};wg.Wait()};if count.Load()==42*32*64{println("pass")}`, "A B -B write -A"},
		{"return", `for i:=range 8{wg.Go(add);wg.Wait();if i==3&&count.Load()==168{println("pass");return}}`, "A B write -B -A"},
		{"break", `for i:=range 8{wg.Go(add);wg.Wait();if i==3{break}};if count.Load()==168{println("pass")}`, "A B -B write -A"},
		{"continue", `for i:=range 8{wg.Go(add);wg.Wait();if i!=7{continue};if count.Load()==336{println("pass")}}`, "A B write -B -A"},
		{"zero", `for range int(count.Load()){wg.Go(add);wg.Wait()};if count.Load()==0{println("pass")}`, "A write -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want)
			}
		})
	}
}

// No indexed message allocation is needed when the only possible
// destination is element zero. The allocation ledger would add binary
// records to stderr for any acquisition, resize or release.
func TestSingleWorkerResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+`
n:=int(count.Load())+1
if n>1{return}
var a [1]int
for round:=range 1024{
	for i:=range n{wg.Go(func(){a[i]=round+i})}
	wg.Wait()
}
if a[0]==1023{println("pass")}}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("wanted only result marker: %v %q", err, out)
		}
	}
}

// Each generation passes three independently changing words to each
// leaf. The private channel fits inline, so no argument storage should
// remain live after the final join, even if the outer loop exits early.
func TestTreeSnapshotLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+`
var total atomic.Int64
for r:=range 256 {
 for i:=range 8 {
  wg.Go(func(){
   for j:=range 4 {
    wg.Go(func(){total.Add(int64(100*r+10*i+j))})
   }
  })
 }
 wg.Wait()
 if total.Load()!=int64((r+1)*(1600*r+1168)){return}
 if r==127{break}
}
println("pass")}`)
	compareOutputs(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 0)
	}
}

// Vary the number of roots across zero, partial and full generations.
// Count each descendant independently. A short drain can leave snapshots
// from the previous generation live on a later backedge.
func TestVariableTreeLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+`
var total atomic.Int64
var expected int64
for r:=range 128{
 n:=(r*7)%9
 if n<0||n>8{return}
 expected+=int64(n*(4*r+6)+2*n*(n-1))
 for i:=range n{
  wg.Go(func(){
   for j:=range 4{wg.Go(func(){total.Add(int64(r+i+j))})}
  })
 }
 wg.Wait()
 if total.Load()!=expected{return}
}
println("pass")}`)
	compareOutputs(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 0)
	}
}

func TestTaskScheduleTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+`
 c:=make(chan []byte,4)
 for i:=range 3{
  for j:=range 4{wg.Go(func(){b:=make([]byte,131073);b[1]=byte(i+j);c<-b[1:3:3]})}
  wg.Wait()
  for range 4{wg.Go(func(){b:=<-c;if len(b)==2{count.Add(int64(b[0]))}})}
  wg.Wait()
 }
 close(c)
 if count.Load()==30{println("ok")}
}`)
	checkProjection(t, dir, 131073, 12)
}

// The final worker unblocks all its siblings. A full cohort can park
// in each iteration, but every stack must be reusable after the join.
func TestJoinedStackReuse(t *testing.T) {
	t.Setenv("GOMAXPROCS", "1")
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
 const workers = %d
 gate:=make(chan int)
 for r:=range 32 {
  for i:=range workers {
   wg.Go(func(){
    if i==workers-1 {
     for range workers-1 {gate<-r}
    } else {
     count.Add(int64(<-gate))
    }
   })
  }
  wg.Wait()
 }
 if count.Load()==32*31/2*(workers-1){println("pass")}
}`, ownershipabi.InlineWorkers))
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	trace := ownershipMappingTrace(t, filepath.Join(dir, "app"), "pass\n")
	// One mapping for main, at most one per worker, matching releases
	// and the write. The trace reader checks each address and extent.
	if len(strings.Fields(trace)) > 2*(1+ownershipabi.InlineWorkers)+1 || !strings.HasSuffix(trace, " write -A") {
		t.Fatalf("unexpected stack lifetime: %s", trace)
	}
}
