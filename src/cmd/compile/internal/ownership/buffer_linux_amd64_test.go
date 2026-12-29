// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInferredChannelCapacity(t *testing.T) {
	for _, tc := range []struct{ name, expr string }{
		{"local", "n"},
		{"narrow", "small(&calls)"},
		{"widen", "int(small(&calls))"},
		{"mask", "wide(&calls)&2047"},
		{"clamp", "max(1025,min(wide(&calls),2048))"},
		{"other channel", "cap(other)"},
		{"slice", "len(buf)"},
		{"capped length", "min(len(buf),1025)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			want := 1
			if !strings.Contains(tc.expr, "&calls") {
				want = 0
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
func small(calls *int)uint16{*calls++;return 1025}
func wide(calls *int)int{*calls++;return -1023}
func worker(c chan int){c<-cap(c)}
func main(){
	n:=1025
	calls:=0
	buf:=make([]byte,1025)
	_=len(buf)
	other:=make(chan int,1025)
	_=cap(other)
	c:=make(chan int,%s)
	go worker(c)
	v:=<-c
	if v==n&&cap(c)==n&&calls==%d{println("pass")}
}`, tc.expr, want))
			compareOutputs(t, dir, "pass\n")
		})
	}
}

// A non-power-of-two ring must preserve FIFO order around both ends,
// including replacement of a received value by a blocked sender.
func TestChannelRingWrap(t *testing.T) {
	for _, n := range []int{255, 256, 257, 1025} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
const size=%d
func send(c chan<- int){
	for i:=range 3*size+1 {c<-i}
	close(c)
}
func main(){
	c:=make(chan int,size)
	go send(c)
	n:=0
	for v:=range c{
		if v!=n{return}
		n++
	}
	if n==3*size+1&&len(c)==0&&cap(c)==size{println("pass")}
}`, n))
			compareOutputs(t, dir, "pass\n")
		})
	}
}

// At shutdown the channel owns a mapping and two payloads. A worker
// that has not yet run cannot own any of them.
func TestChannelRingDrop(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
type page [2048]int
func read(c chan *page){p:=<-c;if p[0]!=0 {println("unexpected")}}
func main(){
	c:=make(chan *page,1025)
	go read(c)
	for range 2 {p:=new(page);c<-p}
	if len(c)==2 {println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 2 3 write -2 -3 -1 -A", 1025*ownershipabi.MailboxBytes, 16384, 16384)
	}
}

// When a full channel wakes a blocked sender the oldest buffered
// pointer moves to the receiver and the sender fills the vacant slot.
func TestChannelRingTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
const size=1025
func send(c chan<- *int){
	for i:=range 3*size+1{
		p:=new(int)
		*p=i
		c<-p
	}
	close(c)
}
func main(){
	c:=make(chan *int,size)
	go send(c)
	n:=0
	for p:=range c {
		if *p!=n{return}
		n++
	}
	if n==3*size+1 && len(c)==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestChannelRingDeadlock(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
type page [2048]int
func wait(c chan *page,done chan int){if cap(c)>0{<-done}}
func main(){
	c:=make(chan *page,1025)
	done:=make(chan int)
	go wait(c,done)
	p:=new(page)
	c<-p
	<-done
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		trace := filepath.Join(dir, "trace")
		out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", trace, filepath.Join(dir, "app")).CombinedOutput()
		if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || string(out) != "fatal error: all goroutines are asleep - deadlock!\n" {
			t.Fatalf("trace: %v %q", err, out)
		}
		events := workerMappingEvents(t, trace, 1025*ownershipabi.MailboxBytes, 16384)
		if got, want := strings.Join(events, " "), "A 1 2 B -B -2 -1 -A"; got != want {
			t.Fatalf("mapping events %q, want %q", got, want)
		}
	}
}

// A private channel may have no runtime handle at all. A shared
// channel's occupancy must instead be sampled at the make, before
// the worker is able to consume the message.
func TestChannelSizeQuery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(a,b,c chan int) {
	x:=<-a
	b<-x+cap(b)
	c<-x+cap(c)
}
func main(){
	a:=make(chan int,1025)
	a<-5
	b:=make(chan int,len(a))
	c:=make(chan int,cap(a))
	go work(a,b,c)
	x:=<-b
	y:=<-c
	if x==6&&y==1030&&cap(b)==1&&cap(c)==1025 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

// Creation order can differ from launch argument order. The final
// handle is initialized first and still owns its tail at shutdown.
func TestLastWorkerChannelRelease(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
type page [2048]int
func wait(a,b,c,d,e,f chan int, tail chan *page){<-a}
func main(){
 tail:=make(chan *page,1025)
 a:=make(chan int)
 b:=make(chan int)
 c:=make(chan int)
 d:=make(chan int)
 e:=make(chan int)
 f:=make(chan int)
 go wait(a,b,c,d,e,f,tail)
 for range 3{p:=new(page);tail<-p}
 close(tail)
 _,ok:=<-tail
 if ok && len(tail)==2 {println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 2 3 4 -2 write -3 -4 -1 -A", 1025*ownershipabi.MailboxBytes, 16384, 16384, 16384)
	}
}

// Keep each closed handle observable after creating a second queue.
// Only one ring may be live at a time. A receive that removes the last
// pointer must transfer the payload before retiring its containing ring.
func TestChannelRingLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, elem, send, value, want string
		payloads                      uint64
	}{
		{"empty", "int", "", "v", "0 0", 0},
		{"scalar", "int", "c<-42", "v", "42 42", 0},
		{"pointer", "*int", "p:=new(42);c<-p", "*v", "42 42", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
const size = 1025
func drain(c <-chan %[1]s, done chan int) {
	sum := 0
	for v := range c { sum += %[2]s }
	done <- sum
}
func main() {
	done := make(chan int)
	c := make(chan %[1]s, size)
	old := c
	go drain(c, done)
	{ %[3]s }
	close(c)
	first := <-done
	c = make(chan %[1]s, size)
	go drain(c, done)
	{ %[3]s }
	close(c)
	second := <-done
	_, ok := <-old
	if !ok && cap(old)==size && len(old)==0 && cap(c)==size && len(c)==0 {
		println(first, second)
	}
}`, tc.elem, tc.value, tc.send))
			want := tc.want + "\n"
			checkProfiles(t, dir, want)
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				const ring = 1025 * ownershipabi.MailboxBytes
				var rings, payloads uint64
				stats, err := readLedger(pipe, want, func(g generation, v uint64) {
					switch {
					case g.size == ring:
						rings++
					case g.size == 8 && v == 42:
						payloads++
					default:
						t.Errorf("unexpected release %+v with value %d", g, v)
					}
				})
				if err != nil {
					return err
				}
				if rings != 2 || payloads != tc.payloads || stats.peakBytes >= 2*ring {
					return fmt.Errorf("rings %d, payloads %d, ledger %+v", rings, payloads, stats)
				}
				return nil
			})
		})
	}
}
