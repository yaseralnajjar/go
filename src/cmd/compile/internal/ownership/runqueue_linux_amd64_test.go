// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestNativeHandoffQueue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func worker(c chan int){
	p:=cell();*p=2
	for i:=range 600{c<-i+*p}
	<-c;println("unexpected resume")
}
func main(){
	c:=make(chan int);go worker(c)
	var sum int
	for range 600{v:=<-c;sum+=v}
	if sum==600*599/2+1200{println("pass")}
}
`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		info, err := buildinfo.ReadFile(app)
		if err != nil {
			t.Fatal(err)
		}
		var normalized bool
		for _, setting := range info.Settings {
			if setting.Key == "OwnershipRuntimeOptimized" {
				normalized = setting.Value == "true"
			}
		}
		if normalized != (len(flags) != 0) {
			t.Fatalf("%v: runtime flag normalization recorded as %t", flags, normalized)
		}
		obj, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^runtime.ownership(Publish|Take)$", app).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		for _, dest := range []string{"runtime.runqget", "runtime.runqputbatch"} {
			if strings.Count(string(obj), "CALL "+dest+"(SB)") != 1 {
				t.Fatalf("%v: missing direct %s\n%s", flags, dest, obj)
			}
		}
		checkWorkerExit(t, app, 1, 0, func(f *elf.File, syms []elf.Symbol, pid int) {
			offset := bootstrapOffsets(t, f)
			table := make(map[string]elf.Symbol)
			for _, s := range syms {
				table[s.Name] = s
			}
			checkQueueCounters(t, table["runtime.ownershipP"], pid, offset, 602)
			// Both symbols are relocation-free, so the linked bytes must be
			// identical to the upstream 1.27.5 linux/amd64 v1 archive.
			for name, want := range map[string]string{
				"runtime.runqget":      "67e45102cb6231610ca12a909a05bae313c774fa79728fc735ac4d891e3c91c3",
				"runtime.runqputbatch": "fef719527d52d8706283a255be7b641b3570b31ac9376dea22f4f9b336954941",
			} {
				s := table[name]
				if s.Size == 0 {
					t.Fatalf("missing %s", name)
				}
				section := f.Sections[s.Section]
				code := make([]byte, s.Size)
				if _, err := section.ReadAt(code, int64(s.Value-section.Addr)); err != nil {
					t.Fatal(err)
				}
				if got := fmt.Sprintf("%x", sha256.Sum256(code)); got != want {
					t.Fatalf("%s hash %s, want %s", name, got, want)
				}
			}
		})
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=runtime=-l", "-gcflags=all=-l"); err != nil {
		t.Fatalf("last matching wildcard: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=all=-l", "-gcflags=runtime=-l"); err == nil || !strings.Contains(out, "requires optimized runtime code") {
		t.Fatalf("last matching runtime flags: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=internal/runtime/atomic=-l"); err == nil || !strings.Contains(out, "requires optimized runtime code in internal/runtime/atomic") {
		t.Fatalf("explicitly disabled CAS inlining: %v %s", err, out)
	}
	// This counted compiler flag bypasses the driver's normalization.
	// The raw archive still has to pass the independent link-time check.
	if out, err := build(t, dir, "-ownership", "-gcflags=runtime=-l=1"); err == nil || !strings.Contains(out, "unverified native run queue entry") {
		t.Fatalf("unoptimized runtime archive: %v %s", err, out)
	}
}

func checkQueueCounters(t *testing.T, p elf.Symbol, pid int, offset func(string, string) uint64, want uint32) {
	t.Helper()
	if p.Value == 0 {
		t.Fatal("missing native P")
	}
	for _, field := range []string{"runqhead", "runqtail", "runnext"} {
		var data [8]byte
		if n, err := syscall.PtracePeekData(pid, uintptr(p.Value+offset("runtime.p", field)), data[:]); err != nil || n != len(data) {
			t.Fatalf("read %s: %d %v", field, n, err)
		}
		if field == "runnext" {
			if binary.LittleEndian.Uint64(data[:]) != 0 {
				t.Fatal("runnext occupied")
			}
		} else if count := binary.LittleEndian.Uint32(data[:]); count != want {
			t.Errorf("%s = %d, want %d", field, count, want)
		}
	}
}

// The first exchange starts the worker. Main either matches the worker
// again or returns while its peer is still waiting. Observe the queues
// on both sides of a match and after the drop continuation retires.
func TestNativeQueueMatchedOwner(t *testing.T) {
	const sender = "a:=cell(); c<-a; b:=cell(); c<-b"
	const receiver = "a:=<-c; b:=<-c; _=*a+*b"
	const sending, receiving, matched = 1, 2, 3
	for _, tc := range []struct {
		name, worker, main string
		state              byte
		payload            bool
	}{
		{"sender/before_match", sender, "a:=<-c; println(\"pass\"); b:=<-c; _=*a+*b", sending, true},
		{"sender/after_match", sender, "a:=<-c; b:=<-c; println(\"pass\"); _=*a+*b", matched, false},
		{"sender/unmatched", sender, "a:=<-c; println(\"pass\"); _=*a", sending, true},
		{"receiver/before_match", receiver, "a:=cell(); c<-a; b:=cell(); println(\"pass\"); c<-b", receiving, false},
		{"receiver/after_match", receiver, "a:=cell(); c<-a; b:=cell(); c<-b; println(\"pass\")", matched, true},
		{"receiver/unmatched", receiver, "a:=cell(); c<-a; b:=cell(); println(\"pass\"); _=*b", receiving, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc cell()*int{return new(int)}\nfunc worker(c chan *int){"+tc.worker+";println(\"late\")}\nfunc main(){c:=make(chan *int);go worker(c);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			checkWorkerSnapshots(t, filepath.Join(dir, "app"), 2, 0, func(f *elf.File, syms []elf.Symbol, pid int) {
				checkNativeWaitSnapshot(t, f, syms, pid, "worker", tc.state, tc.payload)
			}, func(f *elf.File, syms []elf.Symbol, pid int) {
				checkNativeWaitSnapshot(t, f, syms, pid, "", 0, false)
				for _, s := range syms {
					if s.Name == "runtime.ownershipP" {
						checkQueueCounters(t, s, pid, bootstrapOffsets(t, f), 4)
						return
					}
				}
				t.Fatal("missing native P")
			})
		})
	}
}

// The worker can complete a handoff and continue executing before g0
// runs again. Observe main's published G and mailbox at that point.
func TestNativeQueueMatchedMain(t *testing.T) {
	for _, tc := range []struct {
		name, worker, main string
		delivered          bool
	}{
		{"sender", "p:=<-c; if *p==7 {println(\"pass\")}", "p:=cell(); c<-p", false},
		{"receiver", "p:=cell(); c<-p; println(\"pass\")", "p:=<-c; if *p!=7 {println(\"bad\")}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc cell()*int {p:=new(int); *p=7; return p}\nfunc worker(c chan *int){"+tc.worker+"}\nfunc main(){c:=make(chan *int); go worker(c);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			checkWorkerSnapshots(t, filepath.Join(dir, "app"), 1, 0, func(f *elf.File, syms []elf.Symbol, pid int) {
				checkNativeWaitSnapshot(t, f, syms, pid, "main", 3, tc.delivered)
			}, func(f *elf.File, syms []elf.Symbol, pid int) {
				checkNativeWaitSnapshot(t, f, syms, pid, "", 0, false)
				for _, sym := range syms {
					if sym.Name == "runtime.ownershipP" {
						checkQueueCounters(t, sym, pid, bootstrapOffsets(t, f), 3)
						return
					}
				}
				t.Fatal("missing native P")
			})
		})
	}
}

// Remove one entry or change one status after observing the completed
// match. A missing wake must terminate before the peer resumes user code.
func TestNativeLostWake(t *testing.T) {
	const mainRecv = "p:=<-c; _=*p"
	const workerSend = "p:=cell(); c<-p; println(\"pass\")"
	const twoSend = "p:=cell(); c<-p; q:=cell(); c<-q; println(\"late\")"
	const twoRecv = "a:=<-c; b:=<-c; println(\"pass\"); _=*a+*b"
	for _, tc := range []struct {
		name, worker, main, waiter, symbol, typ, field string
		value                                          uint32
		cells                                          int
	}{
		{"main entry", workerSend, mainRecv, "main", "runtime.ownershipP", "runtime.p", "runqtail", 2, 1},
		{"worker entry", twoSend, twoRecv, "worker", "runtime.ownershipP", "runtime.p", "runqtail", 3, 2},
		{"worker status", twoSend, twoRecv, "worker", "runtime.ownershipWorkerG", "runtime.g", "atomicstatus", 4, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc cell()*int {return new(int)}\nfunc worker(c chan *int){"+tc.worker+"}\nfunc main(){c:=make(chan *int); go worker(c);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			traceWorkerSnapshots(t, filepath.Join(dir, "app"), tc.cells, 0, 2, "pass\n", func(f *elf.File, syms []elf.Symbol, pid int) {
				checkNativeWaitSnapshot(t, f, syms, pid, tc.waiter, 3, tc.waiter == "main")
				if t.Failed() {
					return
				}
				for _, sym := range syms {
					if sym.Name != tc.symbol {
						continue
					}
					var b [4]byte
					binary.LittleEndian.PutUint32(b[:], tc.value)
					at := sym.Value + bootstrapOffsets(t, f)(tc.typ, tc.field)
					if n, err := syscall.PtracePokeData(pid, uintptr(at), b[:]); err != nil || n != len(b) {
						t.Fatalf("write %s: %d %v", tc.field, n, err)
					}
					return
				}
				t.Fatalf("missing %s", tc.symbol)
			}, nil)
		})
	}
}

// Read native memory at the user-visible write and at process exit. The
// ELF supplies the layout so this check observes the queues the code uses.
func checkNativeWaitSnapshot(t *testing.T, f *elf.File, syms []elf.Symbol, pid int, waiter string, waiterState byte, waiterPayload bool) {
	t.Helper()
	off := bootstrapOffsets(t, f)
	addr := func(name string) uint64 {
		t.Helper()
		for _, s := range syms {
			if s.Name == "runtime."+name {
				return s.Value
			}
		}
		t.Fatalf("missing runtime.%s", name)
		return 0
	}
	word := func(at uint64) uint64 {
		t.Helper()
		var b [8]byte
		if n, err := syscall.PtracePeekData(pid, uintptr(at), b[:]); n != len(b) || err != nil {
			t.Fatalf("read at %#x: %d %v", at, n, err)
		}
		return binary.LittleEndian.Uint64(b[:])
	}
	// At the marker the waiter is either parked on a channel, or already
	// runnable in the P's FIFO. The matching G has not yielded yet.
	if waiter != "" {
		head := uint32(3)
		target := addr("ownershipWorkerG")
		if waiter == "main" {
			head = 2
			target = addr("ownershipMainG")
		}
		p := addr("ownershipP")
		tail, status := head, uint32(4) // _Gwaiting
		if waiterState == 3 {
			tail, status = head+1, 1 // _Grunnable
			if slot := word(p + off("runtime.p", "runq") + 8*uint64(head)); slot != target {
				t.Errorf("%s ready slot = %#x, want %#x", waiter, slot, target)
			}
		}
		if got := uint32(word(target + off("runtime.g", "atomicstatus"))); got != status {
			t.Errorf("%s status = %d, want %d", waiter, got, status)
		}
		if uint32(word(p+off("runtime.p", "runqhead"))) != head || uint32(word(p+off("runtime.p", "runqtail"))) != tail || word(p+off("runtime.p", "runnext")) != 0 {
			t.Errorf("%s ready queue does not cover [%d,%d)", waiter, head, tail)
		}
	}
	native, boxes := addr("ownershipNativeWait"), addr("ownershipHandoff")
	table := addr("ownershipChannels")
	base := word(table + off("runtime.ownershipChannelTable", "base"))
	count := word(table + off("runtime.ownershipChannelTable", "count"))
	inline := table + off("runtime.ownershipChannelTable", "inline")
	if waiter != "" {
		if base != inline || count != 1 {
			t.Errorf("expected one inline channel, base=%#x count=%d", base, count)
		}
	} else if base != 0 || count != 0 {
		t.Errorf("retained channel table %#x with %d entries", base, count)
	}
	channel := inline + off("runtime.ownershipChannelSlot", "native") + off("runtime.ownershipNativeChannel", "channel")
	var waiterNode uint64
	for _, role := range []string{"main", "worker"} {
		node := native + off("runtime.ownershipWaitState", "main")
		mailbox := boxes + off("runtime.ownershipScheduler", "main")
		if role == "worker" {
			base := addr("ownershipWorkerG")
			node = base + off("runtime.ownershipWorker", "wait")
			mailbox = base + off("runtime.ownershipWorker", "box")
		}
		node += off("runtime.ownershipWaitNode", "link")
		var state byte
		var gp uint64
		if role == waiter {
			waiterNode = node
			state = waiterState
			if state == 1 || state == 2 {
				gp = addr("ownershipWorkerG")
				if role == "main" {
					gp = addr("ownershipMainG")
				}
			}
		}
		// The runtime clears ownershipHandoff before exit. Only the
		// pre-resumption marker can witness ownership in a mailbox.
		if waiter != "" {
			got := byte(word(mailbox + off("runtime.ownershipMailbox", "ownershipWait") + off("runtime.ownershipWait", "state")))
			payload := word(mailbox + off("runtime.ownershipMailbox", "payload"))
			if got != state || (payload != 0) != (role == waiter && waiterPayload) {
				t.Errorf("%s mailbox state=%d payload=%#x, want state %d", role, got, payload, state)
			}
		}
		if word(node+off("runtime.sudog", "g")) != gp || word(node+off("runtime.sudog", "next")) != 0 ||
			word(node+off("runtime.sudog", "prev")) != 0 || byte(word(node+off("runtime.sudog", "isSelect"))) != 0 {
			t.Errorf("%s has invalid sudog links or identity", role)
		}
		for _, base := range []uint64{node + off("runtime.sudog", "elem"), node + off("runtime.sudog", "c") + off("runtime.maybeTraceableChan", "maybeTraceablePtr")} {
			if word(base+off("runtime.maybeTraceablePtr", "vp")) != 0 || word(base+off("runtime.maybeTraceablePtr", "vu")) != 0 {
				t.Errorf("%s retains a stack or channel address", role)
			}
		}
	}
	for i, name := range []string{"sendq", "recvq"} {
		var want uint64
		if waiterState == byte(i+1) {
			want = waiterNode
		}
		q := channel + off("runtime.hchan", name)
		if first, last := word(q+off("runtime.waitq", "first")), word(q+off("runtime.waitq", "last")); first != want || last != want {
			t.Errorf("%s=[%#x,%#x], want %#x", name, first, last, want)
		}
	}
}

func TestNativeHandoffQueueFailures(t *testing.T) {
	const entry = "ownership_handoff_linux_amd64.s"
	const schedule = "CALL runtime·ownershipSchedule<ABIInternal>(SB)"
	const shutdown = "CALL runtime·ownershipShutdown<ABIInternal>(SB)"
	const wake = "ownershipReady(gp)"
	const retire = "ownershipRetireRing(h)"
	const match = wake + "\n\t\t} else if h.closed && h.count == 0 && h.ring != nil {\n\t\t\t" + retire + "\n\t\t}\n\t\treturn value, false"
	const handoff = "ownership_handoff_linux_amd64.go"
	const readiness = "ownership_readiness_linux_amd64.go"
	const pollWake = "ownership_pollwake_linux_amd64.go"
	const filewait = "ownership_filewait_linux_amd64.go"
	const startFile = "ownershipStartFile(ownershipWorkerAt(gp.goid-1), stage, ownershipP.runqtail-ownershipP.runqhead)"
	const fileReady = "ownershipFileReady(idle, continuation)"
	const signal = "ownershipSignalThread(t, 0, uint32(t.file.ptr().goid))"
	const child = "ownership_workers_linux_amd64.go"
	const join = "ownership_join_linux_amd64.go"
	const tree = "incomplete or duplicate descendant join transitions"
	const parkRoot = "w.box.state = ownershipJoining\n\t\townershipPark(_Grunnable)"
	const rootSignal = "_, cancelled := ownershipWorkerExchange(channel, 0, true)"
	const register = "ownershipRegisterChild(w, child)"
	const spawn = "ownershipSpawn(false, tag*ownershipabi.ChildOffset+record, 1)"
	const compute = "own.state = ownershipComputing"
	const dispatch = "polls = 0\n\t\t\townershipDispatch(gp)"
	const computePark = compute + "\n\townershipPark(_Grunnable)"
	const startChild = "if count < 0 || len(tail)"
	const readChild = "if gp != &w.g || uint(i)"
	const reuse = "incomplete or duplicate worker stack reuse"
	const nested = "incomplete or duplicate nested worker transitions"
	const slot = "first := h.requested == 0"
	const start = "ownershipPublish(wp)"
	const put = "runqputbatch(&ownershipP, &q)"
	const get = "func runqget(pp *p) (gp *g, inheritTime bool) {"
	const project = "ownershipPollProject(&q.bits, fds, used, n)"
	const group = "ownershipPollGroup(&q.bits, ownershipPollMasks(gp), int(slot.fd-ownershipSelectBase), fds, links, used)"
	cases := []struct{ name, file, old, replacement, diagnostic, output string }{
		{"duplicate poll buffer", readiness, "fds, links, first := ownershipPollBuffer(count)", "fds, links, first := ownershipPollBuffer(count);ownershipPollBuffer(count)", "duplicate scheduler call", ""},
		{"duplicate poll projection", readiness, project, project + "; " + project, "unexpected file operation runtime.ownershipPollProject from runtime.ownershipPollFiles", ""},
		{"duplicate poll mask", readiness, group, group + "; ownershipPollMasks(gp)", "unexpected file operation runtime.ownershipPollMasks from runtime.ownershipPollFiles", ""},
		{"duplicate poll index", readiness, "index := ownershipPollIndex(fds, links, used, int32(slot.fd-1), events)", "index := ownershipPollIndex(fds, links, used, int32(slot.fd-1), events); ownershipPollIndex(fds, links, used, int32(slot.fd-1), events)", "unexpected file operation runtime.ownershipPollIndex from runtime.ownershipPollFiles", ""},
		{"missing poll notification", filewait, "ownershipSysNotifyPoll(pid) != 0", "pid < 0", "missing file operation runtime.ownershipSysNotifyPoll", ""},
		{"foreign poll notification", handoff, "ownershipHandoff.requested++", "ownershipSysNotifyPoll(1); ownershipHandoff.requested++", "unexpected file operation runtime.ownershipSysNotifyPoll", ""},
		{"duplicate poll setup", handoff, "ownershipInitPollWake()", "ownershipInitPollWake(); ownershipInitPollWake()", "duplicate scheduler call", ""},
		{"foreign poll mask", handoff, "ownershipHandoff.requested++", "ownershipPollWake.mask=1; ownershipHandoff.requested++", "references private worker state runtime.ownershipPollWake", ""},
		{"missing poll handler", pollWake, "abi.FuncPCABIInternal(ownershipSysPollInterrupt)", "0", "invalid poll signal reference", ""},
		{"duplicate poll handler", pollWake, "abi.FuncPCABI0(sigreturn__sigaction)", "abi.FuncPCABIInternal(ownershipSysPollInterrupt)", "poll signal", ""},
		{"missing poll restorer", pollWake, "abi.FuncPCABI0(sigreturn__sigaction)", "0", "incomplete poll signal setup", ""},
		{"missing mixed wait", filewait, "ownershipWaitMixed(fds, used, mixedDeadline)", "_, _ = used, mixedDeadline", "missing scheduler call from runtime.ownershipFileReady to runtime.ownershipWaitMixed", ""},
		{"missing poll syscall", readiness, "n := ownershipSysPpoll(fds, used, timeout)", "_ = timeout; n := 0", "unexpected file operation runtime.ownershipPollSlot from runtime.ownershipPollFiles", ""},
		{"missing poll deadline", readiness, "deadline := ownershipWaitDeadline()", "deadline := ownershipHandoff.polls.deadline", "missing scheduler call from runtime.ownershipPollFiles to runtime.ownershipWaitDeadline", ""},
		{"missing completion deadline", filewait, "deadline := ownershipWaitDeadline()", "deadline := ownershipHandoff.polls.deadline", "missing scheduler call from runtime.ownershipFileReady to runtime.ownershipWaitDeadline", ""},
		{"missing readiness wait", handoff, "ownershipPollFiles(gp == nil, mixed)", "_ = mixed", "unexpected file operation runtime.ownershipPollSlot from runtime.ownershipSchedule", ""},
		{"duplicate readiness registration", handoff, "ownershipQueuePoll(gp, *interest)", "ownershipQueuePoll(gp, *interest);ownershipQueuePoll(gp, *interest)", "duplicate scheduler call", ""},
		{"missing readiness requeue", readiness, "ownershipQueuePoll(gp, *slot)", "", "missing scheduler call from runtime.ownershipPollFiles to runtime.ownershipQueuePoll", ""},
		{"missing readiness wake", readiness, "ownershipReady(gp)", "", "invalid descriptor readiness transition", ""},
		{"duplicate readiness wake", readiness, "ownershipReady(gp)", "ownershipReady(gp);ownershipReady(gp)", "invalid descriptor readiness transition", ""},
		{"missing shutdown", entry, shutdown, "", "incomplete entry call sequence", ""},
		{"duplicate shutdown", entry, shutdown, shutdown + "\n\t" + shutdown, "invalid entry call sequence", ""},
		{"early shutdown", entry, schedule + "\n\t" + shutdown, shutdown + "\n\t" + schedule, "invalid entry call sequence", ""},
		{"zero launch mask", handoff, slot, slot + ";if entry==1 {mask=0}", "", ""},
		{"negative launch mask", handoff, slot, slot + ";if entry==1 {mask=-1}", "", ""},
		{"compute launch mask", handoff, slot, slot + ";if entry==1 {mask=2;compute=true}", "", ""},
		{"sibling launch mask", handoff, slot, slot + ";if entry>ownershipabi.ChildOffset {mask=2}", "", ""},
		{"duplicate sibling", handoff, slot, slot + ";if entry>=2*ownershipabi.ChildOffset {entry-=ownershipabi.ChildOffset}", "", ""},
		{"skipped sibling", handoff, slot, slot + ";if entry>ownershipabi.ChildOffset {entry+=ownershipabi.ChildOffset}", "", ""},
		{"wrong sibling capture", handoff, slot, slot + ";if entry>ownershipabi.ChildOffset {entry++}", "", ""},
		{"negative snapshot count", child, startChild, "count=-1;" + startChild, "", ""},
		{"excess snapshot count", child, startChild, "count=3;" + startChild, "", ""},
		{"missing snapshot", child, "child.argc = count", "child.argc=0", "", ""},
		{"stale snapshot", child, startChild, "count=0;" + startChild, "", ""},
		{"nonzero snapshot padding", child, startChild, "second=1;" + startChild, "", ""},
		{"negative snapshot index", child, readChild, "i=-1;" + readChild, "", ""},
		{"past snapshot end", child, readChild, "i=1;" + readChild, "", ""},
		{"wrong snapshot arity", child, readChild, "count++;" + readChild, "", ""},
		{"missing worker retirement", handoff, "ownershipRecycleWorker(worker)", "", "missing scheduler call from runtime.ownershipSchedule to runtime.ownershipRecycleWorker", ""},
		{"missing root retirement", join, "ownershipRecycleWorker(root)", "", "missing scheduler call from runtime.ownershipRetireChild to runtime.ownershipRecycleWorker", ""},
		{"missing argument retirement", handoff, "ownershipDropArgs(worker)", "", "missing scheduler call from runtime.ownershipSchedule to runtime.ownershipDropArgs", ""},
		{"missing argument shutdown", handoff, "ownershipDropArgs(ownershipWorkerAt(i))", "", "missing scheduler call from runtime.ownershipShutdown to runtime.ownershipDropArgs", ""},
		{"missing descendant park", join, parkRoot, "w.box.state = ownershipJoining", tree, ""},
		{"missing descendant retirement", handoff, "ownershipRetireChild(worker)", "", tree, ""},
		{"missing descendant wake", join, "ownershipReady(&root.g)", "", tree, ""},
		{"duplicate descendant wake", join, "ownershipReady(&root.g)", "ownershipReady(&root.g);ownershipReady(&root.g)", tree, ""},
		{"missing descendant signal", join, rootSignal, "cancelled := false", tree, ""},
		{"duplicate descendant signal", join, rootSignal, "ownershipWorkerExchange(channel,0,true);" + rootSignal, tree, ""},
		{"missing descendant registration", child, register, "", nested, ""},
		{"duplicate descendant registration", child, register, register + ";" + register, nested, ""},
		{"missing child park", child, "ownershipPark(_Grunnable)", "", nested, ""},
		{"missing child spawn", child, spawn, "", nested, ""},
		{"duplicate child spawn", child, spawn, spawn + ";" + spawn, nested, ""},
		{"missing child yield", child, "return ownershipCompute()", "return false", nested, ""},
		{"missing join", "ownership_parallel_linux_amd64.go", "ownershipJoin(t)", "", "incomplete or duplicate parallel worker transitions", ""},
		{"missing completion signal", "ownership_parallel_linux_amd64.go", "ownershipFinishFile(t, id)", "", "incomplete helper submission or file completion", ""},
		{"duplicate file submission", handoff, startFile, startFile + "; " + startFile, "duplicate scheduler call", ""},
		{"foreign spin", handoff, "ownershipHandoff.requested++", "procyieldAsm(mutexActiveSpinSize); ownershipHandoff.requested++", "invalid spin delay", ""},
		{"foreign file completion", handoff, "ownershipHandoff.requested++", "ownershipFileDone.Store(1); ownershipHandoff.requested++", "references private worker state runtime.ownershipFileDone", ""},
		{"missing deadline recall", filewait, "\t\townershipRecallFile()\n", "", "missing scheduler call", ""},
		{"missing continuation", "ownership_parallel_linux_amd64.go", "!ownershipContinueFile(t, worker)", "true", "missing scheduler call", ""},
		{"missing borrowed dispatch", filewait, "ownershipDispatch(&w.g)", "", "missing scheduler call", ""},
		{"duplicate borrowed dispatch", filewait, "ownershipDispatch(&w.g)", "ownershipDispatch(&w.g);ownershipDispatch(&w.g)", "duplicate scheduler call", ""},
		{"missing file publication", filewait, "ownershipPublish(&w.g)", "", "incomplete helper submission or file completion", ""},
		{"missing file submission", handoff, "!ownershipSubmit(&ownershipAux[ownershipFileThread], 1, kind)", "false", "incomplete helper submission or file completion", ""},
		{"missing file completion", handoff, fileReady, "continuation, (*g)(nil)", "incomplete helper submission or file completion", ""},
		{"duplicate file completion", handoff, "mainReady, returned := " + fileReady, fileReady + ";mainReady, returned := " + fileReady, "incomplete helper submission or file completion", ""},
		{"missing staged submission", filewait, signal, "", "missing scheduler call from runtime.ownershipFileReady to runtime.ownershipSignalThread", ""},
		{"duplicate staged submission", filewait, signal, signal + "; " + signal, "duplicate scheduler call", ""},
		{"missing batch wait", handoff, "ownershipWaitThread(t, uint32(next.goid))", "0", "incomplete or duplicate parallel worker transitions", ""},
		{"missing acknowledgment", "ownership_parallel_linux_amd64.go", "ownershipSignalThread(t, id, 0)", "", "missing scheduler call from runtime.ownershipServe to runtime.ownershipSignalThread", ""},
		{"missing stop", handoff, "ownershipStopThreads(&h.files)", "", "incomplete or duplicate parallel worker transitions", ""},
		{"duplicate assignment", "ownership_parallel_linux_amd64.go", "ownershipSignalThread(t, 0, id)", "ownershipSignalThread(t, 0, id); ownershipSignalThread(t, 0, id)", "duplicate scheduler call", ""},
		{"missing ring claim", "ownership_buffer_linux_amd64.go", "return ownershipTransfer(h, word, payload, sending)", "return 0, nil, false", "incomplete or duplicate parallel buffer transfer", ""},
		{"repeated reservation", "ownership_buffer_linux_amd64.go", "m := ownershipBufferSlot(h, op)", "ownershipBufferSlot(h,op); m := ownershipBufferSlot(h, op)", "incomplete or duplicate parallel buffer transfer", ""},
		{"foreign batch state", handoff, "ownershipHandoff.requested++", "if ownershipBatchActive { ownershipFatal() };ownershipHandoff.requested++", "references private worker state runtime.ownershipBatchActive", ""},
		{"missing channel handoff", handoff, "\t\townershipPark(_Grunnable)\n", "", "incomplete or duplicate parallel worker transitions", ""},
		{"foreign primary", handoff, "ownershipHandoff.requested++", "if ownershipPrimary != 0 { ownershipFatal() }; ownershipHandoff.requested++", "references private worker state runtime.ownershipPrimary", ""},
		{"missing compute inventory", "ownership_parallel_linux_amd64.go", "*slot = ownershipTakeThread(false)", "*slot = nil", "missing scheduler call from runtime.ownershipTryParallel to runtime.ownershipTakeThread", ""},
		{"missing file inventory", filewait, "t = ownershipTakeThread(true)", "t = nil", "missing scheduler call from runtime.ownershipStartFile to runtime.ownershipTakeThread", ""},
		{"missing thread release", "ownership_parallel_linux_amd64.go", "ownershipReleaseThread(t)", "", "missing scheduler call from runtime.ownershipTrimThreads to runtime.ownershipReleaseThread", ""},
		{"missing file thread release", filewait, "ownershipReleaseThread(t)", "", "missing scheduler call from runtime.ownershipTrimFiles to runtime.ownershipReleaseThread", ""},
		{"missing file pool trim", handoff, "ownershipTrimFiles(max(launched-retired, h.files.borrowed+ownershipInlineThreads-1))", "", "missing scheduler call from runtime.ownershipSchedule to runtime.ownershipTrimFiles", ""},
		{"missing file pool shutdown", "ownership_parallel_linux_amd64.go", "ownershipTrimFiles(p.active)", "", "missing scheduler call from runtime.ownershipStopThreads to runtime.ownershipTrimFiles", ""},
		{"missing overflow join", handoff, "ownershipTrimThreads()", "", "missing scheduler call from runtime.ownershipSchedule to runtime.ownershipTrimThreads", ""},
		{"foreign thread state", handoff, "ownershipHandoff.requested++", "if ownershipAux[0].tid != 0 { ownershipFatal() }; ownershipHandoff.requested++", "references private worker state runtime.ownershipAux", ""},
		{"invalid worker layout", child, "var ownershipWorkerFeatures = ownershipabi.WorkerAll", "var ownershipWorkerFeatures = ownershipabi.WorkerSelect", "invalid worker feature layout", ""},
		{"spawn reads layout", handoff, "ownershipHandoff.requested++", "if ownershipWorkerFeatures!=0 { ownershipFatal() }; ownershipHandoff.requested++", "references private worker state runtime.ownershipWorkerFeatures", ""},
		{"spawn addresses scratch", handoff, "ownershipHandoff.requested++", "if ownershipScratchAt(0)==nil { ownershipFatal() }; ownershipHandoff.requested++", "runtime.ownershipScratchAt", ""},
		{"spawn reads selection", handoff, "ownershipHandoff.requested++", "if ownershipWorkerSelections[0].queued { ownershipFatal() }; ownershipHandoff.requested++", "references private worker state runtime.ownershipWorkerSelections", ""},
		{"spawn binds selection", handoff, "ownershipHandoff.requested++", "if ownershipSelectionAt(0).queued { ownershipFatal() }; ownershipHandoff.requested++", "runtime.ownershipSelectionAt", ""},
		{"spawn reads worker", handoff, "ownershipHandoff.requested++", "if ownershipWorkerG[0].goid != 0 { ownershipFatal() }; ownershipHandoff.requested++", "references private worker state runtime.ownershipWorkerG", ""},
		{"cancellation reads worker", handoff, "w := &n.main", "if ownershipWorkerG[0].goid == 0 { ownershipFatal() }; w := &n.main", "references private worker state runtime.ownershipWorkerG", ""},
		{"missing stack clear", "ownership_linux_amd64.go", "memclrNoHeapPointers(unsafe.Pointer(hi-n), n)", "", reuse, ""},
		{"missing joined clear", "ownership_linux_amd64.go", "ownershipClearFixedStack(stk.hi)", "unsafe.Pointer(stk.lo)", reuse, ""},
		{"missing retired clear", "ownership_stackrun_linux_amd64.go", "return ownershipClearFixedStack(hi)", "return unsafe.Pointer(hi - ownershipabi.StackSize)", reuse, ""},
		{"duplicate detached stack", "ownership_stackrun_linux_amd64.go", "hi := r.popRetired(stride)", "hi := r.popRetired(stride) + r.popRetired(stride)", reuse, ""},
		{"missing stack shutdown", handoff, "ownershipFlushStacks(&ownershipIdleStacks.run, true)", "", "incomplete or duplicate worker stack management", ""},
		{"missing stack retirement", "ownership_linux_amd64.go", "ownershipRetireFixedStack(&idle.run, stk.hi-total, total)", "", "incomplete or duplicate worker stack management", ""},
		{"duplicate stack release", "ownership_stackrun_linux_amd64.go", "r.retired = ownershipStackRange{base, stride}", "ownershipFlushStacks(r, false); r.retired = ownershipStackRange{base, stride}", "incomplete or duplicate worker stack management", ""},
		{"missing main stack release", handoff, "ownershipStackFree(&ownershipMainG)", "", "missing scheduler call from runtime.ownershipShutdown to runtime.ownershipStackFree", ""},
		{"missing stack cycle end", handoff, "ownershipCycleStacks(false)", "", "missing scheduler call from runtime.ownershipShutdown to runtime.ownershipCycleStacks", ""},
		{"missing overflow release", handoff, "if ownershipHandoff.files.active == 0 {\n\t\townershipReleaseWorkers()\n\t}", "", "missing scheduler call from runtime.ownershipShutdown to runtime.ownershipReleaseWorkers", ""},
		{"missing refill", handoff, "ownershipPublish(next)", "", "incomplete or duplicate runnable publication", ""},
		{"duplicate worker growth", handoff, "ownershipGrowWorkers(h.slots)", "ownershipGrowWorkers(h.slots);ownershipGrowWorkers(h.slots)", "duplicate scheduler call from runtime.ownershipSpawn to runtime.ownershipGrowWorkers", ""},
		{"spawn reads ready queue", handoff, "ownershipHandoff.requested++", "if ownershipOverflow.size != 0 {ownershipFatal()};ownershipHandoff.requested++", "references private worker state runtime.ownershipOverflow", ""},
		{"missing ring retirement", handoff, match, strings.Replace(match, retire, "", 1), "missing scheduler call from runtime.ownershipExchangeCore to runtime.ownershipRetireRing", ""},
		{"duplicate ring retirement", handoff, match, strings.Replace(match, retire, retire+"; "+retire, 1), "duplicate scheduler call from runtime.ownershipExchangeCore to runtime.ownershipRetireRing", ""},
		{"missing table release", handoff, "ownershipReleaseChannels()", "", "missing scheduler call from runtime.ownershipShutdown to runtime.ownershipReleaseChannels", ""},
		{"duplicate table release", handoff, "ownershipReleaseChannels()", "ownershipReleaseChannels(); ownershipReleaseChannels()", "duplicate scheduler call from runtime.ownershipShutdown to runtime.ownershipReleaseChannels", ""},
		{"caller rereads channel table", handoff, "index, ch := ownershipLookupChannel(channel)", "if ownershipChannels.count == 0 { ownershipFatal() }; index, ch := ownershipLookupChannel(channel)", "references private worker state runtime.ownershipChannels", ""},
		{"spawn reads channel table", handoff, "ownershipHandoff.requested++", "if ownershipChannels.count == 0 { ownershipFatal() }; ownershipHandoff.requested++", "references private worker state runtime.ownershipChannels", ""},
		{"cancellation reads main mailbox", handoff, "w := &n.main", "if ownershipHandoff.main.word != 0 { ownershipFatal() }; w := &n.main", "references private worker state runtime.ownershipHandoff", ""},
		{"launcher reads worker", "ownership_handoff_linux_amd64.s", "MOVQ 8(SP), DI", "LEAQ runtime·ownershipWorkerG(SB), DI\n\tMOVQ 8(SP), DI", "references private worker state runtime.ownershipWorkerG", ""},
		{"skipped native dequeue", handoff, "sg := ownershipWaitTake(q, !sending)", "sg := opposite; if opposite.ticket != 0 { sg = ownershipWaitTake(q, !sending) }", "", ""},
		{"crossed native queues", handoff, "sg := ownershipWaitTake(q, !sending)", "sg := ownershipWaitTake(q, sending)", "", ""},
		{"wrong waiter", handoff, "ownershipWaitPut(q, sending, self)", "ownershipWaitPut(q, sending, &ownershipWorkerAt(0).wait)", "", ""},
		{"select waiter", handoff, "if current != gp || !ownershipWaitNodeOK", "self.link.isSelect = true; if current != gp || !ownershipWaitNodeOK", "", ""},
		{"waiter stack address", handoff, "if current != gp || !ownershipWaitNodeOK", "self.link.elem.vu = 1; if current != gp || !ownershipWaitNodeOK", "", ""},
		{"wrong cancel queue", handoff, "ownershipWaitRemove(ch, send, w)", "ownershipWaitRemove(ch, !send, w)", "", "pass\n"},
		{"changed channel leaf", "chan.go", "sgp.next = nil\n\tx := q.last", "if sgp.isSelect { return }; sgp.next = nil\n\tx := q.last", "unverified native channel wait queue entry runtime.ownershipWaitPut", ""},
		{"wake inferred by scheduler", handoff, dispatch, dispatch + "\n\t\t\tif ownershipHandoff.main.state == ownershipMatched { ownershipPublish(&ownershipMainG) }", "incomplete or duplicate runnable publication", ""},
		{"missing compute yield", "ownership_parallel_linux_amd64.go", computePark, compute, "incomplete or duplicate parallel worker transitions", ""},
		{"duplicate compute yield", "ownership_parallel_linux_amd64.go", computePark, computePark + ";ownershipPark(_Grunnable)", "incomplete or duplicate parallel worker transitions", ""},
		{"missing compute dispatch", handoff, "\t\t\townershipPublish(gp)", "", "incomplete or duplicate runnable publication", ""},
		{"unpublished worker", handoff, start, "", "incomplete or duplicate runnable publication", ""},
		{"missing match wake", handoff, match, strings.Replace(match, wake, "", 1), "incomplete or duplicate runnable publication", ""},
		{"duplicate match wake", handoff, match, strings.Replace(match, wake, wake+"; "+wake, 1), "incomplete or duplicate runnable publication", ""},
		{"runnable unmatched worker", handoff, "ownershipWaitCancel(wp, state, own.channel)", "ownershipWaitCancel(wp, state, own.channel)\n\t\tatomic.Store(ownershipStatus(wp), _Grunnable)", "", "pass\n"},
		{"empty publication", handoff, "gQueue{head: u, tail: u, size: 1}", "gQueue{}", "", ""},
		{"foreign slot", handoff, put, put + "\n\townershipP.runq[tail%uint32(len(ownershipP.runq))] = 0", "", ""},
		{"full ring", handoff, put, "ownershipP.runqtail = ownershipP.runqhead + uint32(len(ownershipP.runq))\n" + put, "", ""},
		{"inlined queue read", handoff, put, "if !runqempty(&ownershipP) { ownershipFatal() }\n\t" + put, "inlines private native queue operation runtime.runqempty", ""},
		{"changed leaf", "proc.go", get, get + "\n\tif pp == nil { return nil, false }", "unverified native run queue entry runtime.runqget", ""},
		{"slow path", handoff, put, "runqput(&ownershipP, gp, false)\n" + put, "unsupported function runtime.runqput", ""},
	}

	// Check all edits before rebuilding the runtime. Even a focused
	// scheduler run should flag stale or ambiguous mutation sites.
	runtimeDir := filepath.Join(testenv.GOROOT(t), "src", "runtime")
	sources := make(map[string]string)
	for _, tc := range cases {
		if _, ok := sources[tc.file]; !ok {
			src, err := os.ReadFile(filepath.Join(runtimeDir, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			sources[tc.file] = string(src)
		}
		if n := strings.Count(sources[tc.file], tc.old); n != 1 {
			t.Errorf("%s: found %d occurrences of %q in %s, want 1", tc.name, n, tc.old, tc.file)
		}
	}
	if t.Failed() {
		return
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			program := `package main
func worker(c chan int){c<-47;c<-99}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==47{println("pass")}}
`
			if tc.old == slot {
				program = `package main
func leaf(c chan int,n int){c<-n}
func worker(c chan int,n int){go leaf(c,n);go leaf(c,n);go leaf(c,n)}
func main(){c:=make(chan int);go worker(c,47);v:=<-c;if v==47{println("pass")}}`
			}
			if tc.file == child {
				program = `package main
func leaf(c chan int,n int){c<-n}
func worker(c chan int,n int){go leaf(c,n+1)}
func main(){c:=make(chan int);go worker(c,46);v:=<-c;if v==47{println("pass")}}`
			}
			if tc.file == join {
				program = waitGroupSource + `wg.Go(func(){if count.Load()==0{wg.Go(add)}});wg.Wait();println(count.Load())}`
			}
			if tc.file == "ownership_parallel_linux_amd64.go" {
				program = parallelProgram + `func worker(c chan int){
 if cap(c)!=0{return}
 n:=0
 for i:=range iterations{n+=i}
 c<-n
}
func main(){c:=make(chan int);go worker(c);if <-c==totalWork{println("pass")}}`
			}
			write(t, dir, "main.go", program)
			original := filepath.Join(runtimeDir, tc.file)
			write(t, dir, "replacement.txt", strings.Replace(sources[tc.file], tc.old, tc.replacement, 1))
			overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(dir, "replacement.txt")}})
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "overlay.json", string(overlay))
			out, err := build(t, dir, "-ownership", "-overlay="+filepath.Join(dir, "overlay.json"))
			if tc.diagnostic != "" {
				if err == nil || !strings.Contains(out, tc.diagnostic) {
					t.Fatalf("link: %v %s", err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			trace, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 || string(trace) != tc.output {
				t.Fatalf("run: %v %q", err, trace)
			}
		})
	}
}

// Single step the unmodified executable to attribute a rejection to the
// consumer guard itself. The tracer changes only the private P's counters
// and runnext. It stops before either the upstream leaf or the fatal path
// executes an instruction.
func TestNativeQueueConsumerBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(c chan int){c<-7}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==7{println("pass")}}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	f, err := elf.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	symbols, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	pc := make(map[string]uint64)
	for _, s := range symbols {
		pc[s.Name] = s.Value
	}
	for _, name := range []string{"runtime.ownershipTake", "runtime.runqget", "runtime.ownershipFatal", "runtime.ownershipP"} {
		if pc[name] == 0 {
			t.Fatalf("missing %s", name)
		}
	}
	off := bootstrapOffsets(t, f)
	p := pc["runtime.ownershipP"]
	head, tail, next := p+off("runtime.p", "runqhead"), p+off("runtime.p", "runqtail"), p+off("runtime.p", "runnext")
	for _, tc := range []struct {
		name       string
		head, tail uint32
		runnext    uint64
		valid      bool
	}{
		{"empty", 13, 13, 0, true},
		{"one", 13, 14, 0, true},
		{"rollover", ^uint32(0), 0, 0, true},
		{"two", 13, 15, 0, true},
		{"max", 13, 78, 0, true},
		{"over", 13, 79, 0, false},
		{"255", 0, 255, 0, false},
		{"256", 0, 256, 0, false},
		{"257", 0, 257, 0, false},
		{"rewound", 1, 0, 0, false},
		{"runnext", 0, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			cmd := testenv.Command(t, app)
			// Startup reads GOMAXPROCS from the initial environment. Keep
			// that scan independent of the host's environment size and
			// keep this queue on a single processor during observation.
			cmd.Env = []string{"GOMAXPROCS=1"}
			cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
			if err := cmd.Start(); err != nil {
				if os.IsPermission(err) {
					t.Skipf("ptrace unavailable: %v", err)
				}
				t.Fatal(err)
			}
			defer func() { cmd.Process.Kill(); cmd.Wait() }()
			pid := cmd.Process.Pid
			wait := func() {
				t.Helper()
				var status syscall.WaitStatus
				if _, err := syscall.Wait4(pid, &status, 0, nil); err != nil || !status.Stopped() || status.StopSignal() != syscall.SIGTRAP {
					t.Fatalf("step: %v %v", status, err)
				}
			}
			wait()
			poke := func(addr uint64, data []byte) {
				t.Helper()
				if n, err := syscall.PtracePokeData(pid, uintptr(addr), data); n != len(data) || err != nil {
					t.Fatalf("write at %#x: %d %v", addr, n, err)
				}
			}
			entered := false
			for range 4096 {
				var regs syscall.PtraceRegs
				if err := syscall.PtraceGetRegs(pid, &regs); err != nil {
					t.Fatal(err)
				}
				switch regs.Rip {
				case pc["runtime.ownershipTake"]:
					if entered {
						t.Fatal("consumer reentered")
					}
					entered = true
					poke(head, binary.LittleEndian.AppendUint32(nil, tc.head))
					poke(tail, binary.LittleEndian.AppendUint32(nil, tc.tail))
					poke(next, binary.LittleEndian.AppendUint64(nil, tc.runnext))
				case pc["runtime.runqget"], pc["runtime.ownershipFatal"]:
					if !entered || (regs.Rip == pc["runtime.runqget"]) != tc.valid {
						t.Fatalf("unexpected entry %#x, entered=%t valid=%t", regs.Rip, entered, tc.valid)
					}
					return
				}
				if err := syscall.PtraceSingleStep(pid); err != nil {
					t.Fatal(err)
				}
				wait()
			}
			t.Fatal("consumer did not reach a verified entry")
		})
	}
}
