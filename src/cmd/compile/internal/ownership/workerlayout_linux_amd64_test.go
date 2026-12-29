// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"debug/elf"
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Compare the logical allocation ledger with independently typed ELF
// arrays. The linker must seal the chosen layout before publication.
func workerBlockStride(t *testing.T, path string, want uintptr) uint64 {
	t.Helper()
	f, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	symbols, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	var workers, selections uint64
	found := false
	for _, s := range symbols {
		switch s.Name {
		case "runtime.ownershipWorkerG":
			workers = s.Size
		case "runtime.ownershipWorkerSelections":
			selections = s.Size
		case "runtime.ownershipWorkerFeatures":
			sec := f.Sections[s.Section]
			var data [8]byte
			if s.Size != 8 || sec.Flags&elf.SHF_WRITE != 0 {
				t.Fatalf("invalid worker features in %v", sec.Name)
			}
			if _, err := sec.ReadAt(data[:], int64(s.Value-sec.Addr)); err != nil {
				t.Fatal(err)
			}
			if got := f.ByteOrder.Uint64(data[:]); got != uint64(want) {
				t.Fatalf("worker features %03b, want %03b", got, want)
			}
			found = true
		}
	}
	if !found || workers == 0 || workers%ownershipabi.InlineWorkers != 0 {
		t.Fatal("missing worker layout")
	}
	stride := workers / ownershipabi.InlineWorkers
	if want&ownershipabi.WorkerSelect != 0 {
		if selections == 0 || selections%ownershipabi.InlineWorkers != 0 {
			t.Fatal("invalid selection array")
		}
		stride += selections / ownershipabi.InlineWorkers
	} else if want&ownershipabi.WorkerMasks != 0 {
		stride += 3 * 1024 / 8
	}
	return stride
}

// Exercise the first slot of a newly allocated block. The same G may
// need both a snapshot of descriptor masks and a timed channel offer.
func TestWorkerWaitStorage(t *testing.T) {
	overlay := ledgerOverlay(t)
	for features := uintptr(1); features <= ownershipabi.WorkerAll; features++ {
		t.Run(fmt.Sprintf("%03b", features), func(t *testing.T) {
			dir := setup(t)
			var imports, setupFD, body string
			if features&ownershipabi.WorkerSelect != 0 {
				imports += "import \"time\"\n"
			}
			if features&(ownershipabi.WorkerMasks|ownershipabi.WorkerEpoll) != 0 {
				imports += "import \"syscall\"\n"
			}
			if features&ownershipabi.WorkerMasks != 0 {
				body += `
     for {
      var tv syscall.Timeval
     tv.Usec=50
     var set syscall.FdSet
     n,e:=syscall.Select(1,&set,nil,nil,&tv)
     if e==syscall.EINTR{continue}
      if e!=nil||n!=0{return}
      break
     }
    `
			}
			if features&ownershipabi.WorkerEpoll != 0 {
				setupFD = `
     ep,err:=syscall.EpollCreate(1)
     if err!=nil{return}
     defer syscall.Close(ep)
    `
				body += `
     events:=make([]syscall.EpollEvent,1)
     for {
      ready,problem:=syscall.EpollWait(ep,events,1)
     if problem==syscall.EINTR{continue}
      if problem!=nil||ready!=0{return}
      break
     }
    `
			}
			if features&ownershipabi.WorkerSelect != 0 {
				body += `select{case v:=<-c:count.Add(int64(v));case <-time.After(time.Hour):return}`
			} else {
				body += `v:=<-c;count.Add(int64(v))`
			}
			write(t, dir, "main.go", strings.Replace(waitGroupSource, "import", imports+"import", 1)+setupFD+`
    c:=make(chan int)
    for i:=range 129{
     wg.Go(func(){
      if i==128{ `+body+` }else if i==0{c<-42}
     })
    }
    wg.Wait()
    println(count.Load())
   }`)
			if out, err := build(t, dir, "-ownership", overlay); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			app := filepath.Join(dir, "app")
			stride := workerBlockStride(t, app, features)
			out, err := testenv.Command(t, app).CombinedOutput()
			if err != nil {
				t.Fatal(err)
			}
			var blocks []uint64
			_, err = readLedger(bytes.NewReader(out), "42\n", func(g generation, _ uint64) {
				// The only other allocations are small channel and event buffers.
				if g.size >= 64*stride {
					blocks = append(blocks, g.size)
				}
			})
			if err != nil || !slices.Equal(blocks, []uint64{64 * stride, 128 * stride}) {
				t.Fatalf("blocks %v for stride %d, err %v", blocks, stride, err)
			}
		})
	}
}

// Keep one root alive across the whole stream. Each iteration retires a
// private snapshot and withdraws a timer. A launch-count-sized directory
// would cross the inline capacity many times even with one child in flight.
func TestWorkerSlotReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func child(c, done chan int, i, a, b int) {
	select {
	case c <- i+a+b:
	case <-time.After(time.Hour):
	}
}
func serve(c, done chan int) {
	for i := range 4096 {
		go child(c, done, i, i+1, i+2)
		if <-c != 3*i+3 { return }
	}
	done <- 1
}
func main() {
	c := make(chan int)
	done := make(chan int)
	go serve(c, done)
	select {
	case <-done: println("ok")
	case <-time.After(time.Hour):
	}
}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var snapshots, blocks int
		stride := workerBlockStride(t, filepath.Join(dir, "app"), ownershipabi.WorkerSelect)
		_, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			if g.size == 8 {
				snapshots++
			}
			if g.size >= ownershipabi.InlineWorkers*stride {
				blocks++
			}
		})
		if err != nil {
			return err
		}
		if snapshots != 4096 || blocks != 0 {
			return fmt.Errorf("got %d snapshots and %d overflow blocks, want 4096 and 0", snapshots, blocks)
		}
		return nil
	})
}
