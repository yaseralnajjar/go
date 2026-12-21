// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The first message is nil, the next is empty but non-nil, and each
// subsequent allocation has a different size. A drained channel also
// returns nil. Only an interrupted wait takes the cancellation edge.
func TestSliceMessageHeaders(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Make(n int) []uint32{
 if n<0{return nil}
 size:=min(max(n,0),16384)
 b:=make([]uint32,size)
 for i:=range b{b[i]=uint32(i)}
 return b
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func produce(c chan<- []uint32){
 defer close(c)
 for i:=range 7{
  b:=leaf.Make((i-1)*3000)
  c<-b
 }
}
func main(){
 c:=make(chan []uint32,3)
 go produce(c)
 for i:=range 8{
  b:=<-c
  if i==0||i==7{if b!=nil{return};continue}
  if b==nil||len(b)!=(i-1)*3000{return}
  for j,x:=range b{if x!=uint32(j){return}}
 }
 println("ok")
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		var messages int
		stats, err := readLedger(pipe, "ok\n", func(g generation, _ uint64) {
			if g.size == 32 {
				messages++
			}
		})
		if err != nil {
			return err
		}
		if messages != 7 || stats.acquired != stats.released {
			return fmt.Errorf("%d messages, allocations %+v", messages, stats)
		}
		return nil
	})
}

// The first worker grows the original array, then the second forwards
// it without touching the bytes. This also exercises queued sends and
// the change of allocation size when append has to grow on the receiver.
func TestSliceMessagePipeline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func grow(in <-chan []byte,out chan<- []byte) {
 for range 12{
  b:=<-in
  b=append(b,42)
  out<-b
 }
}
func forward(in <-chan []byte,out chan<- []byte) {
 for range 12{
  b:=<-in
  out<-b
 }
}
func main() {
 in:=make(chan []byte,3)
 mid:=make(chan []byte)
 out:=make(chan []byte,2)
 go grow(in,mid)
 go forward(mid,out)
 for i:=range 12 {
  var b []byte
  for j:=range i*8001 {b=append(b,byte(j))}
  in<-b
  a:=<-out
  if len(a)!=i*8001+1{return}
  for j,x:=range a {
   if j==i*8001 {if x!=42{return}} else if x!=byte(j){return}
  }
 }
 println("ok")
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(generation, uint64) {})
		if err == nil && (stats.acquired != stats.released || stats.acquired < 36) {
			t.Errorf("pipeline allocations %+v", stats)
		}
		return err
	})
}

// Leave two messages in the queue and park a third sender. Every
// backing array and descriptor must be released exactly once.
func TestSliceMessageShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func produce(c chan<- []byte, ready chan<- int) {
 for i:=range 3{
  size:=8193+i
  b:=make([]byte,size)
  if i==2{ready<-len(c)}
  c<-b
 }
 println("unexpected")
}
func main(){
 c:=make(chan []byte,2)
 ready:=make(chan int)
 go produce(c,ready)
 n:=<-ready
 time.Sleep(time.Millisecond)
 println(n)
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		drops := map[uint64]int{}
		_, err := readLedger(pipe, "2\n", func(g generation, _ uint64) { drops[g.size]++ })
		if err != nil {
			return err
		}
		if drops[32] != 3 || drops[8193] != 1 || drops[8194] != 1 || drops[8195] != 1 {
			return fmt.Errorf("shutdown releases: %v", drops)
		}
		return nil
	})
}

func TestSliceMessageReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"use after send", "c<-b;println(len(b))"},
		{"repeat", "c<-b;c<-b"},
		{"retained view", "v:=b[:];c<-b;println(len(v))"},
		{"send borrowed view", "v:=b[:];c<-v"},
		{"deferred read", "defer show(b);c<-b"},
		{"active iteration", "for range b{c<-b}"},
		{"unmatched branch", "if n>0{c<-b};println(len(b))"},
		{"select arm", "select{case c<-b: default:}"},
		{"reslice", "b=b[1:];c<-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func show(b []byte){println(len(b))}
func send(c chan<- []byte,n int){
 var b []byte
 for i:=range n {b=append(b,byte(i))}
 `+tc.body+`
}
func main(){c:=make(chan []byte);go send(c,3);a:=<-c;show(a)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStreamCompare(t *testing.T) {
	dir := streamProgram(t, "streamcmp")
	block := strings.Repeat("a\x00\xff\n", 100000)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ a, b, want string }{
			{"", "", "equal\n"},
			{"a", "a\n", "byte 2 line 1\n"},
			{"a\nb", "a\n", "byte 3 line 2\n"},
			{block, block, "equal\n"},
			{block + "x", block + "y", "byte 400001 line 100001\n"},
		} {
			// Supply the second stream before writing any bytes to the
			// first. The large input exceeds the kernel pipe capacity.
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			r, w, err := os.Pipe()
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			cmd.ExtraFiles = []*os.File{r}
			in, err := cmd.StdinPipe()
			if err != nil {
				r.Close()
				w.Close()
				cancel()
				t.Fatal(err)
			}
			var log bytes.Buffer
			cmd.Stderr = &log
			if err := cmd.Start(); err != nil {
				in.Close()
				r.Close()
				w.Close()
				cancel()
				t.Fatal(err)
			}
			r.Close()
			_, right := io.WriteString(w, tc.b)
			w.Close()
			_, left := io.WriteString(in, tc.a)
			in.Close()
			err = cmd.Wait()
			cancel()
			if right != nil || left != nil || err != nil || log.String() != tc.want {
				t.Fatalf("%v %d/%d: writes %v %v, wait %v, output %q want %q", flags, len(tc.a), len(tc.b), left, right, err, log.String(), tc.want)
			}
		}
	}
}
