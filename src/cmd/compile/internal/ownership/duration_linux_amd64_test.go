// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDurationStream(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile("testdata/compat/timeouts.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	cases := []string{
		"", "0", "+0", "-0", "0.0", ".", "3", "1.", "1.s", ".ms", "-.5µs", "1μs", "0.1ns",
		"1us", "+2h45m0.1s", "1s-2s", "1s2.3ms4ns", "1e3s", "1h2d", " 1s", "1\x00", "1\xff", "1\uFFFD",
		"9223372036854775807ns", "9223372036854775808ns", "-9223372036854775809ns",
		"2562047h47m16.854775807s", "-2562047h47m16.854775808s", "2562047h47m16.854775808s",
		"0." + strings.Repeat("9", 1024) + "h", strings.Repeat("1ms", 512), strings.Repeat("9", 256) + "us",
		"1" + strings.Repeat("µ", 512), "2m",
	}
	var want bytes.Buffer
	for _, s := range cases {
		d, err := time.ParseDuration(s)
		fmt.Fprintf(&want, "{\"Timeout\":%d,\"Valid\":%t}\n", d, err == nil)
	}
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdin = strings.NewReader(strings.Join(cases, "\n"))
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Equal(out, want.Bytes()) {
			t.Fatalf("run %v: %v\ngot %s\nwant %s", flags, err, out, want.Bytes())
		}
	}
}

func TestDurationRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){
 for range 512{
  d,err:=time.ParseDuration("1.5ms")
  _,bad:=time.ParseDuration("1π")
  if d!=1500000 || err!=nil || bad==nil{return}
 }
 println("ok")
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "ok\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		t.Logf("duration parsing: %+v", stats)
		if stats.acquired < 512 || stats.acquired != stats.released || stats.peakObjects > 3 || stats.peakBytes > 64 {
			return fmt.Errorf("unexpected duration lifetime: %+v", stats)
		}
		return nil
	})
}

func TestDurationMessage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){_,err:=time.ParseDuration("1x");if err!=nil{println(err.Error())}}`)
	rejectProfilesWith(t, dir, "presence-only error")
}

// Exercise the parsed value at the timer boundary. A context canceled
// explicitly must remain distinguishable from one whose deadline fired.
func TestDurationContext(t *testing.T) {
	for _, tc := range []struct{ name, value, action string }{
		{"cancel", "35s", "cancel();<-ctx.Done();println(ctx.Err()==context.Canceled)"},
		{"deadline", "2.5ms", "<-ctx.Done();println(ctx.Err()==context.DeadlineExceeded);cancel()"},
		{"expired", "-1s", "<-ctx.Done();println(ctx.Err()==context.DeadlineExceeded);cancel()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("context";"time")
func main(){
 d,err:=time.ParseDuration("`+tc.value+`")
 if err!=nil{return}
 ctx,cancel:=context.WithTimeout(context.Background(),d)
 `+tc.action+`
}`)
			checkProfiles(t, dir, "true\n")
		})
	}
}
