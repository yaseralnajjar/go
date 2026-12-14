// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// Cross the physical worker bound, the old uint8 ID boundary, and
// the wrap point of the local run queue. The indexed results use both
// scalar words and owned pointers. The second group also wakes workers
// on helper threads before completing on the scheduling thread.
func TestJoinedWorkerReuse(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"full sets", strings.Repeat(`
 for i:=range 64{wg.Go(func(){count.Add(int64(i+1))})}
 wg.Wait()
`, 8) + `if count.Load()==8*2080{println("ok")}`},
		{"auxiliary", `
 for range 64{wg.Go(func(){count.Add(1)})}
 wg.Wait()
 for i:=range 8{wg.Go(func(){n:=i;for range 1<<20{n++};count.Add(int64(n))})}
 wg.Wait()
 for range 64{wg.Go(func(){count.Add(2)})}
 wg.Wait()
 if count.Load()==64+8*(1<<20)+28+128{println("ok")}`},
		{"results", `
 var a [64]int
 for i:=range 64{wg.Go(func(){a[i]=i+1})}
 wg.Wait()
 var b [64]int32
 for i:=range 64{wg.Go(func(){b[i]=int32(i+2)})}
 wg.Wait()
 for i:=range 64{if a[i]!=i+1||b[i]!=int32(i+2){return}}
 println("ok")`},
		{"overlapping joined", `
 var other sync.WaitGroup
 for range 32{wg.Go(func(){count.Add(1)})}
 for range 32{other.Go(func(){count.Add(2)})}
 wg.Wait()
 other.Wait()
 for range 64{wg.Go(func(){count.Add(3)})}
 wg.Wait()
 if count.Load()==288{println("ok")}`},
		{"direct tail", `
 for range 64{wg.Go(func(){count.Add(1)})}
 wg.Wait()
 ch:=make(chan int,3)
 for i:=range 64{go func(){ch<-i}()}
 for range 64{v:=<-ch;count.Add(int64(v))}
 if count.Load()==2080{println("ok")}`},
		{"many sites", strings.Repeat("wg.Go(add);wg.Wait();", 70) + `if count.Load()==2940{println("ok")}`},
		{"variable gaps", `n:=int(count.Load())+3;if n>64{return};` + strings.Repeat("for i:=range n{wg.Go(func(){count.Add(int64(i+1))})};wg.Wait();", 6) + `if count.Load()==36{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestUnjoinedWorkerLimit(t *testing.T) {
	for _, start := range []string{
		"var other sync.WaitGroup;other.Go(add)",
		"ch:=make(chan int);go func(){<-ch}()",
	} {
		t.Run(start, func(t *testing.T) {
			dir := setup(t)
			end := ""
			if strings.Contains(start, "other") {
				end = "other.Wait()"
			}
			write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
 %s
 for range 63{wg.Go(add)}
 wg.Wait()
 for range 64{wg.Go(add)}
 wg.Wait()
 %s
}`, start, end))
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "too many direct worker spawns") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection of live workers: %v %s", err, out)
			}
		})
	}
}
