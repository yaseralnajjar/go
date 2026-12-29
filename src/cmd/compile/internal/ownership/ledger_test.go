// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const ledgerWrite = `
 header := stringStruct{unsafe.Pointer(&event), int(unsafe.Sizeof(event))}
 ownershipWrite(*(*string)(unsafe.Pointer(&header)))
`

const (
	ledgerAcquire = 1 + iota
	ledgerRelease
	ledgerResize
	ledgerTrim
	ledgerPut
	ledgerTake
	ledgerRotate
)

// Record each logical allocation, even when the backing page remains
// mapped across thousands of lifetimes. Keep all instrumentation out of
// the installed runtime and check the event stream in the parent process.
// Each write fits in PIPE_BUF, so parallel workers cannot mix records.
func ledgerOverlay(t *testing.T) string {
	t.Helper()
	return runtimeLedger(t, false)
}

func runtimeLedger(t *testing.T, transfers bool) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{}
	patch := func(name string, edit func(string) string) {
		src := filepath.Join(testenv.GOROOT(t), "src", "runtime", name)
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, name, edit(string(data)))
		files[src] = filepath.Join(dir, name)
	}
	replace := func(src, old, new string) string {
		if strings.Count(src, old) != 1 {
			t.Fatalf("expected one instrumentation site for %q", old)
		}
		return strings.Replace(src, old, new, 1)
	}
	// Include the G only when tracking channel transfers.
	log := "event := [4]uintptr{operation, uintptr(address), length, detail}\n"
	if transfers {
		log = "event := [5]uintptr{operation, uintptr(address), length, detail, uintptr(unsafe.Pointer(getg()))}\n"
		traceChannelMoves(patch, replace)
	}
	log += ledgerWrite
	patch("ownership_linux_amd64.go", func(src string) string {
		for _, expr := range []string{"unsafe.Pointer(cell)", "ownershipClaimCell()", "unsafe.Pointer(page)", "p", "ownershipMap(size)"} {
			src = replace(src, "return "+expr+"\n", `
    address := `+expr+`
    operation,length,detail:=uintptr(1),size,uintptr(0)
    for i:=uintptr(0);i<length;i++{detail|=uintptr(*(*byte)(add(address,i)))}
    `+log+`
    return address
   `+"\n")
		}
		const resize = "if p := ownershipResize(old, storage.bytes, size); p != nil {"
		src = replace(src, resize, resize+`
   operation,address,length,detail:=uintptr(3),p,size,uintptr(old)
   `+log)
		const trim = "return ownershipResize(base, storage.bytes, size)"
		src = replace(src, trim, fmt.Sprintf(`
   p:=ownershipResize(base, storage.bytes, size)
   if p!=nil{
    operation,address,length,detail:=uintptr(%d),p,size,uintptr(base)
   `, ledgerTrim)+log+`
   }
   return p`)
		const free = "func ownershipFree(ptr unsafe.Pointer, size uintptr) {"
		return replace(src, free, free+`
   operation,address,length,detail:=uintptr(2),ptr,size,uintptr(0)
   if size>=8{detail=*(*uintptr)(ptr)}
   `+log+`
   for i:=uintptr(0);i<size;i++{*(*byte)(add(ptr,i))=0xa5}
  `)
	})
	data, err := json.Marshal(map[string]any{"Replace": files})
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "ledger.json", string(data))
	return "-overlay=" + filepath.Join(dir, "ledger.json")
}

type generation struct{ id, size uint64 }

type ledgerStats struct {
	acquired, released, resizes, trims uint64
	peakObjects, peakBytes             uint64
}

// Keep live intervals sorted by base. Checking the immediate neighbors
// suffices because all existing intervals are disjoint. Track requested
// sizes independently of the allocator's size classes and pool layout.
type liveAllocation struct {
	base uint64
	generation
}

type liveRanges []liveAllocation

func (live liveRanges) find(addr uint64) (int, bool) {
	return slices.BinarySearchFunc(live, addr, func(a liveAllocation, key uint64) int {
		return cmp.Compare(a.base, key)
	})
}

func (live *liveRanges) insert(addr uint64, g generation) error {
	if addr == 0 || g.size == 0 || addr+g.size < addr {
		return fmt.Errorf("invalid allocation %x/%d", addr, g.size)
	}
	spans := *live
	i, _ := spans.find(addr)
	if i > 0 && spans[i-1].base+spans[i-1].size > addr {
		return fmt.Errorf("allocation %x/%d overlaps live generation %d", addr, g.size, spans[i-1].id)
	}
	if i < len(spans) && addr+g.size > spans[i].base {
		return fmt.Errorf("allocation %x/%d overlaps live generation %d", addr, g.size, spans[i].id)
	}
	*live = slices.Insert(spans, i, liveAllocation{addr, g})
	return nil
}

// Record numbers are independent of addresses. A successful resize
// keeps the same generation even if the backing mapping moved.
func readLedger(input io.Reader, completion string, retired func(generation, uint64)) (ledgerStats, error) {
	return readLifetimeEvents(input, completion, retired, nil)
}

func readLifetimeEvents(input io.Reader, completion string, retired func(generation, uint64), moves *channelMoves) (ledgerStats, error) {
	var stats ledgerStats
	r := bufio.NewReader(input)
	if completion == "" {
		return stats, fmt.Errorf("missing completion marker")
	}
	var live liveRanges
	var liveBytes uint64
	var completed bool
	var buf [40]byte
	event := buf[:32]
	if moves != nil {
		event = buf[:]
	}
	for {
		tag, err := r.Peek(1)
		if err == io.EOF {
			break
		}
		if err != nil {
			return stats, err
		}
		if tag[0] == completion[0] {
			if line, err := r.ReadString('\n'); err != nil || line != completion || completed {
				return stats, fmt.Errorf("unexpected program output")
			}
			completed = true
			continue
		}
		if _, err := io.ReadFull(r, event); err != nil {
			return stats, fmt.Errorf("truncated allocation log: %w", err)
		}
		word := binary.LittleEndian.Uint64
		op, addr, size, detail := word(buf[:]), word(buf[8:]), word(buf[16:]), word(buf[24:])
		if moves != nil {
			if err := moves.record(op, addr, size, detail, word(buf[32:])); err != nil {
				return stats, err
			}
			if op >= ledgerPut {
				continue
			}
		}
		switch op {
		case ledgerAcquire:
			if detail != 0 {
				return stats, fmt.Errorf("uncleared allocation %x (%x)", addr, detail)
			}
			stats.acquired++
			if err := live.insert(addr, generation{stats.acquired, size}); err != nil {
				return stats, err
			}
			liveBytes += size
			stats.peakObjects = max(stats.peakObjects, uint64(len(live)))
		case ledgerRelease:
			i, ok := live.find(addr)
			if !ok || live[i].size != size {
				return stats, fmt.Errorf("release of unknown allocation %x/%d", addr, size)
			}
			stats.released++
			liveBytes -= size
			g := live[i].generation
			live = slices.Delete(live, i, i+1)
			retired(g, detail)
		case ledgerResize, ledgerTrim:
			i, ok := live.find(detail)
			if !ok || op == ledgerResize && size <= live[i].size || op == ledgerTrim && size >= live[i].size {
				return stats, fmt.Errorf("invalid resize of %x to %d", detail, size)
			}
			g := live[i].generation
			live = slices.Delete(live, i, i+1)
			liveBytes = liveBytes - g.size + size
			g.size = size
			if err := live.insert(addr, g); err != nil {
				return stats, err
			}
			if op == ledgerTrim {
				stats.trims++
			} else {
				stats.resizes++
			}
		default:
			return stats, fmt.Errorf("unexpected event %d after %d allocations", op, stats.acquired)
		}
		stats.peakBytes = max(stats.peakBytes, liveBytes)
	}
	if !completed || stats.acquired == 0 || len(live) != 0 || stats.released != stats.acquired || liveBytes != 0 {
		return stats, fmt.Errorf("completion %t, %d allocations, %d releases, %d live", completed, stats.acquired, stats.released, len(live))
	}
	return stats, nil
}

func TestLedgerReject(t *testing.T) {
	type event [4]uint64
	alloc, free := event{1, 16, 8, 0}, event{2, 16, 8, 0}
	for name, events := range map[string][]event{
		"wrap":               {{1, ^uint64(3), 8, 0}, {2, ^uint64(3), 8, 0}},
		"inside":             {alloc, {1, 18, 2, 0}, {2, 18, 2, 0}, free},
		"contains":           {alloc, {1, 12, 16, 0}, {2, 12, 16, 0}, free},
		"previous":           {alloc, {1, 23, 8, 0}, {2, 23, 8, 0}, free},
		"next":               {alloc, {1, 9, 8, 0}, {2, 9, 8, 0}, free},
		"grow into next":     {alloc, {1, 24, 8, 0}, {3, 16, 9, 16}, {2, 16, 9, 0}, {2, 24, 8, 0}},
		"move into previous": {alloc, {1, 32, 8, 0}, {3, 22, 12, 32}, {2, 22, 12, 0}, free},
		"live":               {alloc}, "duplicate": {alloc, free, free}, "reuse": {alloc, alloc, free},
		"dirty": {{1, 16, 8, 42}, free}, "size": {alloc, {2, 16, 4, 0}},
		"trim zero":       {alloc, {ledgerTrim, 16, 0, 16}, {2, 16, 0, 0}},
		"trim grows":      {alloc, {ledgerTrim, 16, 9, 16}, {2, 16, 9, 0}},
		"trim unchanged":  {alloc, {ledgerTrim, 16, 8, 16}, free},
		"trim stale size": {alloc, {ledgerTrim, 16, 4, 16}, free},
		"trim unknown":    {alloc, {ledgerTrim, 16, 4, 24}, free},
		"trim overlap":    {alloc, {1, 32, 8, 0}, {ledgerTrim, 30, 4, 16}, {2, 30, 4, 0}, {2, 32, 8, 0}},
		"resize":          {alloc, {3, 32, 16, 16}, free}, "overlap": {alloc, {1, 32, 8, 0}, {3, 16, 16, 32}},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			if err := binary.Write(&log, binary.LittleEndian, events); err != nil {
				t.Fatal(err)
			}
			log.WriteString("ok\n")
			if _, err := readLedger(&log, "ok\n", func(generation, uint64) {}); err == nil {
				t.Fatal("accepted invalid lifetime trace")
			}
		})
	}
}

func checkNoAllocations(t *testing.T, dir string, want []byte) {
	t.Helper()
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("output or allocation mismatch: %v, %d bytes, prefix %.80q", err, len(got), got)
		}
	}
}
