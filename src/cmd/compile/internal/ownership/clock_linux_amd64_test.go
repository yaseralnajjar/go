// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClockArithmetic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func check(a time.Time,d time.Duration) {
    b:=a.Add(d)
    println(b.Unix(), b.Nanosecond(), b.UnixMilli(), b.UnixMicro(), b.UnixNano(),
        b.Compare(a),b.Before(a),b.After(a),b.Equal(a),b.Sub(a).Nanoseconds(),a.Sub(b).Nanoseconds(),
        b.UTC().IsZero(), b.Local()==b, b.UTC()==b, b.UTC().Equal(b.Local()))
}
func instant(a time.Time) {
    check(a,0)
    check(a,-1)
    check(a,1)
    check(a,2*time.Second+7)
    check(a,-3*time.Second-11)
    check(a,-1<<63)
    check(a,1<<63-1)
}
func main(){
    var zero time.Time
    instant(zero)
    instant(time.Unix(-62135596800,0))
    instant(time.Unix(-1,1))
    instant(time.Unix(42,-2000000001))
    instant(time.UnixMilli(-1001))
    instant(time.UnixMicro(-1000001).UTC())
    instant(time.Unix(1<<63-1-62135596800,999999999))
    instant(time.Unix(-1<<63+3-62135596800+1<<64,0))
    println(zero.Sub(time.Unix(0,0)).Nanoseconds(),time.Unix(0,0).Sub(zero).Nanoseconds())
}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	want, err := testenv.Command(t, app).CombinedOutput()
	if err != nil || len(want) == 0 {
		t.Fatalf("ordinary clock arithmetic: %v %s", err, want)
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		got, err := testenv.Command(t, app).CombinedOutput()
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%v: %v\ngot %s\nwant %s", flags, err, got, want)
		}
	}
}

func TestClockDeadline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func worker(out chan int){
    start:=time.Now()
    end:=start.Add(time.Millisecond)
    time.Sleep(time.Until(end))
    now:=time.Now()
    if now.Before(end)||time.Until(end)>0||time.Since(start)<time.Millisecond ||
        end.Sub(start)!=time.Millisecond||start.Sub(end)!=-time.Millisecond ||
        !start.Equal(start.UTC())||start==start.Local()||start.Local()!=start.UTC().Local() ||
        !start.Add(1).After(start)||start.Add(0)!=start {
        out<-0
        return
    }
    out<-1
}
func main(){
    c:=make(chan int,32)
    for range 32{go worker(c)}
    sum:=0
    for range 32{sum+= <-c}
    println(sum)
}`)
	checkProfiles(t, dir, "32\n")
}

func TestClockWall(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){println(time.Now().UnixNano())}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	before := time.Now().UnixNano()
	out, err := testenv.Command(t, app).CombinedOutput()
	after := time.Now().UnixNano()
	stamp, parseErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || parseErr != nil || stamp < before || stamp > after {
		t.Fatalf("wall reading %q outside [%d,%d]: %v", out, before, after, err)
	}
	t.Run("failure", func(t *testing.T) {
		requireWorkerTrace(t)
		for _, when := range []string{"1", "2"} {
			cmd := testenv.Command(t, "strace", "-qq", "-o", filepath.Join(dir, "trace"), "-e", "inject=clock_gettime:error=EINVAL:when="+when, app)
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("clock %s: %v %q", when, err, out)
			}
		}
	})
}

func TestClockContract(t *testing.T) {
	const decl = "func readTime() (sec, nsec, mono int64)"
	for _, tc := range []struct{ name, pkg, file, before, after, want string }{
		{"body", "time", "ownership_linux_amd64.go", "//go:noescape\n" + decl, decl + " {return 1,2,3}", "invalid time.readTime declaration"},
		{"signature", "time", "ownership_linux_amd64.go", decl, "func readTime() (sec int64, nsec int, mono int64)", "invalid time.readTime declaration"},
		{"duplicate", "runtime", "ownership_timer_linux_amd64.go", "sec, nsec := ownershipWall()", "ownershipWall();sec, nsec := ownershipWall()", "unexpected timer operation runtime.ownershipWall"},
		{"wall", "runtime", "ownership_timer_linux_amd64.s", "XORL DI, DI", "MOVL $1, DI", "unsupported function runtime.ownershipWall"},
		{"monotonic", "runtime", "ownership_timer_linux_amd64.s", "IMULQ $1000000000, AX", "IMULQ $1000000, AX", "unsupported function runtime.ownershipClock"},
		{"sleep", "runtime", "ownership_timer_linux_amd64.s", "MOVL $1, SI", "MOVL $0, SI", "unsupported function runtime.ownershipClockSleep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func main(){time.Sleep(1);println(time.Now().Unix())}`)
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.before, tc.after})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// Model a backwards wall-clock step without changing the host clock.
// Keep the public operations and the packed representation under test.
func TestClockDiscontinuity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){
    a:=time.Sample(100,10)
    b:=time.Sample(99,15)
    println(a.Before(b), b.After(a), a.Compare(b), b.Sub(a).Nanoseconds())
    println(a.UTC().After(b), b.Local().Sub(a).Nanoseconds(), a.UTC()==a.Local())
    low:=time.Sample(0,-1<<63)
    high:=time.Sample(0,1<<63-1)
    println(low.Sub(high).Nanoseconds(), high.Sub(low).Nanoseconds())
    println(high.Add(1)==high.Local().Add(1),low.Add(-1)==low.Local().Add(-1))
    first:=time.Sample(-2682288000,0)
    last:=first.Add((1<<33-1)*time.Second)
    println(first!=first.Local(), first.Add(-1)==first.Local().Add(-1),
        last!=last.Local(),last.Add(time.Second)==last.Local().Add(time.Second))
}`)
	overlay := packageSourceOverlay(t, "time", "ownership_linux_amd64.go", [2]string{"// Now returns the current local time.", `
func Sample(sec,mono int64) Time {return monotonicTime(sec+unixToInternal,0,mono)}
`})
	const want = "true true -1 5\ntrue -1000000000 false\n-9223372036854775808 9223372036854775807\ntrue true\ntrue true true true\n"
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(got) != want {
			t.Fatalf("%v: %v %q", flags, err, got)
		}
	}
}
