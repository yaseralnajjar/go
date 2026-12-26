// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"io"
	"slices"
	"testing"
)

// Before first dispatch the private slot owns both payloads. After
// the first signal the worker owns them. After the second signal one
// has moved on to main and the other is still in the suspended frame.
func TestLaunchOwnerRetirement(t *testing.T) {
	for _, tc := range []struct{ name, wait string }{
		{"unstarted", ""},
		{"parked", "<-ready"},
		{"forwarded", "<-ready;x:=<-out;if *x!=19{return};<-ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func take(a,b *int,ready chan<- int,out chan<- *int){
    ready<-1
    out<-a
    ready<-2
    out<-b
}
func main(){
    ready:=make(chan int)
    out:=make(chan *int)
    a:=new(19)
    b:=new(23)
    go take(a,b,ready,out)
    `+tc.wait+`
    println("ok")
}`)
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				var mask uint64
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.size != 8 || v != 19 && v != 23 || mask&(1<<v) != 0 {
						t.Errorf("unexpected drop %+v with value %d", g, v)
					}
					mask |= 1 << v
				})
				if err != nil || stats.acquired != 2 || stats.released != 2 || mask != 1<<19|1<<23 {
					return fmt.Errorf("ledger %+v mask %#x: %v", stats, mask, err)
				}
				return nil
			})
		})
	}
}

// No part of the launch may commit until every argument has evaluated.
// The panicking constructor still owns its local cell. Earlier cells must
// unwind in main. A later constructor must not even allocate.
func TestLaunchArgumentRollback(t *testing.T) {
	for fail := range 3 {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			dir := setup(t)
			args := [3]uint64{19, 23, 31}
			args[fail] = 0
			write(t, dir, "main.go", fmt.Sprintf(`package main
//go:noinline
func cell(n int)*int{
    p:=new(n)
    if n==0 {panic(1)}
    return p
}
func work(a,b,c *int,done chan<- int){done<-*a+*b+*c}
func main(){
    defer func(){if recover()!=nil{println("ok")}}()
    done:=make(chan int)
    go work(cell(%d),cell(%d),cell(%d),done)
    println("wrong")
}
`, args[0], args[1], args[2]))
			checkProfiles(t, dir, "ok\n")
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				want := uint64(fail + 1)
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.id == 0 || g.id > want || g.size != 8 || args[g.id-1] != v {
						t.Errorf("argument generation %+v with value %d, want prefix of %v", g, v, args[:want])
					}
				})
				if err != nil || stats.acquired != want || stats.released != want || stats.peakObjects != want {
					return fmt.Errorf("failure at %d: ledger %+v: %v", fail, stats, err)
				}
				return nil
			})
		})
	}
}

// The four launches share an output channel. Each privately staged
// pointer adds a channel, so the last one also needs a queue outside
// the inline table. Match payloads by their contents, not arrival order.
func TestLaunchBatchLedger(t *testing.T) {
	benchmarkLedger(t, "launchbatch", func(pipe io.Reader) error {
		const width, rounds = 2048, 512
		const base = width * rounds * (rounds - 1) / 2
		var seen [4]bool
		var table, queue bool
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			switch {
			case g.id == 1 && g.size%5 == 0 && g.size > 5*ownershipabi.MailboxBytes:
				table = true
			case g.size == ownershipabi.MailboxBytes && !queue:
				queue = true
			case g.size == width*8 && v > base && v <= base+4*rounds && (v-base)%rounds == 0:
				i := (v-base)/rounds - 1
				if seen[i] {
					t.Errorf("released seed %d twice", i+1)
				}
				seen[i] = true
			default:
				t.Errorf("unexpected release %+v with value %d", g, v)
			}
		})
		if err != nil || stats.acquired != 6 || stats.released != 6 || !table || !queue || slices.Contains(seen[:], false) {
			return fmt.Errorf("ledger %+v, table %t, queue %t, payloads %v: %v", stats, table, queue, seen, err)
		}
		return nil
	})
}

// A private queue owns the slice until dispatch. The worker may move
// the same backing array into another channel. Only the last holder
// can free it, including when the worker is interrupted in the send.
func TestLaunchSliceLedger(t *testing.T) {
	for _, tc := range []struct {
		name, wait string
		first      uint64
	}{
		{"queued", "", 37},
		{"blocked", "<-ready", 41},
		{"delivered", "<-ready;y:=<-out;if len(y)!=1||cap(y)!=3||y[0]!=41{return};y[0]++", 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func work(x []int,ready chan<- int,out chan<- []int){
 x[0]+=4
 ready<-1
 out<-x
}
func main(){
 ready:=make(chan int)
 out:=make(chan []int)
 x:=make([]int,1,3)
 x[0]=37
 go work(x,ready,out)
 `+tc.wait+`
 println("ok")
}`)
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.size != 24 || v != tc.first {
						t.Errorf("released %+v with first word %d, want %d", g, v, tc.first)
					}
				})
				if err != nil || stats.acquired != 1 || stats.released != 1 || stats.resizes != 0 {
					return fmt.Errorf("slice transfer %+v: %v", stats, err)
				}
				return nil
			})
		})
	}
}

// The launch record holds a value, never a pointer into main or a
// queue that another iteration could claim. No worker allocation
// should escape a cancelled send or precede the first dispatch.
func TestLaunchSeedLedger(t *testing.T) {
	for _, tc := range []struct {
		name    string
		receive int
	}{
		{"unstarted", 0}, {"partial", 7}, {"all", 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			body := ""
			if tc.receive != 0 {
				body = fmt.Sprintf("for range %d{x:=<-out;if *x<1||*x>16{return}}", tc.receive)
			}
			write(t, dir, "main.go", `package main
func work(x *int,n int,out chan<- *int){
 if *x!=n{println("wrong")}
 *x++
 out<-x
}
func main(){
 out:=make(chan *int,2)
 for i:=range 16{go work(new(i),i,out)}
 `+body+`
 println("ok")
}`)
			if tc.receive == 0 {
				checkNoAllocations(t, dir, []byte("ok\n"))
				return
			}
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				var seen [16]bool
				stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
					if g.size != 8 || v < 1 || v > 16 || seen[v-1] {
						t.Errorf("unexpected release %+v with value %d", g, v)
						return
					}
					seen[v-1] = true
				})
				if err != nil || stats.acquired != stats.released || stats.acquired < uint64(tc.receive) || stats.acquired > 16 {
					return fmt.Errorf("received %d: ledger %+v, retired %v: %v", tc.receive, stats, seen, err)
				}
				return nil
			})
		})
	}
}

// Each worker sends a 257-word histogram. Its private job number and
// the launch records should require no separately owned allocation.
func TestLaunchHistogramLedger(t *testing.T) {
	benchmarkLedger(t, "seedhist", func(pipe io.Reader) error {
		var seen [64]bool
		stats, err := readLedger(pipe, "ok\n", func(g generation, id uint64) {
			if g.size != 257*8 || id >= uint64(len(seen)) || seen[id] {
				t.Errorf("unexpected histogram %+v for job %d", g, id)
				return
			}
			seen[id] = true
		})
		if err != nil || stats.acquired != 64 || stats.released != 64 || slices.Contains(seen[:], false) {
			return fmt.Errorf("histogram ledger %+v, jobs %v: %v", stats, seen, err)
		}
		return nil
	})
}

// An immutable owner can be passed by value through an alias or
// alongside an explicit argument. A write in the task instead requires
// transfer. The argument must see the value before that write, and the
// task must release exactly one allocation containing the final value.
func TestTaskOwnerTransfer(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       int
		retired    []uint64
	}{
		{"alias", `p:=new(21);q:=p;wg.Go(func(){count.Add(int64(*q))});wg.Wait()`, 21, nil},
		{"pointer argument", `p:=new(21);wg.Add(1);go func(x int){defer wg.Done();count.Add(int64(*p+x))}(*p);wg.Wait()`, 42, nil},
		{"mutable alias", `p:=new(21);q:=p;wg.Go(func(){*q++;count.Add(int64(*q))});wg.Wait()`, 22, []uint64{22}},
		{"mutable argument", `p:=new(21);wg.Add(1);go func(x int){defer wg.Done();*p++;count.Add(int64(*p+x))}(*p);wg.Wait()`, 43, []uint64{22}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+fmt.Sprintf(`;if count.Load()==%d{println("ok")}}`, tc.want))
			if tc.retired == nil {
				checkProfiles(t, dir, "ok\n")
				checkNoAllocations(t, dir, []byte("ok\n"))
			} else {
				checkReplacementLedger(t, dir, 8, tc.retired, 1)
			}
		})
	}
}
