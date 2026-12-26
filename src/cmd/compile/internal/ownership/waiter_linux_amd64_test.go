// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestChannelWaiter(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unbuffered", `c:=make(chan int)
 for i:=range 9{wg.Go(func(){c<-i})}
 go func(){wg.Wait();close(c)}()
 sum:=0
 for v:=range c{sum+=v}
 if sum!=36{return}`},
		{"registered", `c:=make(chan int,1)
 wg.Add(3)
 for i:=range 3{go func(){defer wg.Done();c<-i}()}
 go func(){wg.Wait();defer close(c);c<-39}()
 n,sum:=0,0
 for v:=range c{n++;sum+=v;if n==4&&v!=39{return}}
 if n!=4||sum!=42{return}`},
		{"two groups", `var first sync.WaitGroup
 c:=make(chan int,1)
 first.Go(func(){c<-40})
 first.Wait()
 wg.Go(func(){c<-2})
 go func(){wg.Wait();close(c)}()
 if <-c!=40||<-c!=2{return}
 for range c{return}`},
		{"two channels", `c,d:=make(chan int),make(chan int,1)
 wg.Go(func(){c<-40})
 wg.Go(func(){d<-2})
 go func(){wg.Wait();close(c);close(d)}()
 s:=0
 for v:=range c{s+=v}
 for v:=range d{s+=v}
 if s!=42{return}`},
		{"independent", `var other sync.WaitGroup
 a,b:=make(chan int),make(chan int)
 wg.Go(func(){a<-40})
 other.Go(func(){b<-2})
 go func(){wg.Wait();close(a)}()
 go func(){other.Wait();close(b)}()
 s:=0
 for v:=range a{s+=v}
 for v:=range b{s+=v}
 if s!=42{return}`},
		{"notification", `c,d:=make(chan int),make(chan int)
 wg.Go(func(){c<-40})
 go func(){wg.Wait();d<-2}()
 if <-c+<-d!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){var wg sync.WaitGroup
`+tc.body+`
println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelWaiterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"main closes", `go func(){wg.Wait()}();close(c)`},
		{"another closer", `go func(){wg.Wait()}();go func(){close(c)}()`},
		{"other group", `var b sync.WaitGroup;b.Go(func(){c<-2});go func(){wg.Wait();close(c)}();b.Wait()`},
		{"different waiters", `var b sync.WaitGroup;b.Go(func(){c<-2});go func(){b.Wait()}();go func(){wg.Wait();close(c)}()`},
		{"other sender", `go func(){c<-2}();go func(){wg.Wait();close(c)}()`},
		{"late send", `go func(){wg.Wait();close(c)}();c<-2`},
		{"after close", `go func(){wg.Wait();close(c);c<-2}()`},
		{"early close", `go func(){close(c);wg.Wait()}()`},
		{"conditional", `go func(){if len(c)>0{wg.Wait()};close(c)}()`},
		{"deferred wait", `go func(){defer wg.Wait();close(c)}()`},
		{"second wait", `go func(){wg.Wait();close(c)}();wg.Wait()`},
		{"two workers", `go func(){wg.Wait();close(c)}();go func(){wg.Wait()}()`},
		{"repeated wait", `go func(){wg.Wait();wg.Wait();close(c)}()`},
		{"reused group", `go func(){wg.Wait();close(c)}();wg.Go(func(){});wg.Wait()`},
		{"unmatched", `wg.Add(1);go func(){wg.Wait();close(c)}()`},
		{"double close", `go func(){wg.Wait();close(c)}();close(c)`},
		{"later select", `go func(){wg.Wait();close(c)}();select{case c<-2:default:}`},
		{"loop", `for range 2{go func(){wg.Wait();close(c)}()}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){var wg sync.WaitGroup
c:=make(chan int,2)
wg.Go(func(){c<-1})
`+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestChannelWaiterLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
 var wg sync.WaitGroup
 out:=make(chan *int,3)
 for i:=range 4{
  wg.Go(func(){
   for j:=range 4096{
    p:=new(4096*i+j+1)
    out<-p
   }
  })
 }
 go func(){wg.Wait();close(out)}()
 n,sum:=0,0
 for p:=range out{n++;sum+=*p}
 if n==16384&&sum==n*(n+1)/2{println("ok")}
}`)
	checkWaiterStream(t, dir)
}

func TestChannelWaiterGroupsLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
 var a,b sync.WaitGroup
 out:=make(chan *int,3)
 for i:=range 2{
  a.Go(func(){
   for j:=range 4096{
    p:=new(4096*i+j+1)
    out<-p
   }
  })
 }
 for i:=range 2{
  b.Go(func(){
   for j:=range 4096{
    p:=new(8192+4096*i+j+1)
    out<-p
   }
  })
 }
 go func(){b.Wait();a.Wait();close(out)}()
 n,sum:=0,0
 for p:=range out{n++;sum+=*p}
 if n==16384&&sum==n*(n+1)/2{println("ok")}
}`)
	checkWaiterStream(t, dir)
}

func TestChannelWaiterRangesLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func size(n int)int{return n}
func main(){
 var a,b sync.WaitGroup
 n,m:=size(1),size(3)
 if n<0||n>4{return}
 if m<0||m>4{return}
 out:=make(chan *int,3)
 for i:=range n{
  a.Go(func(){
   for j:=range 4096{p:=new(4096*i+j+1);out<-p}
  })
 }
 for i:=range m{
  b.Add(1)
  go func(){
   defer b.Done()
   for j:=range 4096{p:=new(4096*(n+i)+j+1);out<-p}
  }()
 }
 go func(){b.Wait();a.Wait();close(out)}()
 count,sum:=0,0
 for p:=range out{count++;sum+=*p}
 if count==16384&&sum==count*(count+1)/2{println("ok")}
}`)
	checkWaiterStream(t, dir)
}

// The queue, not the capture record or a retired worker's stack,
// retains the previous generation. Always leave one group buffered.
func TestCycleChannelLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
 var wg sync.WaitGroup
 q:=make(chan *int,6)
 total:=0
 for r:=range 8192{
  for i:=range 2{wg.Go(func(){p:=new(2*r+i+1);q<-p})}
  wg.Wait()
  if r>0{for range 2{p:=<-q;total+=*p}}
 }
 close(q)
 for p:=range q{total+=*p}
 if total==16384*16385/2{println("ok")}
}`)
	checkWaiterStream(t, dir)
}

// Shutdown must reclaim messages held across joins, including the
// last generation's payload when the parent leaves without a drain.
func TestCycleChannelExit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
 var wg sync.WaitGroup
 q:=make(chan *int,5)
 for i:=range 10{
  wg.Go(func(){p:=new(i);q<-p})
  wg.Wait()
  if i==4{println("ok");return}
 }
}`)
	checkProfiles(t, dir, "ok\n")
	checkFiveMessages(t, dir, 8)
}

func checkWaiterStream(t *testing.T, dir string) {
	t.Helper()
	checkProfiles(t, dir, "ok\n")
	checkLedgerOverlay(t, dir, runtimeLedger(t, true), func(input io.Reader) error {
		moves := newChannelMoves(8)
		const count = 4 * 4096
		var seen [count + 1]bool
		stats, err := readLifetimeEvents(input, "ok\n", func(g generation, v uint64) {
			if v == 0 || v > count || seen[v] {
				if !t.Failed() {
					t.Errorf("generation %d retired with out-of-range or duplicate value %d", g.id, v)
				}
				return
			}
			seen[v] = true
		}, moves)
		if err != nil {
			return err
		}
		if stats.acquired != count || stats.peakObjects > 4+3+1 {
			return fmt.Errorf("unexpected stream ledger %+v", stats)
		}
		return moves.check(count)
	})
}

// Shutdown interrupts both the fifth send and the wait. The waiter
// cannot reach user code after its cancelled receive.
func TestChannelWaiterCancel(t *testing.T) {
	for _, tc := range []struct{ name, start, before, after string }{
		{"single", "", "", ""},
		{"first", "var other sync.WaitGroup;other.Go(func(){})", "", "other.Wait();"},
		{"second", "var other sync.WaitGroup;other.Go(func(){})", "other.Wait();", ""},
		{"bounded", "var other sync.WaitGroup;n:=size();if n<0||n>3{return};for range n{other.Go(func(){})}", "other.Wait();", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func size()int{return 2}
func main(){
 var wg sync.WaitGroup
 out:=make(chan *int,4)
 ready:=make(chan int)
 `+tc.start+`
 wg.Go(func(){
  for i:=range 4{p:=new(i);out<-p}
  p:=new(4)
  ready<-1
  out<-p
 })
 go func(){`+tc.before+`wg.Wait();`+tc.after+`close(out);println("unexpected completion")}()
 if <-ready==1{println("ok")}
}`)
			checkFiveMessages(t, dir, 8)
		})
	}
}

func TestChannelWaiterCount(t *testing.T) {
	for _, test := range []struct{ name, launch string }{
		{"tree", `for i:=range n{wg.Go(func(){wg.Go(func(){out<-i+1})})}`},
		{"go", `for i:=range n{wg.Go(func(){out<-i+1})}`},
		{"add", `wg.Add(n);for i:=range n{go func(){defer wg.Done();out<-i+1}()}`},
		{"individual", `for i:=range n{wg.Add(1);go func(){defer wg.Done();out<-i+1}()}`},
	} {
		for _, n := range []int{0, 1, 65, 129} {
			t.Run(fmt.Sprintf("%s/%d", test.name, n), func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "main.go", fmt.Sprintf(`package main
import "sync"
//go:noinline
func size()int{return %d}
func main(){
 var wg sync.WaitGroup
 n:=size()
 if n<0||n>129{return}
 out:=make(chan int)
 %s
 go func(){wg.Wait();out<-n;close(out)}()
 sum,count:=0,0
 for v:=range out{sum+=v;count++}
 if count==n+1&&sum==n+n*(n+1)/2{println("ok")}
}`, n, test.launch))
				checkProfiles(t, dir, "ok\n")
			})
		}
	}
}

func TestChannelWaiterSums(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		count, sum int
	}{
		{"extra launch", `if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};wg.Go(func(){out<-1});go func(){wg.Wait();close(out)}()`, 3, 2},
		{"extra registration", `if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};wg.Add(1);go func(){defer wg.Done();out<-1}();go func(){wg.Wait();close(out)}()`, 3, 2},
		{"second range", `if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};for i:=range n{wg.Go(func(){out<-i})};go func(){wg.Wait();close(out)}()`, 4, 2},
		{"distinct inputs", `
 m:=size()+1
 if n>8||m>8{return}
 for i:=range n{wg.Go(func(){out<-i})}
 for i:=range m{wg.Go(func(){wg.Go(func(){out<-i+1})})}
 go func(){wg.Wait();out<-m+n;close(out)}()
`, 6, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "sync"
//go:noinline
func size()int{return 2}
func main(){
 var wg sync.WaitGroup
 n:=size()
 out:=make(chan int)
 %s
 count,sum:=0,0
 for x:=range out{count++;sum+=x}
 if count==%d&&sum==%d{println("ok")}
}`, tc.body, tc.count, tc.sum))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelWaiterCountReject(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"reassign", `if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};go func(){wg.Wait();close(out)}();n=1`},
		{"reassign in worker", `if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};go func(){wg.Wait();n=1;close(out)}()`},
		{"unbounded", `for i:=range n{wg.Go(func(){out<-i})};go func(){wg.Wait();close(out)}()`},
		{"negative add", `if n>129{return};wg.Add(n);for i:=range n{go func(){defer wg.Done();out<-i}()};go func(){wg.Wait();close(out)}()`},
		{"wrong count", `if n<0||n>129{return};wg.Add(n);for i:=range 129{go func(){defer wg.Done();out<-i}()};go func(){wg.Wait();close(out)}()`},
		{"second count reassigned", `m:=size();if n>8||m>8{return};for range n{wg.Go(func(){out<-1})};for range m{wg.Go(func(){out<-1})};go func(){wg.Wait();close(out)}();m++`},
		{"wrong waiter", `var b sync.WaitGroup;if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};go func(){b.Wait();close(out)}();wg.Wait()`},
		{"concurrent", `if n<0||n>129{return};for i:=range n{wg.Go(func(){out<-i})};go func(){wg.Wait()}();close(out)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func size()int{return 2}
func main(){
 var wg sync.WaitGroup
 n:=size()
 out:=make(chan int)
 `+test.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestChannelWaiterGroups(t *testing.T) {
	for _, tc := range []struct {
		name, waits string
	}{
		{"forward", "a.Wait(); b.Wait(); c.Wait()"},
		{"reverse", "c.Wait(); b.Wait(); a.Wait()"},
		{"interleaved", "b.Wait(); c.Wait(); a.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func size() int { return 3 }
func main(){
 var a,b,c sync.WaitGroup
 n:=size()
 if n<0||n>7{return}
 out:=make(chan *int)
 a.Go(func(){out<-new(1)})
 b.Add(1)
 go func(){defer b.Done();out<-new(2)}()
 for i:=range n { c.Go(func(){out<-new(3+i)}) }
 go func(){`+tc.waits+`;close(out)}()
 sum:=0
 for p:=range out{sum+=*p}
 if sum==15{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelWaiterGroupsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"different waiters", "go func(){a.Wait();b.Wait();close(out)}();go func(){c.Wait()}()"},
		{"early close", "go func(){a.Wait();close(out);b.Wait();c.Wait()}()"},
		{"extra wait", "go func(){a.Wait();b.Wait();c.Wait();b.Wait();close(out)}()"},
		{"duplicate phase", "go func(){a.Wait();b.Wait();a.Wait();close(out)}();c.Wait()"},
		{"late producer", "go func(){a.Wait();b.Wait();c.Wait();close(out)}();c.Go(func(){out<-4})"},
		{"unmatched add", "c.Add(1);go func(){a.Wait();b.Wait();c.Wait();close(out)}()"},
		{"unrelated sender", "go func(){out<-4}();go func(){a.Wait();b.Wait();c.Wait();close(out)}()"},
		{"main closes", "go func(){a.Wait();b.Wait();c.Wait()}();close(out)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){
 var a,b,c sync.WaitGroup
 out:=make(chan int,4)
 a.Go(func(){out<-1})
 b.Go(func(){out<-2})
 c.Go(func(){out<-3})
 `+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

// The two counts have the same type and capacity bound. Replaying
// either bound or swapping the counts can strand the closer.
func TestChannelWaiterRanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n, m  int
		waits string
	}{
		{"empty", 0, 0, "a.Wait(); b.Wait()"},
		{"left empty", 0, 7, "b.Wait(); a.Wait()"},
		{"right empty", 7, 0, "a.Wait(); b.Wait()"},
		{"forward", 3, 7, "a.Wait(); b.Wait()"},
		{"reverse", 7, 3, "b.Wait(); a.Wait()"},
		{"overlap", 65, 66, "b.Wait(); a.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "sync"
//go:noinline
func size(n int)int{return n}
func main(){
 var a,b sync.WaitGroup
 n,m:=size(%d),size(%d)
 if n<0||n>66{return}
 if m<0||m>66{return}
 out:=make(chan *int)
 for i:=range n{a.Go(func(){out<-new(i+1)})}
 b.Add(m)
 for i:=range m{go func(){defer b.Done();out<-new(n+i+1)}()}
 go func(){%s;close(out)}()
 sum,count:=0,0
 for p:=range out{sum+=*p;count++}
 if count==n+m&&sum==count*(count+1)/2{println("ok")}
}`, tc.n, tc.m, tc.waits))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelWaiterAfterPrint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func size()int{return 2}
func main(){
 var wg sync.WaitGroup
 n:=size()
 out:=make(chan int)
 if n<0||n>129{return}
 for i:=range n{wg.Go(func(){out<-i})}
 println(n)
 go func(){wg.Wait();close(out)}()
 sum:=0
 for x:=range out{sum+=x}
 if sum==1{println("ok")}
}`)
	checkProfiles(t, dir, "2\nok\n")
}

// Main can return while both a root and its independent waiter are
// parked. A cancelled root must release its owners without sending.
func TestCancelTreeJoin(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync";"time")
func main(){
 var wg sync.WaitGroup
 ready:=make(chan int)
 blocked:=make(chan int)
 wg.Go(func(){
  if len(ready)==0{
   wg.Go(func(){ready<-1; <-blocked})
  }
 })
 go func(){wg.Wait();println("unexpected completion")}()
 <-ready
 time.Sleep(time.Millisecond)
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}
