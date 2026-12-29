// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOwnershipLedger(t *testing.T) {
	overlay := ledgerOverlay(t)
	for _, name := range []string{"formatrows", "status", "siblings", "branchworkers", "replace", "pointermap", "ownerfanin", "pointerreplace", "stringresult", "itoa", "join", "unwindheap", "workerappend", "workerheap", "pointerhandoff", "commit", "receivework", "waitgroup", "slicetasks", "freeze", "roundtrip", "trim", "bytetrim", "repeatjoin", "taskbatch", "temporaries", "nestedargs", "recordparse", "sharedread", "recordreplace", "take", "popchain", "packetdecode", "widegate", "widejoin", "joinedclose", "joinrelay", "threadrelay", "hexencode", "longjoin", "swapgate", "movebatch", "splitgate", "listgrow", "wordrange", "indexrotate", "fieldsplit", "recordsend", "workerchain"} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "main.go", string(src))
			if out, err := build(t, dir, "-ownership", overlay); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			pipe, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				pipe.Close()
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}()
			// The fixture assigns a distinct payload to each logical owner.
			// Account separately for the initial zero-filled receive slots.
			n := map[string]int{"siblings": 387, "branchworkers": 288, "swapgate": 256, "recordsend": 16384, "workerchain": 257, "threadrelay": 4, "joinrelay": 129, "joinedclose": 129, "replace": 1_000_001, "pointermap": 65_536, "ownerfanin": 131_072, "receivework": 4, "waitgroup": 4, "slicetasks": 4, "repeatjoin": 64, "taskbatch": 4097}[name]
			task := name == "threadrelay" || name == "waitgroup" || name == "slicetasks" || name == "repeatjoin" || name == "taskbatch"
			counts := make([]int, n)
			var retired uint64
			stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
				if name == "formatrows" {
					// Within a block, growth must retire each old buffer
					// before any subsequent generation is retired.
					retired++
					if g.id != retired {
						t.Fatalf("retired generation %d, want %d", g.id, retired)
					}
					return
				}
				if name == "status" {
					// The deferred check must release i before the outer
					// frame releases the handler's captured i+1.
					if want := retired/2 + retired%2; v != want || g.size != 8 {
						t.Fatalf("drop %d: got %d bytes with value %d, want 8 bytes with value %d", retired, g.size, v, want)
					}
					retired++
					return
				}
				if name == "indexrotate" && retired < 65536 {
					// Four consecutive stores target the same slot. On
					// revisiting a slot, its last write was 13 steps ago.
					i := retired
					var want uint64
					switch {
					case i%4 != 0:
						want = i - 1
					case i < 16:
						want = 5 + i/4
					default:
						want = i - 13
					}
					if g.size != 8 || v != want {
						t.Fatalf("store %d retired %+v with %d, want %d", i, g, v, want)
					}
					retired++
					return
				}
				if name == "movebatch" {
					if g.size == 8 {
						if v != retired^7 {
							t.Fatalf("payload %d retired at %d", v, retired)
						}
						retired++
					}
					return
				}
				if name == "recordsend" {
					switch g.size {
					case 16: // Inline record with its original array.
						if v >= uint64(n) {
							t.Fatalf("unexpected record sequence %d", v)
						}
						counts[v]++
					case 8: // Private backing array after the receiver grows it.
						if v>>8 != 0x04030200 {
							t.Fatalf("unexpected appended bytes %x", v)
						}
						retired++
					}
					return
				}
				if name == "packetdecode" {
					want := retired | (1<<17-retired)<<32
					if g.id != retired+1 || g.size != 8 || v != want {
						t.Fatalf("decode %d: generation %+v, value %x, want %x", retired, g, v, want)
					}
					retired++
					return
				}
				if name == "popchain" {
					// A node payload is three words. The backing arrays
					// have distinct sizes and are reused across batches.
					if g.size == 24 {
						if v != retired^255 {
							t.Fatalf("payload %d retired at %d", v, retired)
						}
						retired++
					}
					return
				}
				if name == "take" {
					// Each batch removes all its elements in reverse order.
					want := retired ^ 255
					if g.size != 8 || v != want || g.id != want+1 {
						t.Fatalf("pop %d: generation %+v with payload %d, want %d", retired, g, v, want)
					}
					retired++
					return
				}
				if name == "recordreplace" {
					// First replace the old parent and child. Promote the
					// new child, then retire it at the loop backedge.
					round := retired / 4
					k := [4]uint64{1, 0, 2, 3}[retired%4]
					if g.id != round*4+k+1 || g.size != 8 || v != round+k {
						t.Fatalf("retirement %d: generation %+v with value %d", retired, g, v)
					}
					retired++
					return
				}
				if name == "recordparse" {
					// The head dies after pair reads it. The tail survives
					// until continue or the read through its new binding.
					i := retired / 2
					k := retired % 2
					if g.id != 2*i+k+1 || g.size != 8 || v != i+k {
						t.Fatalf("drop %d: generation %+v with value %d", retired, g, v)
					}
					retired++
					return
				}
				if name == "nestedargs" {
					// Two iterations perform seven calls to cell. The
					// nested argument dies before the final argument
					// is evaluated. Only even rounds evaluate the guard.
					pair, k := retired/7, retired%7
					off := [7]uint64{1, 2, 0, 3, 5, 6, 4}[k]
					id := 7*pair + off + 1
					if g.id != id || g.size != 8 || v != 8*pair+off {
						t.Fatalf("drop %d: got generation %+v value %d, want %d with %d", retired, g, v, id, 8*pair+off)
					}
					retired++
					return
				}
				if name == "temporaries" {
					// Both arguments leave scope before record runs.
					// Their drops are in reverse evaluation order.
					i := retired / 3
					k := retired % 3
					want := [3]uint64{i + 1, i, 2*i + 1}
					id := 3*i + [3]uint64{2, 1, 3}[k]
					if g.id != id || g.size != 8 || v != want[k] {
						t.Fatalf("drop %d: got generation %+v value %d, want %d with %d", retired, g, v, id, want[k])
					}
					retired++
					return
				}
				// Each attempt acquires i and i+1, even when a later
				// operand fails and the second allocation is rolled back.
				if name == "commit" && (g.size != 8 || v != g.id/2) {
					t.Fatalf("generation %d released with payload %d", g.id, v)
				}
				if task && g.size != 16 {
					t.Fatalf("unexpected result size %d", g.size)
				}
				if n == 0 || !task && g.size != 8 {
					return
				}
				if v >= uint64(n) {
					t.Fatalf("generation %d, unexpected payload %d", g.id, v)
				}
				if name == "replace" && v != g.id-1 {
					t.Fatalf("generation %d released with payload %d", g.id, v)
				}
				if name == "taskbatch" && (g.id-1)/64 != v/64 {
					t.Fatalf("generation %d released index %d from another batch", g.id, v)
				}
				if name == "repeatjoin" && uint64(counts[v]) != (g.id-1)/uint64(n) {
					t.Fatalf("generation %d retired index %d after %d rounds", g.id, v, counts[v])
				}
				counts[v]++
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d generations, %d resizes, peaks of %d objects and %d bytes", stats.acquired, stats.resizes, stats.peakObjects, stats.peakBytes)
			if name == "status" && (retired != 2<<16 || stats.peakObjects != 2 || stats.peakBytes != 16 || stats.resizes != 0) {
				t.Fatalf("recovery drops %d, stats %+v", retired, stats)
			}
			if name == "sharedread" && (stats.acquired != 2 || stats.peakObjects != 2 || stats.peakBytes != 16 || stats.resizes != 0) {
				t.Fatalf("shared call storage: %+v", stats)
			}
			// Each payload remains queued through the last launch. The
			// two overflow blocks are released before the first receive.
			if (name == "joinedclose" || name == "joinrelay") && (stats.acquired != 131 || stats.peakObjects != 131 || stats.resizes != 0) {
				t.Fatalf("queued payloads and worker blocks: %+v", stats)
			}
			// Two values per suspended worker and one directory block.
			if name == "splitgate" && (stats.acquired != 3*64 || stats.peakObjects != 2*64+1 || stats.resizes != 0) {
				t.Fatalf("want input and array per worker plus one join: %+v", stats)
			}
			// The 256 blocks grow through 13 sizes. The last 217
			// need one more growth. Only the old and new arrays
			// may coexist, even with three calls per row.
			if name == "formatrows" && (stats.acquired != 13*256+217 || stats.peakObjects != 2 || stats.peakBytes != 12288 || stats.resizes != 0) {
				t.Fatalf("unexpected row buffers: %+v", stats)
			}
			if name == "listgrow" && (stats.acquired != 30876 || stats.peakObjects != 2 || stats.peakBytes != 7152 || stats.resizes != 0) {
				t.Fatalf("unexpected string list storage: %+v", stats)
			}
			// Each call has one outer range and two visited rows.
			// The second array must die before we start the next row,
			// including when an early return leaves both loops.
			if name == "wordrange" && (stats.acquired != 3*32768 || stats.peakObjects != 2 || stats.peakBytes != 96 || stats.resizes != 0) {
				t.Fatalf("unexpected nested range storage: %+v", stats)
			}
			if name == "indexrotate" && (retired != 65536 || stats.acquired != 65544 || stats.peakObjects != 9 || stats.peakBytes != 72 || stats.resizes != 0) {
				t.Fatalf("indexed store coverage: %+v with %d replacements", stats, retired)
			}
			// The split header array dies once payload has been copied
			// out. Its backing bytes remain live for the field views.
			if name == "fieldsplit" && (stats.acquired != 4*32768 || stats.peakObjects != 3 || stats.peakBytes != 80 || stats.resizes != 0) {
				t.Fatalf("unexpected split and field storage: %+v", stats)
			}
			// The 387 direct launches cross 64, 128 and 256 slots.
			// No parent stack or fourth directory block is needed.
			if (name == "siblings" || name == "branchworkers") && (stats.acquired != uint64(n)+3 || stats.peakObjects != stats.acquired || stats.resizes != 0) {
				t.Fatalf("sibling payloads and directory blocks: %+v", stats)
			}
			if name == "swapgate" && (stats.acquired != 257 || stats.peakObjects != 257 || stats.resizes != 0) {
				t.Fatalf("unexpected live worker payloads: %+v", stats)
			}
			if name == "widegate" || name == "widejoin" {
				// Both groups need slots in the blocks beginning at 64,
				// 128 and 256. Only the joined group also needs an
				// out-of-line completion buffer.
				want := uint64(3)
				if name == "widejoin" {
					want++
				}
				if stats.acquired != want || stats.peakObjects != want || stats.resizes != 0 {
					t.Fatalf("worker block lifetime: %+v", stats)
				}
			}
			// Each full output buffer must become the returned string
			// without a second allocation or a retained spare buffer.
			if name == "hexencode" && (stats.acquired != 4096 || stats.resizes != 0 || stats.peakObjects != 1 || stats.peakBytes != 2048) {
				t.Fatalf("hex output lifetime: %+v", stats)
			}
			if name == "packetdecode" && (retired != 1<<17 || stats.peakObjects != 1 || stats.peakBytes != 8 || stats.resizes != 0) {
				t.Fatalf("record decoder: %+v, retired %d", stats, retired)
			}
			if name == "popchain" && (retired != 1<<16 || stats.acquired != retired+6 || stats.peakObjects != 257 || stats.peakBytes != 8440 || stats.resizes != 0) {
				t.Fatalf("chain pops: %+v, retired %d", stats, retired)
			}
			if name == "take" && (retired != 1<<16 || stats.peakObjects != 256 || stats.peakBytes != 2048 || stats.resizes != 0) {
				t.Fatalf("pop and reuse: %+v", stats)
			}
			if name == "recordreplace" && (retired != 1<<18 || stats.peakObjects != 4 || stats.peakBytes != 32 || stats.resizes != 0) {
				t.Fatalf("record replacement: %+v", stats)
			}
			if name == "recordparse" && (retired != 1<<16 || stats.peakObjects != 2 || stats.peakBytes != 16 || stats.resizes != 0) {
				t.Fatalf("unexpected record footprint %+v", stats)
			}
			if name == "nestedargs" && (retired != 7<<14 || stats.peakObjects != 2 || stats.peakBytes != 16 || stats.resizes != 0) {
				t.Fatalf("unexpected nested operand footprint %+v", stats)
			}
			if name == "temporaries" && (retired != 3<<15 || stats.peakObjects != 2 || stats.peakBytes != 16 || stats.resizes != 0) {
				t.Fatalf("unexpected temporary result footprint %+v", stats)
			}
			if name == "bytetrim" && (stats.acquired != 1 || stats.peakBytes != 8193 || stats.resizes != 0) {
				t.Fatalf("unexpected allocation during byte trim %+v", stats)
			}
			if name == "trim" && (stats.acquired != 2 || stats.peakObjects != 2 || stats.peakBytes != 8202) {
				t.Fatalf("unexpected allocation during trim %+v", stats)
			}
			if name == "freeze" && (stats.acquired != 4096 || stats.peakObjects != 1 || stats.peakBytes != 8193 || stats.resizes != 0) {
				t.Fatalf("unexpected storage for transferred buffer %+v", stats)
			}
			if name == "roundtrip" && (stats.acquired != 4097 || stats.peakObjects != 2 || stats.peakBytes != 2*8193 || stats.resizes != 0) {
				t.Fatalf("unexpected storage for byte conversion %+v", stats)
			}
			if name == "movebatch" && (retired != 1<<17 || stats.acquired != 9<<14 || stats.peakObjects != 9 || stats.peakBytes != 128 || stats.resizes != 0) {
				t.Fatalf("record moves: %+v, retired %d", stats, retired)
			}
			// The queue holds 64 records. Each of the four readers may
			// hold a record and a grown array. Main may hold the next send.
			if name == "recordsend" && (retired != uint64(n) || stats.acquired != 2*uint64(n) || stats.resizes != 0 || stats.peakObjects > 64+4*2+1) {
				t.Fatalf("retired %d backing arrays for %d items, stats %+v", retired, n, stats)
			}
			// The leaf is dispatched directly for each forwarding chain.
			// Only the 64, 128 and 256 slot boundaries require blocks.
			if name == "workerchain" && (stats.acquired != uint64(n)+3 || stats.resizes != 0) {
				t.Fatalf("unexpected worker chain footprint %+v", stats)
			}
			if name == "longjoin" && (stats.acquired != 4096 || stats.peakObjects != 1 || stats.peakBytes != 2062 || stats.resizes != 0) {
				t.Fatalf("unexpected large join footprint %+v", stats)
			}
			if name == "join" && (stats.acquired != 300_000 || stats.peakObjects != 3 || stats.peakBytes != 28) {
				t.Fatalf("unexpected joined row footprint %+v", stats)
			}
			if name == "itoa" && (stats.acquired != 100_000 || stats.peakObjects != 1 || stats.peakBytes != 20) {
				t.Fatalf("unexpected decimal string footprint %+v", stats)
			}
			if name == "replace" && (stats.peakObjects != 2 || stats.peakBytes != 16) {
				t.Fatalf("unexpected replacement footprint %+v", stats)
			}
			if name == "commit" && (stats.acquired != 2<<18 || stats.peakObjects != 2 || stats.peakBytes != 16) {
				t.Fatalf("unexpected commit footprint %+v", stats)
			}
			if name == "threadrelay" && (stats.peakObjects != 4 || stats.peakBytes != 64 || stats.resizes != 0) {
				t.Fatalf("unexpected token storage %+v", stats)
			}
			if name == "receivework" && (stats.acquired != 4 || stats.peakObjects != 4 || stats.peakBytes != 32) {
				t.Fatalf("unexpected worker footprint %+v", stats)
			}
			batches := 1
			if name == "slicetasks" {
				batches = 2
			}
			if name == "repeatjoin" {
				batches = 128
			}
			if name == "taskbatch" && (stats.peakObjects > 64 || stats.peakBytes > 64*16) {
				t.Fatalf("unbounded batched task storage %+v", stats)
			}
			if task && (stats.acquired != uint64(n*batches) || stats.peakObjects > uint64(n) || stats.peakBytes > uint64(n*16)) {
				t.Fatalf("unexpected task footprint %+v", stats)
			}
			if name == "pointerhandoff" && stats.acquired != 1 {
				t.Fatalf("transfer allocated extra storage: %+v", stats)
			}
			for i, count := range counts {
				want := batches
				if name == "ownerfanin" && i == 0 {
					want += 64
				}
				if count != want {
					t.Fatalf("payload %d released %d times, want %d", i, count, want)
				}
			}
		})
	}
}

// Each allocation or release would emit a binary event before exit.
// The index and value share one scalar word, even for negative results.
func TestTaskWordLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
type Score int32
func main(){
	var wg sync.WaitGroup
	var a [64]Score
	for i:=range a{wg.Go(func(){a[i]=Score(i)+(-1<<31)})}
	wg.Wait()
	var b [64]bool
	for i:=range b{if a[i]!=Score(i)+(-1<<31){return};b[i]=true}
	if b[63]{println("ok")}
}`)
	if out, err := build(t, dir, "-ownership", ledgerOverlay(t)); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("unexpected allocation or output: %v %q", err, out)
	}
}

// One large parent allocation serves all batches. It stays live until
// the last result has been consumed, including the final short batch.
func TestTaskOwnerLedger(t *testing.T) {
	for _, name := range []string{"taskfields", "taskmatrix"} {
		t.Run(name, func(t *testing.T) { testTaskOwnerLedger(t, name) })
	}
}

// Both transforms keep 2050 words alive until the final batch joins.
// Only scalar arguments should cross into the tasks.
func testTaskOwnerLedger(t *testing.T, name string) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(120, len(out))])
		}
		const size = 2050 * 8
		var seen [4097]bool
		retired := 0
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			if g.id == 1 {
				if g.size != size || v != 18 || retired != len(seen) {
					t.Fatalf("owner %+v scale %d after %d tasks", g, v, retired)
				}
				return
			}
			if g.size != 16 || v >= uint64(len(seen)) || seen[v] || (g.id-2)/64 != v/64 {
				t.Fatalf("result %+v index %d", g, v)
			}
			seen[v] = true
			retired++
		})
		if err != nil || stats.acquired != 1+uint64(len(seen)) || stats.peakObjects > 65 || stats.peakBytes > size+64*16 || stats.resizes != 0 {
			t.Fatalf("task owner storage %+v: %v", stats, err)
		}
		t.Logf("%d results, peak %d objects and %d bytes", retired, stats.peakObjects, stats.peakBytes)
	}
}

// One parent allocation spans the worker phase. Each worker receives
// only a scalar snapshot. After the join a second allocation holds the
// result. Continue, break and return must each retire both owners.
func TestJoinedParentDrops(t *testing.T) {
	for _, exit := range []string{"break", "return"} {
		t.Run(exit, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func cell(n int)*[2050]int{
	p:=new([2050]int)
	p[0]=n
	return p
}
func main(){
	var wg sync.WaitGroup
	var a [4]int32
	for r:=range 7 {
		before:=cell(4*r+1)
		base:=before[0]-1
		for i:=range a {wg.Go(func(){a[i]=int32(base+i)})}
		wg.Wait()
		p:=cell(int(a[3]))
		if p[0]!=4*r+3||before[0]+2!=p[0]{return}
		if r<4{continue}
		println("ok")
		`+exit+`
	}
}`)
			overlay := ledgerOverlay(t)
			for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if err != nil {
					t.Fatalf("run %v: %v", flags, err)
				}
				stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
					if g.size != 2050*8 || v != 2*g.id-1 {
						t.Fatalf("bad parent release %+v value %d", g, v)
					}
				})
				if err != nil || stats.acquired != 10 || stats.released != 10 || stats.peakObjects != 2 {
					t.Fatalf("parent lifetimes %v: %+v %v", flags, stats, err)
				}
			}
		})
	}
}

// Each round produces two full batches and a singleton. Wide results
// travel in owned messages. Every batch must release all of its messages
// before a later batch can reuse the capture slots.
func TestJoinedBatchDrops(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
	var wg sync.WaitGroup
	var a [129]int
	for r:=range 7 {
		for i:=range a {wg.Go(func(){a[i]=129*r+i})}
		wg.Wait()
		for i,v:=range a {if v!=129*r+i{return}}
	}
	println("ok")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		var seen [7][129]bool
		var retired uint64
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, index uint64) {
			round := retired / 129
			if g.size != 16 || round >= 7 || index >= 129 || seen[round][index] || (g.id-1)/129 != round ||
				(g.id-1)%129/64 != index/64 || retired%129/64 != index/64 {
				t.Fatalf("retirement %d result %+v index %d", retired, g, index)
			}
			seen[round][index] = true
			retired++
		})
		if err != nil || retired != 7*129 || stats.acquired != retired || stats.peakObjects > 64 || stats.resizes != 0 {
			t.Fatalf("batch storage %+v: %v", stats, err)
		}
		t.Logf("%d results, peak %d objects and %d bytes", retired, stats.peakObjects, stats.peakBytes)
	}
}

// Each replacement must retire the old growth record before the next
// iteration starts. The source length can be zero while its capacity
// still refers to live heap storage.
func TestRecordGrowthRetirement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceRecordDecl+`
func main(){
	for i:=range 257{
		p:=new(Item)
		p.Data=append(p.Data,byte(i))
		p.Data=p.Data[:0]
		p=new(Item)
		p.Data=append(p.Data,byte(i+1))
		if head(p.Data)!=byte(i+1){return}
		p=new(Item)
		if len(p.Data)!=0{return}
	}
	println("ok")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			want := byte(g.id / 2)
			if g.size < 8 || v != uint64(want) {
				t.Fatalf("bad generation %+v value %d, want %d", g, v, want)
			}
		})
		if err != nil || stats.acquired != 514 || stats.released != 514 || stats.peakObjects != 1 || !bytes.HasSuffix(out, []byte("ok\n")) {
			t.Fatalf("slice replacements %+v: %v", stats, err)
		}
	}
}

// Each wait must retire the two overflow blocks before the next group
// starts. Reusing a live block or retaining it across the join would
// change the number, order or peak size of the allocations.
func TestWorkerBlockLedger(t *testing.T) {
	const phase = `
	for i:=range 129{
		wg.Go(func(){
			if i==0{c<-42}else if i==128{v:=<-c;count.Add(int64(v))}
		})
	}
	wg.Wait()
`
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+`c:=make(chan int)`+strings.Repeat(phase, 4)+`
	if count.Load()==4*42{println("ok")}
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		stride := workerBlockStride(t, filepath.Join(dir, "app"), 0)
		var retired uint64
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, _ uint64) {
			// Five channels require a separate table. The fourth
			// completion channel also needs its own buffer because
			// the user channel occupies one inline slot.
			if g.id <= 2 {
				if retired != 8 || g.id == 2 && g.size != 129*24 {
					t.Fatalf("unexpected channel allocation %+v after %d blocks", g, retired)
				}
				return
			}
			// No channel selection or descriptor waits are reachable.
			// Every overflow block must contain only worker records.
			slots := uint64(64) << (retired % 2)
			if g.id != retired+3 || g.size != slots*stride {
				t.Fatalf("block %d: %+v", retired, g)
			}
			retired++
		})
		if err != nil || retired != 8 || stats.acquired != 10 || stats.peakObjects != 4 || stats.resizes != 0 {
			t.Fatalf("blocks %d, stats %+v, err %v", retired, stats, err)
		}
		t.Logf("four phases, %d bytes per worker, peak %d bytes", stride, stats.peakBytes)
	}
}

// A single allocation record would change the output. Exercise signed,
// unsigned and boolean conversions across every bit of the input word.
func TestWordOutputLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 for i:=range 64{
  v:=uint64(1)<<uint(i)
  println(v)
  println(-int64(v))
  println(^v)
  println(i&1==0)
 }
}`)
	var want bytes.Buffer
	for i := range 64 {
		v := uint64(1) << uint(i)
		fmt.Fprintf(&want, "%d\n%d\n%d\n%t\n", v, -int64(v), ^v, i&1 == 0)
	}
	checkNoAllocations(t, dir, want.Bytes())
}

// Neither the receiver conversions nor the pair of forwarding calls
// needs a heap box. Check both optimized and unoptimized binaries.
func TestReaderPairLedger(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "readerpair", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := setup(t)
	write(t, dir, "main.go", string(src))
	checkNoAllocations(t, dir, []byte("ok\n"))
}

// Cancel after all children have acquired their payloads. Progressively
// move obligations from local variables into blocked sends and the FIFO.
// Check the complete set of retired payloads independently of exit order.
func TestSiblingCancellation(t *testing.T) {
	testSiblingCancellation(t, "siblings", 387)
}

func TestChildSnapshotCancellation(t *testing.T) {
	testSiblingCancellation(t, "splitwork", 256)
}

func TestConditionalChildCancellation(t *testing.T) {
	testSiblingCancellation(t, "branchworkers", 288)
}

func TestChildRangeCancellation(t *testing.T) {
	// Keep all payloads live across parent exit, then cancel at each
	// stage of the handoff. Skipped sites leave gaps between siblings.
	const program = `package main
func send(id int,ready chan<- int,start <-chan int,out chan<- *int){
 p:=new(id)
 ready<-*p
 <-start
 out<-p
}
func parent(n int,ready chan<- int,start <-chan int,out chan<- *int){
 for i:=range 4{
  for j:=range 8{
   if j&1!=0{continue}
   go send(n*16+i*4+j/2,ready,start,out)
  }
 }
}
func main(){
 ready:=make(chan int)
 start:=make(chan int)
 out:=make(chan *int)
 for n:=range 18{go parent(n,ready,start,out)}
 for range 288{<-ready}
`
	checkSiblingCancellation(t, program, 288, false)
}

// The root has no static iteration count. Hold every child's allocation
// across the next launch and cancel after different subsets have sent.
func TestChildStreamCancellation(t *testing.T) {
	const program = `package main
func send(id int,ready chan<- int,start <-chan int,out chan<- *int) {
	p:=new(id)
	ready<-*p
	<-start
	out<-p
}
func stream(n int,ready chan<- int,start <-chan int,out chan<- *int) {
	for i:=range n { go send(i,ready,start,out) }
}
func main() {
	ready:=make(chan int)
	start:=make(chan int)
	out:=make(chan *int)
	go stream(288,ready,start,out)
	for range 288 { <-ready }
`
	checkSiblingCancellation(t, program, 288, false)
}

func testSiblingCancellation(t *testing.T, name string, children int) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	prefix, _, ok := strings.Cut(string(src), "for range children {\n\t\tstart <- 1")
	if !ok || strings.Count(prefix, "make(chan *int)") != 1 {
		t.Fatal("missing sibling barrier")
	}
	checkSiblingCancellation(t, prefix, children, name == "siblings")
}

func checkSiblingCancellation(t *testing.T, prefix string, children int, extraBlock bool) {
	t.Helper()
	overlay := ledgerOverlay(t)
	for _, tc := range []struct {
		name            string
		started, buffer int
	}{
		{"receivers", 0, 0},
		{"mixed", 17, 0},
		{"senders", children, 0},
		{"buffered", children, 7},
		{"partial", 17, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := prefix
			if tc.buffer != 0 {
				source = strings.Replace(source, "make(chan *int)", fmt.Sprintf("make(chan *int,%d)", tc.buffer), 1)
			}
			source += fmt.Sprintf("for range %d {start<-1}\nprintln(\x22done\x22)\n}", tc.started)
			write(t, dir, "main.go", source)
			for profile, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if err != nil {
					t.Fatal(err)
				}
				seen := make([]bool, children)
				retired := 0
				stats, err := readLedger(bytes.NewReader(out), "done\n", func(g generation, v uint64) {
					if g.size != 8 {
						return
					}
					if v >= uint64(len(seen)) || seen[v] {
						t.Fatalf("invalid or repeated payload %d", v)
					}
					seen[v] = true
					retired++
				})
				// All workloads cross slots 64, 128 and 256. Only
				// the unoptimized unconditional siblings retain enough
				// parents to need a fourth block at slot 512.
				peak := uint64(len(seen) + 3)
				if extraBlock && profile != 0 {
					peak++
				}
				if err != nil || retired != len(seen) || stats.acquired != peak || stats.peakObjects != peak || stats.resizes != 0 {
					t.Fatalf("%d retired, stats %+v, err %v", retired, stats, err)
				}
			}
		})
	}
}

// One fresh value moves to the receiver and one stays with the
// producer. Track both independently of which arm wins or resumes first.
func TestFreshSendLedger(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "freshselect", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(120, len(out))])
		}
		const allocations = 2 * 4096
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			if g.size != 8 || g.id != v+1 {
				t.Fatalf("wrong payload %d in %+v", v, g)
			}
		})
		// At most the two pending operands and a previous receive.
		if err != nil || stats.acquired != allocations || stats.peakObjects > 3 || stats.resizes != 0 {
			t.Fatalf("select storage %+v: %v", stats, err)
		}
		t.Logf("%d payloads, peak %d objects and %d bytes", stats.acquired, stats.peakObjects, stats.peakBytes)
	}
}

// The third initializer panics before its allocation. No send can
// commit, even if the peer is already waiting for the first payload.
func TestFreshSendUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func wait(a,b chan *int){
	select{case <-a:println("committed");case <-b:println("committed")}
}
func main(){
	a:=make(chan *int)
	b:=make(chan *int)
	go wait(a,b)
	defer func(){if recover()!=nil{println("ok")}}()
	n:=0
	select{
	case a<-new(42):
	case b<-new(43):
	case a<-new(1/n):
	}
}`)
	compareOutputs(t, dir, "ok\n")
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(120, len(out))])
		}
		want := uint64(2)
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			if g.id != want || g.size != 8 || v != 41+want {
				t.Fatalf("release %+v with %d, want generation %d", g, v, want)
			}
			want--
		})
		if err != nil || stats.acquired != 2 || stats.peakObjects != 2 || want != 0 {
			t.Fatalf("unwind ledger %+v: %v", stats, err)
		}
	}
}

// A nested link can finish before a later field of the outer node.
// At a fault, independent operands and the already appended suffix
// belong to different cleanup paths. Count each payload on retirement.
func TestChainLiteralUnwind(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []uint64
	}{
		{"first", `h:=&Node{new(11/d),&Node{new(22),nil}}`, nil},
		{"before link", `h:=&Node{new(11),&Node{new(22),&Node{new(33/d),nil}}}`, []uint64{11, 22}},
		{"after link", `h:=&Node{next:&Node{new(22),&Node{new(33),nil}},n:new(11/d)}`, []uint64{22, 33}},
		{"both", `h:=&Node{new(11),&Node{next:&Node{new(33),nil},n:new(22/d)}}`, []uint64{11, 33}},
		{"extend", `h:=&Node{new(11),nil};h=&Node{new(22),&Node{new(33/d),h}}`, []uint64{11, 22}},
		{"replace", `h:=&Node{new(11),nil};h=&Node{next:&Node{new(33),nil},n:new(22/d)}`, []uint64{11, 33}},
		// Require real owners in the first case. The second checks that
		// a panic after replacement also works with inline payloads.
		{"borrowed head", `var h *Node;h=&Node{cell(11),&Node{cell(22),nil}};p:=h;if p!=nil{q:=p;if *q.n!=11{return};h=h.next};panic(d)`, []uint64{11, 22}},
		{"borrowed initializer", `var h *Node;h=&Node{cell(11),nil};p:=h;if p!=nil{h=&Node{new(22),&Node{new(*p.n/d),p}}}`, []uint64{11, 22}},
		{"replace twice", `var h *Node;h=&Node{cell(11),&Node{cell(22),nil}};h=&Node{n:cell(33)};panic(d)`, []uint64{11, 22, 33}},
		{"inline replacement", `var h *Node;h=&Node{new(11),&Node{new(22),nil}};h=&Node{n:new(33)};panic(d)`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Node struct{n *int;next *Node}
func cell(i int)*int{return new(i)}
func main(){
	defer func(){if recover()!=nil{println("ok")}}()
	d:=0
	`+tc.body+`
	if h!=nil{println(*h.n)}
}`)
			compareOutputs(t, dir, "ok\n")
			if len(tc.want) == 0 {
				checkNoAllocations(t, dir, []byte("ok\n"))
				return
			}
			overlay := ledgerOverlay(t)
			for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if err != nil {
					t.Fatalf("run: %v %q", err, out[:min(120, len(out))])
				}
				seen := make(map[uint64]int)
				stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
					if g.size == 8 && (v == 11 || v == 22 || v == 33) {
						seen[v]++
					}
				})
				if err != nil || len(seen) != len(tc.want) {
					t.Fatalf("retired %v, want %v, stats %+v: %v", seen, tc.want, stats, err)
				}
				for _, v := range tc.want {
					if seen[v] != 1 {
						t.Fatalf("payload %d released %d times", v, seen[v])
					}
				}
			}
		})
	}
}

func TestChainLiteralLedger(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "linkinit", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(120, len(out))])
		}
		// The payloads retire in reverse order within each group of
		// eight. Storage for the link sequence contains addresses.
		const base = 1 << 52
		var count uint64
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			if g.size == 8 && v >= base {
				if want := base + (count ^ 7); v != want {
					t.Fatalf("retired payload %d, want %d", v, want)
				}
				count++
			}
		})
		if err != nil || count != 1<<16 {
			t.Fatalf("retired %d payloads, stats %+v: %v", count, stats, err)
		}
		t.Logf("%d payloads, peak %d objects and %d bytes", count, stats.peakObjects, stats.peakBytes)
	}
}

func TestChannelWordLedger(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "recordchan", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	compareOutputs(t, dir, "ok\n")
	checkNoAllocations(t, dir, []byte("ok\n"))
}

// Replacing a packed record does not allocate. Only growth can create
// another table, and only the old and new tables can be live together.
func TestMapWordLedger(t *testing.T) {
	for _, tc := range []struct {
		name     string
		capacity uint64
		files    []string
	}{
		{"recordmap", 4096, []string{"main.go"}},
		{"recoverymap", 4096, []string{"main.go"}},
		{"meters", 1024, []string{"go.mod", "main.go", "leaf/packet.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			for _, file := range tc.files {
				src, err := os.ReadFile(filepath.Join("testdata", "bench", tc.name, file))
				if err != nil {
					t.Fatal(err)
				}
				write(t, dir, file, string(src))
			}
			checkProfiles(t, dir, "ok\n")
			checkTableGrowth(t, dir, tc.capacity)
		})
	}
}

func checkTableGrowth(t *testing.T, dir string, limit uint64) {
	t.Helper()
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(120, len(out))])
		}
		capacity := uint64(1)
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, _ uint64) {
			// The first eight slots have inline key/value pairs.
			// Larger tables reserve two nodes and a root per slot.
			stride := uint64(16)
			if capacity > 8 {
				stride = 56
			}
			if g.size != stride*capacity {
				t.Fatalf("retired %+v at capacity %d", g, capacity)
			}
			capacity *= 2
		})
		if err != nil || capacity != 2*limit || stats.peakObjects != 2 || stats.resizes != 0 || stats.peakBytes != 56*(limit/2+limit) {
			t.Fatalf("table lifetime %+v, next capacity %d: %v", stats, capacity, err)
		}
	}
}

// A clone must own distinct storage even when no mutation of the input
// is visible. Matching the result length alone would also accept a relay.
func TestTextCloneLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
import "bytes"
func main(){
 src:=make([]byte,3)
 src[0]=1
 for range 1024{
    b:=bytes.Clone(src)
    x:=strings.Clone("copy")
    y:=strings.Clone("")
    if len(b)!=3 || b[0]!=1 || x!="copy" || len(y)!=0{return}
    b[0]=2
 }
 println("ok")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(len(out), 160)])
		}
		sizes := make(map[uint64]int)
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, _ uint64) { sizes[g.size]++ })
		if err != nil || stats.acquired != 2048 || sizes[8] != 1024 || sizes[4] != 1024 {
			t.Fatalf("clones: %+v sizes %v: %v", stats, sizes, err)
		}
	}
}

// Stream long traces so the test driver holds only the live generations.
// A failed check closes the pipe before waiting for the writer.
func benchmarkLedger(t *testing.T, name string, check func(io.Reader) error) {
	t.Helper()
	benchmarkLedgerFiles(t, name, check, "main.go")
}

func benchmarkLedgerFiles(t *testing.T, name string, check func(io.Reader) error, files ...string) {
	t.Helper()
	dir := setup(t)
	for _, file := range files {
		src, err := os.ReadFile(filepath.Join("testdata", "bench", name, file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(src))
	}
	checkLedgerProfiles(t, dir, check)
}

func checkLedgerProfiles(t *testing.T, dir string, check func(io.Reader) error) {
	t.Helper()
	checkLedgerOverlay(t, dir, ledgerOverlay(t), check)
}

func checkLedgerOverlay(t *testing.T, dir, overlay string, check func(io.Reader) error) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		pipe, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		err = check(pipe)
		pipe.Close()
		if wait := cmd.Wait(); wait != nil || err != nil {
			t.Fatalf("%v: %v, wait: %v", flags, err, wait)
		}
	}
}

// The first two generations in each frame are live before evaluation.
// Every RHS must execute before the bounds check. Only the presence
// of an indexed value is observable, so its allocation can end before
// the next RHS. Both new pointer values can overlap the original pair.
func TestPartialStoreLedger(t *testing.T) {
	benchmarkLedger(t, "partial", func(pipe io.Reader) error {
		var retired uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if !t.Failed() && (g.size != 8 || v != (g.id-1)%6+1 || (g.id-1)/6 != retired/6) {
				t.Errorf("retirement %d: got %+v with value %d", retired, g, v)
			}
			retired++
		})
		if err != nil || stats.acquired != 6*65536 || stats.peakObjects != 4 || stats.peakBytes != 32 {
			return fmt.Errorf("ledger %+v: %v", stats, err)
		}
		return nil
	})
}

// The first 256 inserts displace nothing. Every subsequent replacement
// retires the oldest payload, then deletion drains the last 256 in order.
func TestEntryUpdateLedger(t *testing.T) {
	benchmarkLedger(t, "entryupdate", func(pipe io.Reader) error {
		var retired uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			// The 24-byte payload cannot be confused with either table.
			if g.size != 24 {
				return
			}
			if v != retired && !t.Failed() {
				t.Errorf("retirement %d: got value %d", retired, v)
			}
			retired++
		})
		// The index and slot arrays are live with 256 entries and one
		// fresh replacement. Growth takes place at lower occupancies.
		if err != nil || retired != 65536 || stats.peakObjects != 259 {
			return fmt.Errorf("retired %d payloads, ledger %+v: %v", retired, stats, err)
		}
		t.Logf("%d retirements, peak %d objects and %d bytes", retired, stats.peakObjects, stats.peakBytes)
		return nil
	})
}

// The second initializer can fail after the first owner is acquired.
// The implicit lock and the outer record require no heap storage.
func TestSyncRecordLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
type state struct {mu sync.Mutex; a,b *int}
func cell(n int)*int{return new(n)}
func main(){
	defer func(){if recover()!=nil{println("ok")}}()
	d:=0
	s:=&state{b:cell(22),a:cell(11/d)}
	println(*s.a,*s.b)
}`)
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if g.size != 8 || v != 22 {
				t.Errorf("retired %+v with value %d", g, v)
			}
		})
		if err != nil || stats.acquired != 1 || stats.peakBytes != 8 {
			return fmt.Errorf("ledger %+v: %v", stats, err)
		}
		return nil
	})
}

func TestFieldSplitLedger(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "fields", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	checkProfiles(t, dir, "ok\n")
	checkNoAllocations(t, dir, []byte("ok\n"))
}

// Each call owns the buffer. A miss returns before the second lookup.
// A hit uses both descendants up to the last write through the suffix.
func TestFrameTupleLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func field(s,sep []byte)(int,[]byte,bool,[]byte){
 m,b,end:=bytes.CutLast(s,sep)
 return len(m),m,end,b
}
func run(found bool)bool{
	line:=make([]byte,131073)
	if found{
		line[1]=':'
		line[131071]=':'
	}
	sep:=[]byte{':'}
	a,tail,ok:=bytes.Cut(line,sep)
	if !ok{return !found && tail==nil && len(a)==131073}
	n,_,end,b:=field(tail,sep)
	if !end || len(a)!=1 || len(b)!=1 || n!=131069 {return false}
	a[0]='A'
	b[0]='B'
	return line[0]=='A' && line[131072]=='B'
}
func main(){
	for range 32 {
		if !run(false) || !run(true){return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, word uint64) {
			if g.size != 131073 || g.id%2 == 0 && word != ('A'|':'<<8) || g.id%2 != 0 && word != 0 {
				t.Errorf("unexpected retirement %+v with prefix %#x", g, word)
			}
		})
		if err != nil || stats.acquired != 64 || stats.peakObjects != 1 || stats.peakBytes != 131073 {
			t.Fatalf("ledger %+v: %v", stats, err)
		}
	}
}

// Each iteration keeps two independent strings live. A conversion
// that copied the entire intermediate slice would add a third binding.
func TestRepeatCloneLedger(t *testing.T) {
	benchmarkLedger(t, "repeattext", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, word uint64) {
			want := 4 * (4096 + (g.id-1)/2)
			if (g.size != want || word != 0x7aff00617aff0061) && !t.Failed() {
				t.Errorf("retired %+v with prefix %#x, want size %d", g, word, want)
			}
		})
		if err != nil || stats.acquired != 2048 || stats.resizes != 0 || stats.peakObjects != 2 || stats.peakBytes != 8*(4096+1023) {
			return fmt.Errorf("repeat and clone ledger %+v: %v", stats, err)
		}
		return nil
	})
}

func TestRepeatCloneMappings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func main(){
	for i:=range 64 {
		s:=strings.Repeat("ab",8192+i)
		t:=strings.Clone(s)
		if len(t)!=2*(8192+i) || s!=t{return}
	}
	println("pass")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		// Debug code can require a separate main stack. Its 32 KiB
		// reservation cannot be confused with a 16,384–16,510 byte string.
		events := ownershipMappingTrace(t, filepath.Join(dir, "app"), "pass\n")
		if events != "write" && events != "A write -A" {
			t.Fatalf("unexpected mapping events %q", events)
		}
	}
}

// Only the ordinary Writer path needs a fresh copy. The StringWriter
// path borrows the original text. Neither may retain a previous buffer.
func TestOptionalWriterLedger(t *testing.T) {
	benchmarkLedger(t, "textsink", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, word uint64) {
			if (g.size != 64 || word != 0x4847464544434241) && !t.Failed() {
				t.Errorf("retired %+v with prefix %#x", g, word)
			}
		})
		if err != nil || stats.acquired != 32768 || stats.resizes != 0 || stats.peakObjects != 1 || stats.peakBytes != 64 {
			return fmt.Errorf("writer ledger %+v: %v", stats, err)
		}
		return nil
	})
}

func TestCallbackLedger(t *testing.T) {
	checkAllocationFreeBenchmarks(t, "boundfn", "searchfn", "reversefn", "filterfn")
}

const storedCounter = `package source
import "io"
type Counter struct{ Value int }
func New(n int)*Counter{c:=new(Counter);c.Value=n;return c}
func(c *Counter) Read(b []byte)(int,error){
 if len(b)==0{return 0,io.ErrShortBuffer}
 b[0]=byte(c.Value)
 c.Value++
 return 1,nil
}
type Source struct{Reader io.Reader}
func Take(r io.Reader,b []byte)(int,error){return r.Read(b)}
`

// The caller owns an allocation from another package. Passing a copy of
// its stored interface through a helper cannot add a release. The ledger
// must see the final write even when control leaves via panic.
func TestStoredReceiverLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "source/source.go", storedCounter)
	write(t, dir, "main.go", `package main
import "example.org/check/source"
type record struct{Stream source.Source}
func step(n int)(result int){
 defer func(){if recover()!=nil{result=1}}()
 c:=source.New(n)
 row:=record{Stream:source.Source{Reader:c}}
 r:=row.Stream.Reader
 b:=make([]byte,1)
 k,e:=source.Take(r,b)
 if e!=nil||k!=1||b[0]!=byte(n){return}
 if n%2==0{panic("stop")}
 m,x:=row.Stream.Reader.Read(b)
 if x!=nil||m!=1||b[0]!=byte(n+1){return}
 return 2
}
func main(){
 for i:=range 256{if step(i)!=1+i%2{return}}
 println("ok")
}
`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		var count uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if !t.Failed() && (g.size != 8 || g.id != count+1 || v != count+1+count%2) {
				t.Errorf("iteration %d retired %+v with value %d", count, g, v)
			}
			count++
		})
		if err != nil || count != 256 || stats.peakObjects != 1 || stats.peakBytes != 8 {
			return fmt.Errorf("retired %d objects, ledger %+v: %v", count, stats, err)
		}
		return nil
	})
}

func TestCopyIOLedger(t *testing.T) {
	checkAllocationFreeBenchmarks(t, "copyio", "copybuffer", "discardio", "fillworker", "readtext", "readbytes")
}

func TestLocalAssignmentLedger(t *testing.T) {
	checkAllocationFreeBenchmarks(t, "recoverbranch", "recordshift")
}

func checkAllocationFreeBenchmarks(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "main.go", string(src))
			checkProfiles(t, dir, "ok\n")
			checkNoAllocations(t, dir, []byte("ok\n"))
		})
	}
}

// Two workers copy 12,288 blocks through imported reader and writer
// methods. Neither arguments nor scratch buffers should reach the heap.
func TestFiniteStreamLedger(t *testing.T) {
	dir := setup(t)
	writeFiniteStream(t, dir)
	checkNoAllocations(t, dir, []byte("pass\n"))
}

// The sender lends a slice to fill and then moves the whole packet.
// The receiver extends its view to capacity. The inline array and the
// record must retire as a single generation, even with two receivers.
func TestPacketViewLedger(t *testing.T) {
	benchmarkLedger(t, "viewpipe", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, word uint64) {
			if (g.size != 4104 || g.id != word+1) && !t.Failed() {
				t.Errorf("packet %d retired as %+v", word, g)
			}
		})
		// One producer, four buffered packets and one per consumer.
		if err != nil || stats.acquired != 1<<14 || stats.released != 1<<14 || stats.peakObjects > 7 || stats.resizes != 0 {
			return fmt.Errorf("packet ledger %+v: %v", stats, err)
		}
		return nil
	})
}

// Both arms offer the same packet. Only the winning arm can transfer
// its generation. The final close must not deliver another record.
func TestSelectedPacketLedger(t *testing.T) {
	benchmarkLedgerFiles(t, "packetselect", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, word uint64) {
			if (g.size != 16 || g.id != word+1) && !t.Failed() {
				t.Errorf("frame %d retired as %+v", word, g)
			}
		})
		if err != nil || stats.acquired != 1<<15 || stats.released != 1<<15 || stats.peakObjects > 2 || stats.resizes != 0 {
			return fmt.Errorf("selected packet ledger %+v: %v", stats, err)
		}
		return nil
	}, "go.mod", "main.go", "frame/frame.go")
}

// The list never exceeds the private eight-word reserve. Neither the
// scalar payloads nor the backing store should require heap storage.
func TestChainInlineLedger(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "prefixinit", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := setup(t)
	write(t, dir, "main.go", string(src))
	checkNoAllocations(t, dir, []byte("ok\n"))
}

// A list discarded by replacement and the later list consumed by pops
// both own their payloads. Track the contents independently of address
// reuse or changes in the capacity of the backing store.
func TestChainReplacementLedger(t *testing.T) {
	// Keep the factory boundary so that pointer cleanup is exercised even
	// when literal new(value) payloads would be stored directly.
	src, err := os.ReadFile(filepath.Join("testdata", "bench", "prefixinit", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, source string }{
		{"direct", string(src)},
		{"reborrow", strings.Replace(string(src), "if *h.data != v+n", "p:=h;q:=p;if *q.data != v+n", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			if tc.name == "reborrow" && tc.source == string(src) {
				t.Fatal("missing list traversal")
			}
			write(t, dir, "main.go", strings.ReplaceAll(tc.source, "new(", "cell(")+`
func cell(n int)*int{return new(n)}
`)
			checkChainReleases(t, dir)
		})
	}
}

func checkChainReleases(t *testing.T, dir string) {
	t.Helper()
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		const base = 1 << 52
		var seen [1 << 16]bool
		retired := 0
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if g.size != 8 || v < base {
				return
			}
			k := v - base
			if k >= uint64(len(seen)) || seen[k] || int(k/8) != retired/8 {
				if !t.Failed() {
					t.Errorf("retirement %d: got %+v value %d", retired, g, v)
				}
				return
			}
			seen[k] = true
			retired++
		})
		if err != nil || retired != len(seen) || stats.peakObjects > 7 {
			return fmt.Errorf("released %d payloads, ledger %+v: %v", retired, stats, err)
		}
		t.Logf("released %d payloads, peak %d objects", retired, stats.peakObjects)
		return nil
	})
}

// A loop-local selector has no allocation or release of its own. The
// modified payload alternates. Both roots retire before the next pair.
func TestIterationLoanLedger(t *testing.T) {
	benchmarkLedger(t, "pickslot", func(pipe io.Reader) error {
		var count uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			i, slot := count/2, 1-count%2
			want := 4*i + 2*slot
			if i%2 == slot {
				want++
			}
			if !t.Failed() && (g.size != 8 || v != want || g.id != 2*i+slot+1) {
				t.Errorf("retirement %d: got %+v with value %d, want %d", count, g, v, want)
			}
			count++
		})
		if err != nil || count != 1<<17 || stats.peakObjects != 2 || stats.peakBytes != 16 {
			return fmt.Errorf("released %d objects, ledger %+v: %v", count, stats, err)
		}
		return nil
	})
}

func TestDeferredCloseLedger(t *testing.T) {
	benchmarkLedger(t, "deferpipe", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if !t.Failed() && (g.size != 8 || g.id != v+1) {
				t.Errorf("message %d retired as %+v", v, g)
			}
		})
		// One in each frame and up to four queued.
		if err != nil || stats.acquired != 1<<15 || stats.released != 1<<15 || stats.peakObjects > 6 {
			return fmt.Errorf("deferred close ledger %+v: %v", stats, err)
		}
		return nil
	})
}

// At the signal the queue owns four messages and the producer owns a
// fifth. When main returns neither a blocked send nor the registered
// defer can reclaim a message twice.
func TestDeferredCloseCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(out chan<- *int,ready chan<- int){
	defer close(out)
	for i:=range 4{p:=new(i);out<-p}
	p:=new(4)
	ready<-1
	out<-p
}
func main(){out:=make(chan *int,4);ready:=make(chan int);go send(out,ready);if <-ready==1{println("ok")}}`)
	checkFiveMessages(t, dir, 8)
}

func checkFiveMessages(t *testing.T, dir string, size uint64) {
	t.Helper()
	checkLedgerOverlay(t, dir, runtimeLedger(t, true), func(input io.Reader) error {
		moves := newChannelMoves(size)
		stats, err := readLifetimeEvents(input, "ok\n", func(g generation, v uint64) {
			if g.size != size || g.id != v+1 {
				t.Errorf("message %d retired as %+v", v, g)
			}
		}, moves)
		if err != nil {
			return err
		}
		if stats.acquired != 5 || stats.released != 5 || stats.peakObjects != 5 {
			return fmt.Errorf("cancellation ledger %+v", stats)
		}
		return moves.check(5)
	})
}

// A deletion, a replacement and a clear release four distinct objects
// in each invocation. Check the original insertion order and exactly
// which generations changed through the selected pointer.
func TestEntrySelectionLedger(t *testing.T) {
	benchmarkLedger(t, "tablepick", func(pipe io.Reader) error {
		var count uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			frame, index := count/4, count%4
			want := 8*frame + 2*index
			if index == frame%2 || index == 2 {
				want++
			}
			if !t.Failed() && (g.id != count+1 || g.size != 8 || v != want) {
				t.Errorf("release %d: got %+v with value %d, want %d", count, g, v, want)
			}
			count++
		})
		if err != nil || count != 1<<16 || stats.peakObjects != 3 || stats.peakBytes != 24 {
			return fmt.Errorf("released %d payloads, ledger %+v: %v", count, stats, err)
		}
		return nil
	})
}

func TestSliceTransferLedger(t *testing.T) {
	benchmarkLedger(t, "slicepipe", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if !t.Failed() && (g.size != 32 || g.id != v+1) {
				t.Errorf("slice %d retired as %+v", v, g)
			}
		})
		// One in the sender, four buffered, and one in each receiver.
		if err != nil || stats.acquired != 1<<15 || stats.released != 1<<15 || stats.peakObjects > 7 || stats.resizes != 0 {
			return fmt.Errorf("slice ledger %+v: %v", stats, err)
		}
		return nil
	})
}

// At shutdown, one slice is held by the worker and four by the channel.
// A closed or unchosen operation must never gain an extra release.
func TestSliceTransferCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(in <-chan []uint64,ready chan<- int,stop <-chan int){
	s:= <-in
	ready<-int(s[0])
	<-stop
	_=s[1]
}
func main(){
	in:=make(chan []uint64,4)
	ready:=make(chan int)
	stop:=make(chan int)
	go worker(in,ready,stop)
	for i:=range 5{
		s:=make([]uint64,2,4)
		s[0]=uint64(i)
		in<-s
	}
	if <-ready==0{println("ok")}
}`)
	checkFiveMessages(t, dir, 32)
}

// Each sequence number travels through two FIFO queues with different
// element types. Releases within each stream retain their order, even
// when execution of the two stages interleaves.
func TestWorkerPipelineLedger(t *testing.T) {
	benchmarkLedger(t, "workerpipe", func(pipe io.Reader) error {
		var counts [2]uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			slot := 0
			if g.size == 32 {
				slot = 1
			} else if g.size != 16 {
				t.Errorf("unexpected allocation %+v", g)
				return
			}
			if !t.Failed() && counts[slot] != v {
				t.Errorf("stream %d: retired %d, want %d", slot, v, counts[slot])
			}
			counts[slot]++
		})
		// Up to four records and three slices can be live, counting
		// both queue slots and the allocation held by each endpoint.
		if err != nil || counts != [2]uint64{1 << 14, 1 << 14} || stats.peakObjects > 7 || stats.peakBytes > 160 || stats.resizes != 0 {
			return fmt.Errorf("pipeline counts %v ledger %+v: %v", counts, stats, err)
		}
		return nil
	})
}

func TestWorkerSliceCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(out chan<- []uint64, ready chan<- int){
	defer close(out)
	for i:=range 4{
		s:=make([]uint64,2,4)
		s[0]=uint64(i)
		out<-s
	}
	s:=make([]uint64,2,4)
	s[0]=4
	ready<-1
	out<-s
}
func main(){
	out:=make(chan []uint64,4)
	ready:=make(chan int)
	go produce(out,ready)
	if <-ready==1{println("ok")}
}`)
	checkFiveMessages(t, dir, 32)
}

// A single allocation passes through three queues and two invocations
// of the same worker. The last receiver must see both increments.
func TestForwardPipelineLedger(t *testing.T) {
	benchmarkLedger(t, "forwardpipe", func(pipe io.Reader) error {
		var n uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			n++
			if !t.Failed() && (g.id != n || g.size != 32 || v != n+1) {
				t.Errorf("item %d retired as %+v with value %d", n, g, v)
			}
		})
		// Six queue slots and four frames. No intermediate copies.
		if err != nil || n != 1<<15 || stats.peakObjects > 10 || stats.resizes != 0 {
			return fmt.Errorf("forwarded %d payloads, ledger %+v: %v", n, stats, err)
		}
		return nil
	})
}

// Neither stage can make further progress once main observes both
// signals. Exactly b messages are in the output queue, one has been
// changed by the forwarder, a are in the input queue and the producer
// still has its final allocation. Check the ownership boundary by
// inspecting the contents at release, independently of release order.
func TestForwardShutdown(t *testing.T) {
	overlay := ledgerOverlay(t)
	for a := range 3 {
		for b := range 3 {
			t.Run(fmt.Sprintf("%d/%d", a, b), func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "main.go", fmt.Sprintf(`package main
const a,b=%d,%d
func produce(out chan<- []uint64,ready chan<- int){
	defer close(out)
	for i:=range a+b+2{
		s:=make([]uint64,2,4)
		s[0]=uint64(i)
		if i==a+b+1{ready<-1}
		out<-s
	}
}
func forward(in <-chan []uint64,out chan<- []uint64,ready chan<- int){
	defer close(out)
	for s:=range in{
		s[0]+=100
		if s[0]==100+b{ready<-2}
		out<-s
	}
}
func main(){
	in:=make(chan []uint64,a)
	out:=make(chan []uint64,b)
	ready:=make(chan int,2)
	go forward(in,out,ready)
	go produce(in,ready)
	x:= <-ready
	y:= <-ready
	if x+y==3{println("ok")}
}`, a, b))
				for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
					if out, err := build(t, dir, flags...); err != nil {
						t.Fatalf("%v: %v %s", flags, err, out)
					}
					out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
					if err != nil {
						t.Fatalf("%v: %v %q", flags, err, out)
					}
					stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
						want := g.id - 1
						if want <= uint64(b) {
							want += 100
						}
						if g.size != 32 || v != want {
							t.Errorf("release %+v has value %d, want %d", g, v, want)
						}
					})
					n := uint64(a + b + 2)
					if err != nil || stats.acquired != n || stats.peakObjects != n || stats.resizes != 0 {
						t.Fatalf("%v: shutdown ledger %+v: %v", flags, stats, err)
					}
				}
			})
		}
	}
}

// Every round has a success followed by a fault at each acquisition.
// The callee owns the failed allocation. Earlier successful calls are
// rolled back before the recovery guard reads the original pair.
func TestGenericUnwindLedger(t *testing.T) {
	benchmarkLedger(t, "guardpair", func(pipe io.Reader) error {
		order := [...]uint64{1, 2, 4, 3, 7, 6, 5, 11, 10, 9, 8}
		value := [...]uint64{1, 2, 40, 2, 1, 2, 0, 1, 2, 40, 0}
		var n uint64
		const width = uint64(len(order))
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			id := n/width*width + order[n%width]
			want := value[(id-1)%width]
			if !t.Failed() && (g.id != id || v != want || g.size != 8) {
				t.Errorf("retirement %d: got %+v value %d, want id %d value %d", n, g, v, id, want)
			}
			n++
		})
		if err != nil || n != width<<14 || stats.peakObjects != 4 || stats.peakBytes != 32 || stats.resizes != 0 {
			return fmt.Errorf("retired %d objects, ledger %+v: %v", n, stats, err)
		}
		return nil
	})
}

// The two selectors have no cleanup entries. Only the backing arrays
// may be retired, with all writes visible and in reverse creation order.
func TestSuccessiveLoanLedger(t *testing.T) {
	benchmarkLedger(t, "retarget", func(pipe io.Reader) error {
		want := [...]generation{{2, 10241 * 8}, {1, 8193 * 8}}
		i := 0
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if i >= len(want) || g != want[i] || v != 1<<(18+i) {
				t.Errorf("retirement %d: got %+v value %d", i, g, v)
			}
			i++
		})
		if err != nil || i != len(want) || stats.peakObjects != 2 || stats.peakBytes != want[0].size+want[1].size || stats.resizes != 0 {
			return fmt.Errorf("retired %d objects, ledger %+v: %v", i, stats, err)
		}
		return nil
	})
}

// Reading a package table borrows program-lifetime data. Each key is
// independent and is the only allocation in its iteration.
func TestTextTableLedger(t *testing.T) {
	benchmarkLedger(t, "catalog", func(pipe io.Reader) error {
		keys := [...]string{"POST red", "HEAD tan", "COPY sky", "MOVE ice"}
		var n uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			want := keys[n%4]
			n++
			if !t.Failed() && (g.id != n || g.size != 8 || v != binary.LittleEndian.Uint64([]byte(want))) {
				t.Errorf("retirement %d: got %+v value %x, want %q", n, g, v, want)
			}
		})
		if err != nil || n != 1<<16 || stats.peakObjects != 1 || stats.peakBytes != 8 || stats.resizes != 0 {
			return fmt.Errorf("retired %d objects, ledger %+v: %v", n, stats, err)
		}
		return nil
	})
}

// A worker owns a slice across sleep, then borrows it on alternate
// paths. Each pair of calls returns one owner and recovers from one
// failure. Both objects must retire before the worker sends its reply.
func TestTimedBorrowRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "time"

var tags = [...]string{"ok", ""}

func acquire[T ~int](v T) *T {
	p := new(v)
	if v == 0 {
		panic(1)
	}
	return p
}

func weight(v int) (w int) {
	defer func() {
		if recover() != nil {
			w = 1
		}
	}()
	p := acquire(v)
	return *p
}

func add(b []byte, n int) {
	if len(b) > 0 {
		b[0] += byte(n)
	}
}

func update(a, b []byte, flip bool) {
	p := a
	if flip {
		p = b
	}
	add(p, weight(len(tags[0])))
	q := b
	if flip {
		q = a
	}
	add(q, weight(len(tags[1])))
}

func roundtrip(in <-chan []byte, out chan<- []byte) {
	b := <-in
	time.Sleep(time.Microsecond)
	a := []byte{0, 0}
	update(a, b, true)
	update(a, b, false)
	out <- b
}

func main() {
	request := make(chan []byte)
	reply := make(chan []byte)
	go roundtrip(request, reply)
	p := make([]byte, 1, 8)
	p[0] = 39
	request <- p
	time.Sleep(time.Microsecond)
	q := <-reply
	if len(q) == 1 && cap(q) == 8 && q[0] == 42 {
		println("ok")
	}
}
`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		order := [...]uint64{2, 3, 4, 5, 1}
		values := [...]uint64{2, 0, 2, 0, 42}
		i := 0
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if i >= len(order) || g.id != order[i] || g.size != 8 || v != values[i] {
				t.Errorf("retirement %d: got %+v value %d", i, g, v)
			}
			i++
		})
		if err != nil || i != len(order) || stats.peakObjects != 2 || stats.peakBytes != 16 || stats.resizes != 0 {
			return fmt.Errorf("retired %d objects, ledger %+v: %v", i, stats, err)
		}
		return nil
	})
}

func TestRecordTreeLedger(t *testing.T) {
	benchmarkLedger(t, "treeleaf", func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if !t.Failed() && (g.size != 8 || v != 2*g.id-1) {
				t.Errorf("unexpected leaf %+v, value %d", g, v)
			}
		})
		if err != nil || stats.acquired != 65536 || stats.peakObjects != 1 || stats.peakBytes != 8 {
			return fmt.Errorf("ledger %+v: %v", stats, err)
		}
		return nil
	})
}

func TestTreePipelineLedger(t *testing.T) {
	benchmarkLedger(t, "treepipe", func(pipe io.Reader) error {
		var n uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, word uint64) {
			if !t.Failed() && (g.id != n+1 || g.size != 8 || word != n) {
				t.Errorf("item %d retired as %+v with value %d", n, g, word)
			}
			n++
		})
		// Three queued, two under construction and one in the receiver.
		if err != nil || n != 1<<15 || stats.peakObjects > 6 || stats.resizes != 0 {
			return fmt.Errorf("transferred %d leaves, ledger %+v: %v", n, stats, err)
		}
		return nil
	})
}

func TestTreePipelineCancel(t *testing.T) {
	for size := range 3 {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+recordTreeSource+fmt.Sprintf(`
func produce(out chan<- *int, ready chan<- int) {
 a:=New(1,41,0)
 *a.Right.Slot++
 ready<-1
 out<-a.Left.Slot
 out<-a.Right.Slot
}
func main(){
 out:=make(chan *int,%d)
 ready:=make(chan int)
 go produce(out,ready)
 if <-ready==1{println("ok")}
}`, size))
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.size != 8 || v != 40+g.id {
						t.Errorf("unexpected cancelled leaf %+v, value %d", g, v)
					}
				})
				if err != nil || stats.acquired != 2 || stats.peakObjects != 2 {
					return fmt.Errorf("ledger %+v: %v", stats, err)
				}
				return nil
			})
		})
	}
}

// Compare the interval index against an independent byte-per-address
// model. A zero width frees a range only at its original base.
func FuzzLiveRanges(f *testing.F) {
	f.Add([]byte{1, 3, 4, 2, 3, 3, 1, 0, 3, 1})
	f.Add([]byte{127, 1, 128, 1, 1, 64, 63, 4, 58, 0, 128, 0})
	f.Add([]byte{3, 1, 2, 3, 2, 1, 1, 2, 3, 0, 2, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		var owner [256]byte
		var live liveRanges
		for len(data) >= 2 {
			a, width := data[0], data[1]
			data = data[2:]
			start := int(a)
			if width == 0 {
				i, found := live.find(uint64(a))
				if found != (a != 0 && owner[a] == a) {
					t.Fatalf("lookup of %d disagrees with byte model", a)
				}
				if found {
					live = slices.Delete(live, i, i+1)
					for i := start; i < len(owner) && owner[i] == a; i++ {
						owner[i] = 0
					}
				}
				continue
			}
			end := min(len(owner), start+int(width))
			want := a != 0
			for _, v := range owner[start:end] {
				if v != 0 {
					want = false
					break
				}
			}
			err := live.insert(uint64(a), generation{size: uint64(end - start)})
			if (err == nil) != want {
				t.Fatalf("inserting [%d,%d) into %v: %v, want success %t", start, end, live, err, want)
			}
			if want {
				for i := start; i < end; i++ {
					owner[i] = a
				}
			}
		}
	})
}

// Adjacent spans may touch. A free ends exactly one generation, so a
// subsequent allocation at the same address must get a new identifier.
func TestLedgerFraming(t *testing.T) {
	var trace bytes.Buffer
	events := [][4]uint64{
		{1, 16, 8, 0}, {1, 24, 8, 0}, {2, 16, 8, 1}, {1, 16, 8, 0},
		{2, 16, 8, 3}, {3, 23, 9, 24}, {2, 23, 9, 2},
	}
	if err := binary.Write(&trace, binary.LittleEndian, events); err != nil {
		t.Fatal(err)
	}
	trace.WriteString("ok\n")
	data := trace.Bytes()
	for i := 0; i < len(data); i++ {
		if _, err := readLedger(bytes.NewReader(data[:i]), "ok\n", func(generation, uint64) {}); err == nil {
			t.Fatalf("accepted truncated stream with %d bytes", i)
		}
	}
	if _, err := readLedger(bytes.NewReader(data), "", func(generation, uint64) {}); err == nil {
		t.Fatal("accepted empty marker")
	}
	got, err := readLedger(bytes.NewReader(data), "ok\n", func(g generation, value uint64) {
		if g.id != value {
			t.Fatalf("retired %+v with value %d", g, value)
		}
	})
	want := ledgerStats{acquired: 3, released: 3, resizes: 1, peakObjects: 2, peakBytes: 16}
	if err != nil || got != want {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
}

// Shutdown may find both arrays with the producer, both in the
// queue or one in each place. The detached subtree has its own owner.
func TestPacketFieldCancel(t *testing.T) {
	const source = `
type page struct {
	id *int
	data []byte
	next *page
}
func pair(v int)*page{
	return &page{id:new(v),data:make([]byte,8),next:&page{id:new(v),data:make([]byte,8)}}
}
`
	for size := range 3 {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+source+fmt.Sprintf(`
func produce(out chan<- []byte, ready chan<- int){
	p:=pair(40)
	q:=p.next
	p.data[0]=byte(*p.id+1)
	q.data[0]=byte(*q.id+2)
	ready<-1
	out<-p.data
	out<-q.data
}
func main(){
	out:=make(chan []byte,%d)
	ready:=make(chan int)
	go produce(out,ready)
	if <-ready==1{println("ok")}
}`, size))
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.size != 8 || v != 40+g.id {
						t.Errorf("unexpected cancelled array %+v, value %d", g, v)
					}
				})
				if err != nil || stats.acquired != 2 || stats.peakObjects != 2 {
					return fmt.Errorf("ledger %+v: %v", stats, err)
				}
				return nil
			})
		})
	}
}

// The first send parks while the producer still owns the second
// buffer. A small local stays on the stack. A large buffer or
// one destined for another send requires a separate allocation.
func TestPacketFieldSiblings(t *testing.T) {
	for _, tc := range []struct {
		name, tail       string
		owners, capacity uint64
	}{
		{"stack", "println(p.Value[0])", 1, 8},
		{"large local", "println(p.Value[0])", 2, 65537},
		{"second send", "out<-p.Value", 2, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			batch := strings.ReplaceAll(pairBuffers, "1,8", "1,"+fmt.Sprint(tc.capacity))
			write(t, dir, "main.go", "package main\n"+batch+`
func send(out chan<- []byte, ready chan<- int){
	p:=New()
	p.Key[0]=41
	p.Value[0]=42
	ready<-1
	out<-p.Key
	`+tc.tail+`
}
func main(){
	out:=make(chan []byte)
	ready:=make(chan int,1)
	go send(out,ready)
	if <-ready==1{println("ok")}
}`)
			checkLedgerProfiles(t, dir, func(r io.Reader) error {
				stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
					if g.size != tc.capacity || v != 40+g.id {
						t.Errorf("unexpected buffer %+v, value %d", g, v)
					}
				})
				if err != nil || stats.acquired != tc.owners || stats.peakObjects != tc.owners || stats.peakBytes != tc.owners*tc.capacity {
					return fmt.Errorf("buffer releases: %+v, %v", stats, err)
				}
				return nil
			})
		})
	}
}

// Both buffers exceed the compiler's implicit stack allocation limit.
// Check their distinct sizes, values and release order across calls.
func TestRecordTreeLargeBuffers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Batch struct { Key, Value []byte }
func New()*Batch{return &Batch{Key:make([]byte,1,65537),Value:make([]byte,1,65539)}}
func sum()int{
	b:=New()
	b.Key[0]=2
	b.Value[0]=40
	return int(b.Key[0]+b.Value[0])
}
func main(){for range 64{if sum()!=42{return}};println("ok")}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var n uint64
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if n%2 == 0 {
				if g.id != n+2 || g.size != 65539 || v != 40 {
					t.Errorf("second buffer %+v, value %d", g, v)
				}
			} else if g.id != n || g.size != 65537 || v != 2 {
				t.Errorf("first buffer %+v, value %d", g, v)
			}
			n++
		})
		if err != nil || n != 128 || stats.peakBytes != 65537+65539 || stats.peakObjects != 2 {
			return fmt.Errorf("buffer releases: %+v, %v", stats, err)
		}
		return nil
	})
}

// A fresh buffer must be cleared on reuse, survive suspension and
// retire at the loop backedge, before the next iteration allocates.
func TestWorkerScratch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func pause(){time.Sleep(1)}
func run(c chan<- int){
	sum:=0
	for i:=range 64{
		b:=make([]byte,65537)
		if b[0]!=0 || b[65536]!=0 {return}
		b[0]=byte(i+1)
		b[65536]=1
		pause()
		sum+=int(b[0])+int(b[65536])
	}
	c<-sum
}
func main(){
	c:=make(chan int)
	go run(c)
	if <-c==2144{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if g.size != 65537 || g.id != v {
				t.Errorf("unexpected scratch %+v value %d", g, v)
			}
		})
		if err != nil || stats.acquired != 64 || stats.peakObjects != 1 || stats.peakBytes != 65537 {
			return fmt.Errorf("scratch ledger %+v, %v", stats, err)
		}
		return nil
	})
}

// A window may leave its block by transferring the whole allocation.
// Its lifetime extends through the send and cleanup uses the original base.
func TestWorkerScratchWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(c chan<- int){
 var v []byte
 { b:=make([]byte,65537);b[5]=42;v=b[5:7] }
 if len(v)==2{c<-int(v[0])}
}
func main(){
 c:=make(chan int)
 go run(c)
 if <-c==42{println("ok")}
}`)
	checkProjection(t, dir, 65537, 1)
}

func TestWorkerScratchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"address", "var p *byte;{b:=make([]byte,65537);p=&b[0]};println(*p)"},
		{"alias across transfer", "var v []byte;{b:=make([]byte,65537);q:=b[:];v=b[:2];println(q[0])};println(v[0])"},
		{"backedge", "var v []byte; for i:=range 2{b:=make([]byte,65537);if i!=0{println(v[0])};v=b}"},
		{"saved closure", "var f func()byte;{b:=make([]byte,65537);f=func()byte{return b[0]}};println(f())"},
		{"header address", "b:=make([]byte,65537);p:=&b;*p=nil"},
		{"failed bounds", "b:=make([]byte,1,65537);println(b[1])"},
		{"deferred alias", "{b:=make([]byte,65537);defer show(b)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func show(b []byte){println(len(b))}
func work(c chan<- int){`+tc.body+`;c<-1}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Each iteration holds an independent snapshot across a reset and
// an overwrite. The same two allocations must also unwind on panic.
func TestBuilderLifetime(t *testing.T) {
	testBuilderLifetime(t, `import "strings"
type buffer = strings.Builder`, `var b buffer`, `b.WriteString("abcd")`)
}

func TestBytesBufferLifetime(t *testing.T) {
	testBuilderLifetime(t, `import "bytes"
type buffer = bytes.Buffer`, `var b buffer`, `b.WriteString("abcd")`)
}

func TestBuilderForwardLifetime(t *testing.T) {
	testBuilderLifetime(t, `import ("bytes";"io")
type buffer = bytes.Buffer
func write(w io.Writer,s string)(int,error){return io.WriteString(w,s)}`, `var b buffer`, `write(&b,"abcd")`)
}

func TestBuilderPointerLifetime(t *testing.T) {
	testBuilderLifetime(t, `import ("bytes";"io")`, `p:=new(bytes.Buffer);b:=p;q:=b`, `io.WriteString(q,"abcd")`)
}

func TestBuilderParallelLifetime(t *testing.T) {
	testBuilderLifetime(t, `import "bytes"`, `var b bytes.Buffer;p:=&b`,
		`_,_,_,_=p.WriteByte('a'),b.WriteByte('b'),p.WriteByte('c'),b.WriteByte('d')`)
}

// The first snapshot is acquired even if the write fails. The second
// exists only on success. Neither may survive the implicit if scope.
func TestBuilderParallelSnapshotLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func run(i int) {
	defer func(){recover()}()
	var b bytes.Buffer
	b.WriteString("reserve capacity for all writes")
	b.Reset()
	b.WriteString("abcdefghijk")
	p:=&b
	if s,e,t:=p.String(),b.WriteByte(byte(65/i)),b.String();e!=nil||s!="abcdefghijk"||t!="abcdefghijkA"{println("bad")}
	b.Reset()
	p.WriteString("ABCDEFGHIJKLM")
	last:=b.String()
	if last!="ABCDEFGHIJKLM"{println("bad")}
}
func main(){for i:=range 64{run(i%2)};println("ok")}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var counts [3]int
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if g.size >= 11 && g.size <= 13 {
				counts[g.size-11]++
			}
		})
		if err != nil || counts != [3]int{64, 32, 32} || stats.acquired != stats.released || stats.peakObjects > 3 {
			return fmt.Errorf("snapshot counts %v, allocations %+v, error %v", counts, stats, err)
		}
		return nil
	})
}

func testBuilderLifetime(t *testing.T, declarations, binding, writeCall string) {
	t.Helper()
	dir := setup(t)
	write(t, dir, "main.go", `package main
`+declarations+`
func run(fail bool) {
	defer func(){recover()}()
	`+binding+`
	for range 4096{`+writeCall+`}
	v:=b.String()
	b.Reset()
	b.WriteString("1234")
	if len(v)!=16384||v[0]!='a'||v[1]!='b'||b.Len()!=4{println("bad")}
	if fail{panic(1)}
}
func main(){for i:=range 64{run(i&1==1)};println("ok")}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var copies int
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if g.size == 16384 && v&0xffff == 0x6261 {
				copies++
			}
		})
		if err != nil || stats.acquired != stats.released || copies < 64 || stats.peakObjects > 3 {
			return fmt.Errorf("builder snapshots %d, allocations %+v, error %v", copies, stats, err)
		}
		return nil
	})
}

// A deferred call holds the first generation of each half of the run.
// At peak only those two, the current owner and its successor are live.
func TestDeferredGenerationLedger(t *testing.T) {
	const half = 500_000
	benchmarkLedger(t, "retain", func(pipe io.Reader) error {
		var retired uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			retired++
			var want uint64
			switch {
			case retired < half:
				want = retired + 1
			case retired < 2*half-1:
				want = retired + 2
			case retired == 2*half-1:
				want = half + 1
			case retired == 2*half:
				want = 1
			default:
				want = 2*half + 1
			}
			if !t.Failed() && (g.size != 8 || g.id != want || v != want) {
				t.Errorf("retirement %d: got %+v with value %d, want generation %d", retired, g, v, want)
			}
		})
		if err != nil || stats.acquired != 2*half+1 || stats.peakObjects != 4 || stats.peakBytes != 32 || stats.resizes != 0 {
			return fmt.Errorf("ledger %+v: %v", stats, err)
		}
		return nil
	})
}

// A read-only call borrows the static storage directly, including
// through forwarding helpers. No backing array needs to be allocated.
func TestScalarTableLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var table=[4096]byte{0:1,2047:3,4095:5}
func count(a []byte)int{n:=0;for _,v:=range a{n+=int(v)};return n}
func both(a,b []byte)int{return count(a)+count(b)}
func main(){
    n:=0
    for range 1024{n+=both(table[:2048:2048],table[2047:])}
    if n==12*1024{println("ok")}
}`)
	checkNoAllocations(t, dir, []byte("ok\n"))
}

// Repair shortens an eight-byte buffer and needs a seven-byte snapshot.
// Trimming borrows it. Mapping fills the four-byte buffer exactly and
// transfers it to the caller without a copy. Both snapshots must remain
// valid until the comparison, then retire before the next iteration.
func TestMapTrimLedger(t *testing.T) {
	benchmarkLedger(t, "maptrim", func(pipe io.Reader) error {
		var counts [3]int
		sizes := [...]uint64{8, 7, 4}
		stats, err := readLedger(pipe, "ok\n", func(g generation, _ uint64) {
			i := (g.id - 1) % 3
			if g.size == sizes[i] {
				counts[i]++
			}
		})
		if err != nil {
			return err
		}
		const n = 1 << 16
		if counts != [3]int{n, n, n} || stats.acquired != 3*n || stats.resizes != 0 || stats.peakObjects != 2 || stats.peakBytes != 15 {
			return fmt.Errorf("mapped and borrowed strings: %+v, releases %v", stats, counts)
		}
		return nil
	})
}

// A fresh histogram survives sixteen receives and one send. The next
// iteration cannot acquire its table until the previous one is gone.
func TestWorkerFrameLedger(t *testing.T) {
	benchmarkLedger(t, "framehist", func(pipe io.Reader) error {
		var rows uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, _ uint64) {
			if g.size == 256*8 && g.id == rows+1 {
				rows++
			}
		})
		if err != nil {
			return err
		}
		if rows != 8192 || stats.acquired != rows || stats.resizes != 0 || stats.peakObjects != 1 || stats.peakBytes != 256*8 {
			return fmt.Errorf("worker histogram: %+v, released %d tables", stats, rows)
		}
		return nil
	})
}

// All calls borrow the same string. Allocating a conversion on each
// iteration would make the final count differ even if it never leaked.
func TestLendBytesLedger(t *testing.T) {
	benchmarkLedger(t, "lendbytes", func(pipe io.Reader) error {
		var size uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, _ uint64) { size = g.size })
		if err != nil {
			return err
		}
		if size != 4096 || stats.acquired != 1 || stats.peakObjects != 1 || stats.resizes != 0 || stats.peakBytes != 4096 {
			return fmt.Errorf("temporary byte views: %+v", stats)
		}
		return nil
	})
}

// A retired argument must outlive the next allocation exactly when
// its defer ran. Check identities and stored values even across reuse.
func TestDeferredRetirementLedger(t *testing.T) {
	const calls = 1 << 17
	benchmarkLedger(t, "retire", func(pipe io.Reader) error {
		order := [4][3]uint64{
			{1, 2, 3}, // neither saved
			{2, 3, 1}, // record only
			{1, 3, 2}, // map only
			{3, 2, 1}, // both saved
		}
		var retired uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			i := retired / 3
			want := 3*i + order[i%4][retired%3]
			if !t.Failed() && (g.id != want || g.size != 8 || v != want) {
				t.Errorf("release %d: got %+v with value %d, want %d", retired, g, v, want)
			}
			retired++
		})
		if err != nil || retired != 3*calls || stats.acquired != 3*calls || stats.peakObjects != 3 || stats.peakBytes != 24 || stats.resizes != 0 {
			return fmt.Errorf("ledger %+v, releases %d: %v", stats, retired, err)
		}
		return nil
	})
}

// A reader saves the allocation at registration. Readers run before
// function cleanup. The current owner outlives the saved generations.
func TestDeferredSliceLedger(t *testing.T) {
	checkGrowthLedger(t, "defergrowth", [][3]uint64{
		{1, 2, 3}, // neither saved
		{2, 1, 3}, // first only
		{1, 2, 3}, // second only
		{2, 1, 3}, // both saved
	})
}

func TestLiveViewGrowthLedger(t *testing.T) {
	checkGrowthLedger(t, "viewgrowth", [][3]uint64{{2, 1, 3}})
}

// Every call grows twice. Check which generations survive the second
// growth and the order in which each call retires its three arrays.
func checkGrowthLedger(t *testing.T, workload string, order [][3]uint64) {
	t.Helper()
	const calls = 1 << 16
	benchmarkLedger(t, workload, func(pipe io.Reader) error {
		var retired uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			i := retired / 3
			index := order[i%uint64(len(order))][retired%3]
			want := 3*i + index
			if !t.Failed() && (g.id != want || g.size != 64<<(index-1) || v != want) {
				t.Errorf("release %d: got %+v with value %d, want %d", retired, g, v, want)
			}
			retired++
		})
		if err != nil || retired != 3*calls || stats.acquired != 3*calls || stats.peakObjects != 3 || stats.peakBytes != 448 || stats.resizes != 0 {
			return fmt.Errorf("ledger %+v, releases %d: %v", stats, retired, err)
		}
		return nil
	})
}

// Without the saved borrow, growth can reuse the same reserved span
// or resize a private mapping. Neither is valid while the old header
// survives. The second append has a disjoint source on both paths.
func TestDeferredSliceStorage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		sizes [2]uint64
	}{
		{"pool", 1024, [2]uint64{65536, 65536}},
		{"mapping", 8192, [2]uint64{73728, 155648}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func show(s []int){if len(s)>0 && s[0]==1{println("ok")}}
func main(){
 var data [%d]int
 s:=[]int{1}
 s=append(s,data[:]...)
 defer show(s)
 s=append(s,data[:]...)
 s[0]++
}`, tc.count))
			compareOutputs(t, dir, "ok\n")
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				var released uint64
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					released++
					if !t.Failed() && (released > 2 || g.id != released || g.size != tc.sizes[released-1] || v != released) {
						t.Errorf("release %d: got %+v with value %d", released, g, v)
					}
				})
				if err != nil || released != 2 || stats.peakObjects != 2 || stats.resizes != 0 {
					return fmt.Errorf("ledger %+v, releases %d: %v", stats, released, err)
				}
				return nil
			})
		})
	}
}

// A fault in a new argument must leave the old list intact for
// unwinding. Track the pointer payloads, even when addresses are reused.
func TestChainFactoryLedger(t *testing.T) {
	for _, tc := range []struct{ name, tail string }{
		{"pop", `for h!=nil{p:=h.Value;if *p==0{return};h=h.Next};println("ok")`},
		{"fault", `d:=0;h=list.Own(33/d,h)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "list/list.go", listPackage)
			write(t, dir, "main.go", `package main
import "example.org/check/list"
func main(){
    defer func(){if recover()!=nil{println("ok")}}()
    var h *list.Entry
    h=list.Own(11,h)
    h=list.Own(22,h)
    if h!=nil{p:=h.Value;if *p!=22{return}}
    `+tc.tail+`
}`)
			compareOutputs(t, dir, "ok\n")
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				var drops []uint64
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.size == 8 && (v == 11 || v == 22 || v == 33) {
						drops = append(drops, v)
					}
				})
				if err != nil || len(drops) != 2 || drops[0]+drops[1] != 33 {
					return fmt.Errorf("released %v, ledger %+v: %v", drops, stats, err)
				}
				return nil
			})
		})
	}
}

// A borrow ending before a store needs no promotion. Successive
// borrows across growth share a single promoted payload. The table
// still owns it on deletion, panic and worker cancellation.
func TestEntryPinLedger(t *testing.T) {
	for _, tc := range []struct {
		name string
		want []uint64
		src  string
	}{
		{"delete", []uint64{10, 41, 2, 3, 43}, `
func main(){
 m:=make(map[int]*int)
 m[0]=cell(10)
 if a:=m[0];a!=nil{*a++;m[1]=cell(41)}
 if p,ok:=m[1];ok{m[2]=cell(2);*p++}
 if p:=m[1];p!=nil{m[3]=cell(3);*p++}
 if p:=m[1];p!=nil && *p==43{delete(m,1);println("ok")}
}`},
		{"panic", []uint64{41, 7, 42}, `
func fail(){panic(1)}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 m:=make(map[int]*int)
 m[1]=cell(41)
 if p:=m[1];p!=nil{
  m[2]=cell(7)
  *p++
  if *p==42{fail()}
 }
}`},
		{"cancel", []uint64{41, 7, 42}, `
func worker(c chan int){
 m:=make(map[int]*int)
 m[1]=cell(41)
 if p,ok:=m[1];ok{
  m[2]=cell(7)
  *p++
  c<-*p
  <-c
 }
}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==42{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", selectFactory+tc.src)
			checkLedgerProfiles(t, dir, func(r io.Reader) error {
				var got []uint64
				_, err := readLedger(r, "ok\n", func(g generation, v uint64) {
					if g.size == 8 {
						got = append(got, v)
					}
				})
				if err != nil {
					return err
				}
				if !slices.Equal(got, tc.want) {
					return fmt.Errorf("retired payloads %v, want %v", got, tc.want)
				}
				return nil
			})
		})
	}
}

// Only the successful spread may grow the destination. Invalid source
// bounds must leave the original allocation for the unwinder to retire.
func TestAppendArgumentLifetime(t *testing.T) {
	for _, tc := range []struct {
		name          string
		size          int
		peak, resizes uint64
	}{
		{"pooled", 131072, 2, 0},
		{"mapped", 131073, 1, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
const n = %d
func run(i int) {
	defer func(){recover()}()
	p:=[]byte{65,66}
	q:=make([]byte,n)
	q[0]=57
	q=append(q,p[:i]...)
	if i!=2||len(q)!=n+2||q[0]!=57||q[n+1]!=66{println("bad")}
}
func main(){for range 32{run(-1);run(2);run(3)};println("ok")}`, tc.size))
			checkProfiles(t, dir, "ok\n")
			// The two failures release the original array. The successful
			// append can resize a private mapping, but a pooled span must
			// survive until its contents have been copied to a new owner.
			n := uint64(tc.size)
			grown := uint64(cap(append(make([]byte, tc.size), 65, 66)))
			want := []uint64{n, grown, n}
			if tc.peak == 2 {
				want = []uint64{n, n, grown, n}
			}
			checkLedgerProfiles(t, dir, func(r io.Reader) error {
				var retired uint64
				stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
					size := want[retired%uint64(len(want))]
					retired++
					if !t.Failed() && (g.id != retired || v != 57 || g.size != size) {
						t.Errorf("release %d: %+v with value %d, want %d bytes", retired, g, v, size)
					}
				})
				if err != nil || retired != 32*uint64(len(want)) || stats.resizes != tc.resizes || stats.peakObjects != tc.peak {
					return fmt.Errorf("retired %d, allocations %+v: %v", retired, stats, err)
				}
				return nil
			})
		})
	}
}

// A view has no release obligation. The clone and the reset buffer must
// keep separate records until cleanup on ordinary and recovered exits.
func TestBytesBufferViewLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func run(fail bool){
	defer func(){recover()}()
	var b bytes.Buffer
	b.WriteString("abcd")
	for range 4095{b.WriteString("abcd")}
	v:=b.Bytes()
	v[0]='A'
	p:=bytes.Clone(v)
	b.Reset()
	b.WriteByte(1)
	if len(p)!=16384||p[0]!='A'||p[1]!='b'||b.Len()!=1{println("bad")}
	if fail{panic(1)}
}
func main(){for i:=range 64{run(i&1==1)};println("ok")}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		copies := 0
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if g.size == 16384 && v&0xffff == 0x6241 {
				copies++
			}
		})
		if err != nil || stats.acquired != stats.released || copies != 64 || stats.peakObjects > 3 {
			return fmt.Errorf("buffer clones %d, allocations %+v, error %v", copies, stats, err)
		}
		return nil
	})
}

// Each concatenation needs its predecessor for one operation. The
// growing result cannot keep earlier snapshots live through a chain.
func TestSnapshotChainLedger(t *testing.T) {
	const steps = 64
	const rounds = 32
	var src strings.Builder
	src.WriteString("package main\nfunc check(s string) int {\n x0:=s+s\n")
	for i := 1; i < steps; i++ {
		fmt.Fprintf(&src, " x%d:=x%d+s\n", i, i-1)
	}
	fmt.Fprintf(&src, "return len(x%d)\n}\nfunc main(){ for range %d {if check(\"x\")!=%d{return}};println(\"ok\") }", steps-1, rounds, steps+1)
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var released uint64
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			released++
			if g.id != released {
				t.Errorf("release %d retired allocation %d", released, g.id)
			}
		})
		if err != nil || stats.acquired != steps*rounds || stats.peakObjects != 2 || stats.peakBytes != steps+(steps+1) {
			return fmt.Errorf("chain: %+v: %v", stats, err)
		}
		return nil
	})
}

// A subslice keeps the header array and its borrowed input alive.
// Joining it creates independent storage. A second split still needs
// its own array after both earlier resources have been retired.
func TestSplitViewLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func check(s string)bool{
	input:=s+",end"
	a:=strings.Split(input,",")
	b:=strings.Split("left:right",":")
	v:=a[:]
	out:=strings.Join(v,"+")
	if len(b)!=2||b[1]!="right"{return false}
	return out=="first+end"
}
func main(){if check("first"){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var retired []uint64
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			retired = append(retired, g.id)
		})
		if err != nil || !slices.Equal(retired, []uint64{2, 1, 3, 4}) {
			return fmt.Errorf("release order %v, stats %+v: %v", retired, stats, err)
		}
		return nil
	})
}

// Each clone owns distinct bytes. A read through a derived view must
// retain its source until the copy finishes, then let it go before
// the next acquisition. Count generations even if addresses are reused.
func TestFrameCloneChainLedger(t *testing.T) {
	const stages = 32
	const size = 1 << 20
	var source strings.Builder
	source.WriteString(`package main
func input()[]byte{return make([]byte,1<<20)}
func duplicate(s []byte)[]byte{return append([]byte(nil),s...)}
func main(){
 x0:=input()
 x0[0]=42
`)
	for i := 1; i < stages; i++ {
		fmt.Fprintf(&source, " v%d:=x%d[:];x%d:=duplicate(v%d)\n", i, i-1, i, i)
	}
	fmt.Fprintf(&source, "if x%d[0]==42{println(\"ok\")}}", stages-1)
	dir := setup(t)
	write(t, dir, "main.go", source.String())
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var released uint64
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			released++
			if g.id != released || g.size != size || v != 42 {
				t.Errorf("release %d: %+v, contents %d", released, g, v)
			}
		})
		if err != nil || stats.acquired != stages || released != stages || stats.peakObjects != 2 || stats.peakBytes != 2*size {
			return fmt.Errorf("clone chain: %+v: %v", stats, err)
		}
		return nil
	})
}

// A new allocation consumes the previous stage through an inferred
// loan. The owner is also read after the loan begins. Releasing at
// either the last direct read or the end of the function is wrong.
func TestPointerChainLedger(t *testing.T) {
	const stages = 32
	const size = 1 << 20
	var src strings.Builder
	src.WriteString(`package main
type page struct{ value int; pad [1<<20-8]byte }
//go:noinline
func acquire(n int)*page{p:=new(page);p.value=n;return p}
func main(){
 p0:=acquire(1)
`)
	for i := 1; i < stages; i++ {
		fmt.Fprintf(&src, " q%d:=p%d;if p%d.value!=%d{return};p%d:=acquire(q%d.value+1)\n", i, i-1, i-1, i, i, i)
	}
	fmt.Fprintf(&src, "if p%d.value==%d{println(\"ok\")}}", stages-1, stages)
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var released uint64
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			released++
			if g.id != released || g.size != size || v != released {
				t.Errorf("release %d: %+v, contents %d", released, g, v)
			}
		})
		if err != nil || stats.acquired != stages || released != stages || stats.peakObjects != 2 || stats.peakBytes != 2*size {
			return fmt.Errorf("pointer chain: %+v: %v", stats, err)
		}
		return nil
	})
}

// A zero extension must preserve the old allocation while a view is
// live. Both arrays carry distinct writes. No intermediate slice of
// zeros should appear in the allocation ledger, even without optimization.
func TestSliceExtensionLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func test() int {
 var s []int
 s=append(s,1,2,3,4,5,6,7,8)
 first:=s
 s=append(s,make([]int,8)...)
 s[0]=2
 first[0]=3
 return first[0]+s[0]+s[15]
}
func main(){if test()==5{println("ok")}}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if g.id < 1 || g.id > 2 || g.size != 64*g.id || v != 4-g.id {
				t.Errorf("release %+v with value %d", g, v)
			}
		})
		if err != nil || stats.acquired != 2 || stats.peakObjects != 2 || stats.peakBytes != 192 {
			return fmt.Errorf("extension: %+v: %v", stats, err)
		}
		return nil
	})
}

// A reservation must not allocate an intermediate make result. The
// failed reservation keeps the original generation until unwinding.
func TestBuilderGrowLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func run(n int){
	defer func(){recover()}()
	var b strings.Builder
	b.Grow(64)
	b.WriteString("ab")
	b.Grow(n)
	for range 8 { b.Grow(16); b.WriteByte('x') }
	if b.Len()!=10 {println("bad")}
}
func main(){run(-1);run(1024);println("ok")}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var sizes []uint64
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			sizes = append(sizes, g.size)
			if v&0xffff != 0x6261 {
				t.Errorf("reservation lost the original prefix at release of %+v", g)
			}
		})
		if err != nil || len(sizes) != 3 || sizes[0] != 64 || sizes[1] != 64 || sizes[2] < 1026 ||
			stats.acquired != 3 || stats.released != 3 || stats.peakObjects != 2 {
			return fmt.Errorf("reservations %v, allocations %+v, error %v", sizes, stats, err)
		}
		return nil
	})
}

// All tables share a lexical scope. Each has a short-lived alias and
// one complete growth sequence, with no overlap between sequences.
func TestTableLastUseLedger(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString("package main\nfunc main(){sum:=0\n")
	for i := range 32 {
		fmt.Fprintf(&src, `m%[1]d:=make(map[int]int)
for k:=range 4096{m%[1]d[k]=k}
a%[1]d:=m%[1]d
sum+=a%[1]d[4095]
`, i)
	}
	src.WriteString("if sum==32*4095{println(\"ok\")}}")
	write(t, dir, "main.go", src.String())
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired != 32*13 || stats.released != stats.acquired ||
			stats.peakObjects != 2 || stats.peakBytes != 56*(2048+4096) {
			return fmt.Errorf("table lifetimes %+v: %v", stats, err)
		}
		return nil
	})
}

// The older map ends below a newer table, while the deferred reader
// keeps that second table through both normal return and recovery.
func TestTableBorrowLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(m map[int]int){if m[0]!=42{println("bad")}}
func run(fail bool){
	defer func(){recover()}()
	a:=make(map[int]int)
	a[0]=1
	b:=make(map[int]int)
	b[0]=42
	defer check(b)
	clear(a)
	a[0]=2
	if a[0]!=2{println("bad")}
	if fail{panic(1)}
	c:=make(map[int]int)
	c[0]=3
	if c[0]!=3{println("bad")}
}
func main(){run(false);run(true);println("ok")}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired != 7 || stats.released != 7 || stats.peakObjects != 2 {
			return fmt.Errorf("borrowed tables %+v: %v", stats, err)
		}
		return nil
	})
}

// An alias keeps the first buffer alive while a second one grows.
// Subsequent independent buffers should never overlap either one.
func TestGrowingBufferLedger(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
func main(){
var a []byte
a=append(a,make([]byte,1<<20)...)
a[0]=1
v:=a[:1]
b:=[]byte{2}
b=append(b,make([]byte,(1<<20)-1)...)
sum:=int(v[0])
sum+=int(b[0])
`)
	for i := range 32 {
		fmt.Fprintf(&src, `s%[1]d:=make([]byte,0,8)
s%[1]d=append(s%[1]d,make([]byte,1<<20)...)
s%[1]d[0]=1
sum+=int(s%[1]d[0])
`, i)
	}
	src.WriteString("if sum==35{println(\"ok\")}}")
	write(t, dir, "main.go", src.String())
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var released uint64
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			released++
			if g.id != released || g.size != 1<<20 {
				t.Errorf("release %d: got %+v", released, g)
			}
		})
		if err != nil || stats.acquired != 34 || released != 34 || stats.peakObjects != 2 || stats.peakBytes != 2<<20 {
			return fmt.Errorf("buffer lifetimes %+v: %v", stats, err)
		}
		return nil
	})
}

// The short-lived scratch argument can be retired immediately after
// the call. Its storage may be reused while the result still borrows
// the second allocation.
func TestViewSourceLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Buffer()[]byte{return make([]byte,1<<20)}
//go:noinline
func First(p []byte)byte{if len(p)>0{return p[0]};return 0}
//go:noinline
func Pick(work,data []byte)[]byte{
 if len(work)>0 {work[0]=1}
 v:=data[:]
 w:=v[:len(v):len(v)]
 return w
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 a:=leaf.Buffer()
 b:=leaf.Buffer()
 b[0]=2
 v:=leaf.Pick(a,b)
 c:=leaf.Buffer()
 c[0]=3
 if leaf.First(v)==2 && leaf.First(c)==3 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var released []uint64
		stats, err := readLedger(r, "ok\n", func(g generation, word uint64) {
			if g.id != word {
				t.Errorf("allocation %d held %d", g.id, word)
			}
			released = append(released, g.id)
		})
		if err != nil || len(released) != 3 || released[0] != 1 || stats.peakObjects != 2 {
			return fmt.Errorf("released %v, stats %+v: %v", released, stats, err)
		}
		return nil
	})
}

func TestStringViewSourceLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
//go:noinline
func Tail(n int, skip, text string)string {
 if n>=0 && n<=len(text) && len(skip)>0 {
  suffix:=text[n:]
  value,_,_:=strings.Cut(suffix,":")
  return strings.TrimSpace(value)
 }
 return text
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(x string)bool{
 a:=x+"a"
 b:=x+" b:tail"
 v:=leaf.Tail(1,a,b)
 c:=x+"c"
 return v=="b" && c=="xc"
}
func main(){if check("x"){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var retired []uint64
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			retired = append(retired, g.id)
		})
		if err != nil || len(retired) != 3 || retired[0] != 1 || stats.peakObjects != 2 {
			return fmt.Errorf("retired %v, stats %+v: %v", retired, stats, err)
		}
		return nil
	})
}

// A failed read can still return a nonempty slice. Neither inspecting
// the error nor dropping an unrelated buffer can retire that slice.
func TestErrorViewLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", errorViewLibrary+`
func Buffer()[]byte{return make([]byte,1<<20)}
//go:noinline
func Read(p []byte)byte{if len(p)>0{return p[0]};return 0}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"io")
func run(n int, fail bool)bool {
	a:=leaf.Buffer()
	a[0]=5
	v,err:=leaf.Prefix(n,a)
	if fail {
		if err!=io.ErrUnexpectedEOF{return false}
	} else if err!=nil{return false}
	b:=leaf.Buffer()
	b[0]=7
	if len(v)==0 || v[0]!=5{return false}
	v[0]=9
	return leaf.Read(b)==7
}
func main(){if run(1,false)&&run(1<<21,true){println("ok")}}
`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var source, scratch int
		stats, err := readLedger(r, "ok\n", func(g generation, word uint64) {
			switch word {
			case 9:
				source++
			case 7:
				scratch++
			default:
				t.Errorf("unexpected contents at release %d", word)
			}
		})
		if err != nil || stats.acquired != 4 || stats.peakObjects != 2 || source != 2 || scratch != 2 {
			return fmt.Errorf("source %d, scratch %d, ledger %+v: %v", source, scratch, stats, err)
		}
		return nil
	})
}

func TestCountWorkerLifetime(t *testing.T) {
	dir := setup(t)
	writeCountWorkers(t, dir)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(g generation, word uint64) {
			if g.size != 131073 || word != 0x7a7978 {
				t.Errorf("retired reader buffer %+v contains %#x", g, word)
			}
		})
		if err != nil || stats.acquired != 2 || stats.released != 2 || stats.peakObjects > 2 {
			return fmt.Errorf("reader buffers %+v: %v", stats, err)
		}
		return nil
	})
}

// A wide result owns its index and value until main consumes it. The
// same receive orders the parent after the worker's last shared access.
func TestSharedTaskResultLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
	var once sync.Once
	var wg sync.WaitGroup
	var values [64]int
	n:=0
	for i:=range values{
		wg.Go(func(){
			once.Do(func(){n++})
			values[i]=n+i
		})
	}
	wg.Wait()
	if n!=1{return}
	for i,v:=range values{if v!=i+1{return}}
	println("ok")
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		var seen [64]bool
		var invalid bool
		stats, err := readLedger(pipe, "ok\n", func(g generation, index uint64) {
			if g.size != 16 || index >= uint64(len(seen)) || seen[index] {
				invalid = true
				return
			}
			seen[index] = true
		})
		if err != nil {
			return err
		}
		if invalid || stats.acquired != uint64(len(seen)) || stats.resizes != 0 || stats.peakBytes > 16*uint64(len(seen)) {
			return fmt.Errorf("unexpected result storage %+v, indices %v", stats, seen)
		}
		t.Logf("retired %d results, peak %d bytes", stats.acquired, stats.peakBytes)
		return nil
	})
}

// Compare the high-water mark for one batch and many. A parser may
// eventually elide a dead message entirely. Any storage it does acquire
// must be released exactly once, including for bad bases and bit sizes.
func TestParserLifetime(t *testing.T) {
	var first [2]ledgerStats
	for _, batches := range []int{1, 512} {
		dir := setup(t)
		write(t, dir, "main.go", fmt.Sprintf(`package main
import ("errors";"strconv")
func parse(s string,base,bits int)int{
	n,e:=strconv.ParseInt(s,base,bits)
	if e==nil{return int(n)}
	if errors.Is(e,strconv.ErrSyntax){return 1}
	if errors.Is(e,strconv.ErrRange){return 2}
	return 3
}
func main(){
	sum:=0
	for range %d {
		sum+=parse("1234",10,32)
		sum+=parse("12x",10,32)
		sum+=parse("99999999",10,8)
		sum+=parse("100",37,32)
		sum+=parse("10",10,65)
	}
	if sum==%d {println("parsed")}
}`, batches, 1243*batches))
		profile := 0
		checkLedgerProfiles(t, dir, func(input io.Reader) error {
			stats, err := readLedger(input, "parsed\n", func(generation, uint64) {})
			if err != nil {
				return err
			}
			t.Logf("batches=%d profile=%d: %+v", batches, profile, stats)
			if batches == 1 {
				first[profile] = stats
			} else if one := first[profile]; stats.peakBytes > one.peakBytes || stats.peakObjects > one.peakObjects {
				return fmt.Errorf("peak grew from %+v to %+v", one, stats)
			}
			profile++
			return nil
		})
	}
}

// The failed argument must unwind before Read runs. The next call uses
// the same code with a valid window and must retire its buffer too.
func TestRecordDispatchLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type Reader int
func(r Reader)Read(buf []byte)(int,error){if len(buf)==0{return 0,io.ErrShortBuffer};buf[0]=byte(r);return 1,nil}
type Stream struct{Input io.Reader; Data []byte; Start int}
func(s *Stream) Next()(int,error){return s.Input.Read(s.Data[s.Start:])}
func exercise(offset int)(out int){
    defer func(){if recover()!=nil{out=-1}}()
    s:=Stream{Input:Reader(42),Data:make([]byte,131073),Start:offset}
    n,err:=s.Next()
    if err==nil && n==1{out=int(s.Data[0])};return
}
func main(){a:=exercise(-1);b:=exercise(0);c:=exercise(131074);if a==-1&&b==42&&c==-1{println("done")}}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 3 || stats.released != 3 || stats.peakObjects != 1 || stats.peakBytes != 131073 {
			return fmt.Errorf("dispatch lifetime: %+v", stats)
		}
		return nil
	})
}

// A failure while building the second field must retire only the first.
// A failure in the method must retire both, as must a normal return.
func TestRecordInputLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type Reader int
func(r Reader) Read(buf []byte)(int,error){
 if len(buf)==0{return 0,io.ErrShortBuffer}
 buf[0]=byte(r)
 return 1,nil
}
type Stream struct{Input io.Reader; Data,Spare []byte}
func create(r io.Reader,n int)*Stream{
 return &Stream{Data:make([]byte,131073),Input:r,Spare:make([]byte,n)}
}
func(s *Stream) Next(dst []byte,off int)(int,error){return s.Input.Read(dst[off:])}
func exercise(size,offset int)(out int){
 defer func(){if recover()!=nil{out=-1}}()
 s:=create(Reader(42),size)
 n,err:=s.Next(s.Data,offset)
 if err==nil && n==1 && len(s.Spare)>0{s.Spare[0]=s.Data[0];out=int(s.Spare[0])}
 return
}
func main(){
 a:=exercise(-1,0)
 b:=exercise(131075,-1)
 c:=exercise(131075,0)
 if a==-1&&b==-1&&c==42{println("done")}
}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 5 || stats.released != 5 || stats.peakObjects != 2 || stats.peakBytes != 262148 {
			return fmt.Errorf("constructor lifetime: %+v", stats)
		}
		return nil
	})
}

// A reused buffered reader or writer has one owner, even though the
// caller can observe both names until the enclosing block ends.
func TestBufferedReuseLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io";"strings")
func check()int{
 r:=bufio.NewReaderSize(strings.NewReader("input"),131073)
 rr:=bufio.NewReader(r)
 w:=bufio.NewWriterSize(io.Discard,131075)
 ww:=bufio.NewWriter(w)
 if r.Size()!=rr.Size() || w.Size()!=ww.Size(){return -1}
 return rr.Size()+ww.Available()
}
func main(){
 for range 32 {if check()!=262148{return}}
 println("done")
}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 2 || stats.peakBytes != 262148 {
			return fmt.Errorf("buffered reuse lifetime: %+v", stats)
		}
		return nil
	})
}

// Two chunks exceed the buffer by one byte. The caller's header
// survives each internal advance and both allocations outlive Flush.
func TestBufferedOutputLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io")
func send()bool{
 w:=bufio.NewWriterSize(io.Discard,131073)
 p:=make([]byte,65537)
 for range 9{
  n,err:=w.Write(p)
  if n!=len(p)||err!=nil{return false}
 }
 err:=w.Flush()
 return err==nil && w.Buffered()==0
}
func main(){
 for range 32{if !send(){return}}
 println("done")
}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 2 || stats.peakBytes != 196610 {
			return fmt.Errorf("buffered output lifetime: %+v", stats)
		}
		return nil
	})
}

// Input and output each own one allocation. Discard may exhaust the
// reader. A final view into the writer must keep its backing store live.
func TestBufferedTransferLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func send() bool {
	r := bufio.NewReaderSize(strings.NewReader("a--b--c--"), 131073)
	w := bufio.NewWriterSize(io.Discard, 65537)
	for {
		b, err := r.ReadByte()
		if err == io.EOF { break }
		if err != nil { return false }
		if e := w.WriteByte(b); e != nil { return false }
		n, e := r.Discard(2)
		if n != 2 || e != nil { return false }
	}
	p := w.AvailableBuffer()
	return len(p) == 0 && cap(p) == 65534
}
func main() {
	for range 32 { if !send() { return } }
	println("done")
}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 2 || stats.peakBytes != 196610 {
			return fmt.Errorf("buffered transfer lifetime: %+v", stats)
		}
		return nil
	})
}

// A buffered reader and its destination must both be released on EOF.
func TestBufferedInputLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func consume() int {
	r := bufio.NewReaderSize(strings.NewReader("data"), 131073)
	p := make([]byte, 65537)
	total := 0
	for {
		n, e := r.Read(p)
		total += n
		if e == io.EOF {
			return total
		}
		if e != nil {
			return -1
		}
	}
}
func main() {
	for range 32 {
		if consume() != 4 {
			return
		}
	}
	println("done")
}`)
	checkProfiles(t, dir, "done\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 2 || stats.peakBytes != 196610 {
			return fmt.Errorf("buffered input lifetime: %+v", stats)
		}
		return nil
	})
}

func TestBufferedFragmentLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bufio"; "io"; "strings")
func send(stop bool) int {
 r:=bufio.NewReaderSize(strings.NewReader("one\ntwo\nthree"),131073)
 w:=bufio.NewWriterSize(io.Discard,65537)
 total:=0
 for {
  p,e:=r.ReadSlice('\n')
  n,err:=w.Write(p)
  if err!=nil{return -1}
  total+=n
  if stop{return total}
  if e==io.EOF {break}
 }
 if w.Flush()!=nil{return -2}
 return total
}
func main(){
 for range 16{
  if send(true)!=4 || send(false)!=13{return}
 }
 println("done")
}`)
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "done\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 2 || stats.peakBytes != 196610 {
			return fmt.Errorf("fragment lifetime: %+v", stats)
		}
		return nil
	})
}

// A completed task publishes both locals together. A new launch
// cannot observe the preceding task's storage, even on a backedge.
func TestJoinedValueLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
 var w sync.WaitGroup
 n,m:=0,0
 for range 1024{
  w.Go(func(){n,m=n+1,m+2})
  w.Wait()
  if m!=2*n{return}
 }
 if n==1024{println("ok")}
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(len(out), 100)])
		}
		var retired uint64
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, value uint64) {
			retired++
			if g.id != retired || g.size != 16 || value != retired {
				t.Fatalf("retirement %d got %+v with first word %d", retired, g, value)
			}
		})
		if err != nil || retired != 1024 || stats.acquired != retired || stats.peakObjects != 1 || stats.peakBytes != 16 || stats.resizes != 0 {
			t.Fatalf("joined values %+v: %v", stats, err)
		}
		t.Logf("%d completions, peak %d bytes", retired, stats.peakBytes)
	}
}

// Messages carry a concrete record. Each receiver needs only the
// copied fields after unboxing. Pending messages must also be reclaimed
// when the service exits with its input queue partially drained.
func TestInterfaceDeliveryLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type reply struct{code,size int}
func main(){
 ch:=make(chan any,16)
 ready:=make(chan bool)
 go func(){
  for i:=range 16 {ch<-reply{i+1,2*i}}
  ready<-true
 }()
 <-ready
 for i:=range 9{
  v:=<-ch
  r,ok:=v.(reply)
  if !ok||r.code!=i+1||r.size!=2*i{return}
 }
 println("ok")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v %q", err, out[:min(len(out), 100)])
		}
		var seen [16]bool
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, value uint64) {
			if g.size != 16 || value < 1 || value > 16 || seen[value-1] {
				t.Fatalf("retired %+v with value %d", g, value)
			}
			seen[value-1] = true
		})
		if err != nil || stats.acquired != 16 || stats.peakObjects != 16 || stats.peakBytes != 256 || stats.resizes != 0 {
			t.Fatalf("interface delivery %+v: %v", stats, err)
		}
		t.Logf("%d deliveries, peak %d bytes", stats.acquired, stats.peakBytes)
	}
}

// Decoding borrows the current window only until the call returns.
// Reading a line can expose the same heap allocation through several
// headers. Neither path should allocate a second buffer or lose the first.
func TestStreamWindowLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio"; "io"; "strings")
func decode(stop bool) bool {
	r := bufio.NewReaderSize(strings.NewReader("π水\xff"), 131073)
	total := 0
	for {
		ch, n, err := r.ReadRune()
		if err != nil { return err == io.EOF && total == 6 }
		if stop && ch == '水' { return total == 2 }
		total += n
	}
}
func line(input string) bool {
	r := bufio.NewReaderSize(strings.NewReader(input), 131073)
	s, more, err := r.ReadLine()
	if err != nil { return err == io.EOF && s == nil }
	return !more && len(s) == 3 && s[2] == 'c'
}
func main() {
	for range 16 {
		if !decode(false) || !decode(true) || !line("abc\r\n") || !line("") { return }
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 1 || stats.peakBytes != 131073 {
			return fmt.Errorf("stream windows: %+v", stats)
		}
		return nil
	})
}
