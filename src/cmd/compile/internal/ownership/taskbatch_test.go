// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"context"
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTaskBatch(t *testing.T) {
	for _, n := range []int{65, 127, 128, 129, 255, 256, 257, 1025} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
	const n=%d
	for i:=range n {wg.Go(func(){count.Add(int64(i)+1)})}
	wg.Wait()
	if count.Load()!=n*(n+1)/2{return}
	wg.Go(add)
	wg.Wait()
	if count.Load()==n*(n+1)/2+42{println("ok")}
}`, n))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestTaskBatchResults(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"finite range", `for i:=range 65{wg.Go(func(){for range i{count.Add(1)}})};wg.Wait();if count.Load()!=65*32{return}`},
		{"packed", `var x [129]int32;for i:=range 129{wg.Go(func(){x[i]=int32(1-i)})};wg.Wait();for i,v:=range x{if v!=int32(1-i){return}}`},
		{"message", `x:=make([]int,193);wg.Add(193);for i:=range x{go func(){defer wg.Done();x[i]=i+3}()};wg.Wait();for i,v:=range x{if v!=i+3{return}}`},
		{"in place", `var x [256]int;for i:=range x{x[i]=13*i};for i,v:=range x{wg.Go(func(){x[i]=v+i})};wg.Wait();for i,v:=range x{if v!=14*i{return}}`},
		{"no key", `for range 129{wg.Go(add)};wg.Wait();if count.Load()!=129*42{return}`},
		{"explicit", `for range 193{wg.Add(1);go func(){defer wg.Done();count.Add(1)}()};wg.Wait();if count.Load()!=193{return}`},
		{"variable", `count.Store(130);n:=int(count.Load());if n>256{return};var x [256]int;for i:=range n{wg.Go(func(){x[i]=i+1})};wg.Wait();for i,v:=range x{if i<n && v!=i+1||i>=n && v!=0{return}}`},
		{"unsigned", `count.Store(191);n:=uint8(count.Load());for i:=range n{wg.Go(func(){count.Add(int64(i))})};wg.Wait();if count.Load()!=191*192/2{return}`},
		{"negative", `count.Store(-1);n:=int(count.Load());if n>300{return};for range n{wg.Go(add)};wg.Wait();if count.Load()!=-1{return}`},
		{"explicit variable", `count.Store(132);n:=int(count.Load());if n<0||n>132{return};wg.Add(n);for range n{go func(){defer wg.Done();count.Add(1)}()};wg.Wait();if count.Load()!=264{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// A worker in the first batch waits for the first worker beyond the
// inline directory. An early drain or a missed poll would deadlock.
func TestTaskBatchDependency(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"repeated spin", `for range 4{count.Store(0);for i:=range 65{wg.Go(func(){if i==0{for count.Load()==0{}}else if i==64{count.Store(1)}})};wg.Wait()}`},
		{"atomic spin", `for i:=range 65{wg.Go(func(){if i==0{for count.Load()==0{}}else if i==64{count.Store(1)}})};wg.Wait()`},
		{"helper spin", `for i:=range 65{wg.Go(func(){if i==0{spin()}else if i==64{count.Store(1)}})};wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+`;println(count.Load())}
func spin(){for count.Load()==0{}}`)
			for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				if flags != nil {
					checkLoopPoll(t, dir, true)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
				cancel()
				if err != nil || string(out) != "1\n" {
					t.Fatalf("%v: %v %q", flags, err, out)
				}
			}
		})
	}
}

func TestTaskBatchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"recursive spin", `for i:=range 65{wg.Go(func(){if i==0{again()}else if i==64{count.Store(1)}})};wg.Wait()`},
		{"ordinary worker", `go add();for range 128{wg.Go(add)};wg.Wait()`},
		{"short result", `var a [64]int;for i:=range 65{wg.Go(func(){a[i]=i})};wg.Wait()`},
		{"short add", `wg.Add(64);for range 65{go func(){defer wg.Done();count.Add(1)}()};wg.Wait()`},
		{"long add", `wg.Add(66);for range 65{go func(){defer wg.Done();count.Add(1)}()};wg.Wait()`},
		{"index address", `next:=func(p *int)int{*p=1;return *p};wg.Add(65);for i:=range 65{go func(n int){defer wg.Done();count.Add(int64(n))}(next(&i))};wg.Wait()`},
		{"argument call", `wg.Add(65);for range 65{go func(n int64){defer wg.Done();count.Add(n)}(count.Load())};wg.Wait()`},
		{"changed index", `for i:=range 65{wg.Go(func(){i++;count.Add(int64(i))})};wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}\nfunc again(){if count.Load()==0{again()}}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestTaskBatchBoundary(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65, 127, 128, 129} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
    count.Store(%d)
    n:=int(count.Load())
    if n<0||n>129{return}
    wg.Add(n)
    for i:=range n{go func(){defer wg.Done();count.Add(int64(i))}()}
    wg.Wait()
    if count.Load()==int64(n*(n+1)/2){println("ok")}
}`, n))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// Communication may cross the inline batch boundary in either direction.
// The parent must launch every task before waiting for any completion.
func TestLargeJoinedWorkers(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", `var other sync.WaitGroup;other.Go(add);for range 65{wg.Go(add)};wg.Wait();other.Wait();if count.Load()==66*42{println("pass")}`},
		{"overlap with direct", `c:=make(chan int);go func(){c<-4}();for range 129{wg.Go(add)};wg.Wait();if count.Load()==129*42&&<-c==4{println("pass")}`},
		{"overlap with range", `c:=make(chan int);for range 65{go func(){c<-1}()};for range 129{wg.Go(add)};wg.Wait();total:=0;for range 65{total+=<-c};if count.Load()==129*42&&total==65{println("pass")}`},
		{"multiple sites", `var a [65]int;wg.Go(add);for range a{wg.Go(add)};wg.Wait();if count.Load()==66*42{println("pass")}`},
		{"channel", `c:=make(chan int,65);for range 65{wg.Go(func(){c<-1})};wg.Wait();if len(c)==65{println("pass")}`},
		{"dependent", `c:=make(chan int);for i:=range 65{wg.Go(func(){if i==64{c<-1}else if i==0{<-c}})};wg.Wait();println("pass")`},
		{"reverse", `c:=make(chan int);for i:=range 513{wg.Go(func(){if i==0{c<-1}else if i==512{<-c}})};wg.Wait();println("pass")`},
		{"variable", `n:=int(count.Load())+129;if n<1||n>1000{return};c:=make(chan int);for i:=range n{wg.Go(func(){if i==128{c<-42}else if i==0{x:=<-c;count.Add(int64(x))}})};wg.Wait();if count.Load()==42{println("pass")}`},
		{"late wait", `for range 65{wg.Go(add)};count.Add(1);wg.Wait();if count.Load()==65*42+1{println("pass")}`},
		{"extra launch", `wg.Go(add);for range 65{wg.Go(add)};wg.Wait();if count.Load()==66*42{println("pass")}`},
		{"done", `c:=make(chan int);wg.Add(129);for i:=range 129{go func(){defer wg.Done();if i==0{c<-42}else if i==128{x:=<-c;count.Add(int64(x))}}()};wg.Wait();if count.Load()==42{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}
