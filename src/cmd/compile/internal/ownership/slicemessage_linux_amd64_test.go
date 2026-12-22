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
			if g.size == 40 {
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
		if drops[40] != 3 || drops[8193] != 1 || drops[8194] != 1 || drops[8195] != 1 {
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
		{"reuse projection", "v:=b[:];c<-v;c<-v"},
		{"old generation", "v:=b[:];b=append(b,4);c<-v"},
		{"replaced projection", "v:=b[:];v=nil;c<-v"},
		{"owner after projection", "v:=b[:];c<-v;println(len(b))"},
		{"other projection", "w:=b[:];v:=b[:];c<-v;println(len(w))"},
		{"deferred read", "defer show(b);c<-b"},
		{"active iteration", "for range b{c<-b}"},
		{"unmatched branch", "if n>0{c<-b};println(len(b))"},
		{"maybe moved", "if n>0{c<-b};c<-b"},
		{"alias at join", "v:=b[:];if n>0{c<-b};println(len(v))"},
		{"backedge", "for range n{c<-b}"},
		{"continue edge", "for i:=range n{if i==0{c<-b;continue};println(len(b))}"},
		{"break edge", "for {if n>0{c<-b};break};println(len(b))"},
		{"select join", "select{case c<-b: default:};println(len(b))"},
		{"select winner", "select{case c<-b:println(len(b));case c<-b:}"},
		{"select alias", "v:=b[:];select{case c<-b:case c<-b:};println(len(v))"},
		{"select repeat", "select{case c<-b:c<-b;case c<-b:}"},
		{"select backedge", "for range n{select{case c<-b:case c<-b:}}"},
		{"spare capacity", "b=b[:2];select{case c<-b:case c<-b:}"},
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

// Forward a nil slice and several owned arrays before closing. Break and
// continue must retire the current allocation even when the next receive
// uses a different declaration or discards its result.
func TestSliceMessageDrain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(c chan<- []byte) {
 defer close(c)
 for i:=range 10{
  var b []byte
  for j:=range i*9000{ b=append(b,byte(j)) }
  c<-b
 }
}
func forward(in <-chan []byte,out chan<- []byte){
 defer close(out)
 for b:=range in {out<-b}
}
func main(){
 in:=make(chan []byte,2)
 out:=make(chan []byte,3)
 go produce(in)
 go forward(in,out)
 b,ok:=<-out
 if !ok||b!=nil{return}
 if a,more:=<-out;!more||len(a)!=9000{return}
 for data:=range out{
  if len(data)==18000{continue}
  if len(data)!=27000{return}
  break
 }
 <-out
 fifth,_:=<-out
 if len(fifth)!=45000{return}
 _,open:=<-out
 if !open{return}
 n:=0
 for range out{n++}
 tail,last:=<-out
 if last||tail!=nil||n!=3{return}
 println("ok")
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(generation, uint64) {})
		if err == nil && (stats.acquired != stats.released || stats.acquired < 29) {
			return fmt.Errorf("draining allocations %+v", stats)
		}
		return err
	})
}

func TestSliceMessageDrainReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"moved view", "var v []byte;for b:=range in{v=b[:];println(len(b))};println(len(v))"},
		{"stale owner", "for b:=range in{out<-b;println(len(b))}"},
		{"stale loan", "for b:=range in{v:=b[:];out<-b;println(len(v))}"},
		{"overwritten", "var b []byte;for b=range in{println(len(b))}"},
		{"send twice", "b,ok:=<-in;println(ok);out<-b;out<-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func relay(in <-chan []byte,out chan<- []byte){`+tc.body+`}
func main(){
 in:=make(chan []byte,1)
 out:=make(chan []byte,1)
 go relay(in,out)
 var b []byte
 b=append(b,42)
 in<-b
 close(in)
}`)
			rejectProfiles(t, dir)
		})
	}
}

// An empty make has no backing allocation but must survive a range
// receive as non-nil. A sent nil is also distinct from end of stream.
func TestSliceMessageEmpty(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func consume(in <-chan []byte, done chan<- bool) {
 n:=0
 for b:=range in{
  if n!=0||b==nil||len(b)!=0{return}
  n++
 }
 done<-n==1
}
func main(){
 in:=make(chan []byte,1)
 done:=make(chan bool)
 go consume(in,done)
 b:=make([]byte,0)
 in<-b
 close(in)
 ok:=<-done
 if ok{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A worker can have multiple callers and an input with no producer.
// The same representation must work throughout the connected pipeline.
func TestSliceMessageLayouts(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func total(in <-chan []byte, result chan<- int){
 n:=0
 for b:=range in{
  n=n*10+len(b)
 }
 result<-n
}
func main(){
 in:=make(chan []byte,1)
 other:=make(chan []byte,1)
 empty:=make(chan []byte)
 out:=make(chan int,3)
 go total(empty,out)
 go total(in,out)
 go total(other,out)
 a:=make([]byte,2,4)
 in<-a
 b:=make([]byte,3,4)
 in<-b
 c:=make([]byte,2,5)
 in<-c
 d:=make([]byte,2,4)
 d=append(d,1)
 in<-d
 close(in)
 e:=make([]byte,6,7)
 other<-e
 close(other)
 close(empty)
 sum:=0
 for range 3{n:=<-out;sum+=n}
 println(sum)
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "2329\n", func(generation, uint64) {})
		if err == nil && (stats.acquired != stats.released || stats.acquired < 10) {
			return fmt.Errorf("mixed layout allocations %+v", stats)
		}
		return err
	})
}

func TestNumber(t *testing.T) {
	dir := streamProgram(t, "number")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, data := range []string{"", "\n", "a\x00\xff\r\n\nend", strings.Repeat("x", 32767) + "\ny", strings.Repeat("x", 262145), strings.Repeat("a\nb\n\n", 20000)} {
			var want strings.Builder
			line := 1
			for lenLeft := data; lenLeft != ""; {
				text, rest, found := strings.Cut(lenLeft, "\n")
				fmt.Fprintf(&want, "%d\t%s", line, text)
				if found {
					want.WriteByte('\n')
				}
				line++
				lenLeft = rest
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(data)
			out, err := cmd.CombinedOutput()
			cancel()
			if err != nil || string(out) != want.String() {
				t.Fatalf("%v %d bytes: %v, output length %d, want %d", flags, len(data), err, len(out), want.Len())
			}
		}
	}
}

func TestSliceMessagePrefix(t *testing.T) {
	for _, send := range []string{"out<-b[:n]", "out<-b[:n:n]", "b=b[:n];out<-b"} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
import "syscall"
func read(out chan<- []byte){
 defer close(out)
 for {
  b:=make([]byte,4096)
  n,err:=syscall.Read(syscall.Stdin,b)
  if err!=nil||n==0{return}
  `+send+`
 }
}
func main(){
 in:=make(chan []byte,2)
 go read(in)
 total:=0
 for b:=range in {
  for _,x:=range b{if x!=byte(total){return};total++}
 }
 println(total)
}`)
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("%s %v: %v %s", send, flags, err, out)
			}
			input := make([]byte, 131073)
			for i := range input {
				input[i] = byte(i)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(input)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "131073\n" {
				t.Fatalf("%s %v: %v %s", send, flags, err, out)
			}
		}
	}
}

func TestSliceMessagePrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"stale", "b=b[:0];out<-b[:n]"},
		{"stale branch", "if n>1{b=b[:0]};out<-b[:n]"},
		{"different header", "c:=make([]byte,1);out<-c[:n]"},
		{"offset past count", "out<-b[2:n]"},
		{"wrong limit", "out<-b[:n:n+1]"},
		{"stale limit", "b=b[:0];out<-b[:n:n]"},
		{"later use", "out<-b[:n];println(len(b))"},
		{"live alias", "a:=b[:];out<-b[:n];println(len(a))"},
		{"unchecked count", "n++;out<-b[:n]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func read(out chan<- []byte){
 b:=make([]byte,4096)
 n,err:=syscall.Read(syscall.Stdin,b)
 if err!=nil||n==0{return}
 `+tc.body+`
}
func main(){in:=make(chan []byte,1);go read(in);v:=<-in;println(len(v))}`)
			rejectProfiles(t, dir)
		})
	}
}

// The reader can be ahead by the queue capacity and one blocked send.
// Bound the live set over a long stream, then fail the very first read.
func TestNumberRelease(t *testing.T) {
	dir := streamProgram(t, "number")
	input := filepath.Join(dir, "input")
	const blocks = 64
	line := strings.Repeat("x", blocks*32768) + "\n"
	if err := os.WriteFile(input, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			path, want string
			messages   uint64
		}{
			{input, "1\t" + line, blocks + 1},
			{dir, "number: read failed\n", 0},
		} {
			f, err := os.Open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			var log, out bytes.Buffer
			cmd.Stdin, cmd.Stdout, cmd.Stderr = f, &out, &log
			err = cmd.Run()
			f.Close()
			if err != nil {
				t.Fatalf("%v: %v", flags, err)
			}
			stats, err := readLedger(io.MultiReader(&log, &out), tc.want, func(generation, uint64) {})
			// Each sent message owns a descriptor and an array. The
			// final read owns one more array even at EOF or on failure.
			if err != nil || stats.acquired != stats.released || stats.acquired < 2*tc.messages+1 || stats.peakObjects > 12 {
				t.Fatalf("%v %s: allocations %+v, %v", flags, tc.path, stats, err)
			}
		}
	}
}

// After a move the cleanup record is empty on that edge alone.
// A filtered message stays owned until the iteration ends.
func TestSliceMessageRoute(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"branch", "if len(data)%2==0{a<-data}else{b<-data}", "90 100\n"},
		{"continue", "if len(data)%2==0{a<-data;continue};b<-data", "90 100\n"},
		{"break", "for {if len(data)%2==0{a<-data}else{b<-data};break}", "90 100\n"},
		{"switch", "switch len(data)%2{case 0:a<-data;default:b<-data}", "90 100\n"},
		{"filtered", "if len(data)%2==0{a<-data}", "90 0\n"},
		{"view", "v:=data[:];if len(data)%2==0{a<-data}else{if len(v)==0{return};b<-data}", "90 100\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func route(in <-chan []byte, a,b chan<- []byte){
 defer close(a)
 defer close(b)
 for data:=range in{
  if len(data)==0{continue}
  `+tc.body+`
 }
}
func main(){
 in:=make(chan []byte,3)
 a:=make(chan []byte,10)
 b:=make(chan []byte,10)
 go route(in,a,b)
 for i:=range 20{
  var data []byte
  for j:=range i {data=append(data,byte(j))}
  in<-data
 }
 close(in)
 x:=0
 for data:=range a{x+=len(data)}
 y:=0
 for data:=range b{y+=len(data)}
 println(x,y)
}`)
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				stats, err := readLedger(pipe, tc.want, func(generation, uint64) {})
				if err == nil && (stats.acquired != stats.released || stats.acquired < 48) {
					return fmt.Errorf("route allocations %+v", stats)
				}
				return err
			})
		})
	}
}

// A successful read can still return zero. Only a second proof that
// n covers the header permits stripping it from the message.
func TestCountedProjection(t *testing.T) {
	for _, tc := range []struct {
		name, guard string
		size        int
		reject      bool
	}{
		{"successful", "err!=nil", 1, true},
		{"nonzero", "err!=nil||n==0", 1, false},
		{"positive", "err!=nil||n<=0", 1, false},
		{"short", "err!=nil||n<3", 4, true},
		{"fixed header", "err!=nil||n<4", 4, false},
		{"reverse", "err!=nil||3>=n", 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func read(c chan<- []byte){
 defer close(c)
 b:=make([]byte,4096)
 n,err:=syscall.Read(syscall.Stdin,b)
 if `+tc.guard+`{return}
 c<-b[`+fmt.Sprint(tc.size)+`:n:n]
}
func main(){
 c:=make(chan []byte)
 go read(c)
 for p:=range c{
  if p==nil{return}
  println(len(p))
  for _,b:=range p{println(b)}
 }
}`)
			if tc.reject {
				rejectProfiles(t, dir)
				return
			}
			for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				header := strings.Repeat("B", tc.size)
				for input, want := range map[string]string{header[1:]: "", header: "0\n", header + "\x00\xff": "2\n0\n255\n"} {
					cmd := testenv.Command(t, filepath.Join(dir, "app"))
					cmd.Stdin = strings.NewReader(input)
					if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
						t.Fatalf("%v input %q: %v %q, want %q", flags, input, err, out, want)
					}
				}
			}
		})
	}
}

// The first channel closes after one message. The relay forwards the
// zero value once before closing its own channel. Only the final receive
// may report a failed delivery, even though the last two slices are nil.
func TestSliceForwardClosed(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func relay(in <-chan []byte,out chan<- []byte) {
 defer close(out)
 for {
  b,ok:=<-in
  out<-b
  if !ok{return}
 }
}
func main(){
 in:=make(chan []byte,1)
 out:=make(chan []byte,1)
 go relay(in,out)
 x:=make([]byte,9000)
 x[0]=42
 in<-x
 close(in)
 a,first:=<-out
 b,second:=<-out
 c,third:=<-out
 if first&&len(a)==9000&&a[0]==42&&second&&b==nil&&!third&&c==nil{println("ok")}
}`)
	checkProjection(t, dir, 9000, 1)
}

// Changing a status variable cannot turn a zero value into a nonempty
// buffer. Forwarding the zero value is safe even on a select arm.
func TestSliceForwardStatus(t *testing.T) {
	for _, tc := range []struct{ name, forward string }{
		{"closed", "s,ok:=<-in;if !ok{out<-s}"},
		{"overwritten", "s,ok:=<-in;ok=true;if ok{out<-s}"},
		{"selected", "select{case s,ok:=<-in:if !ok{out<-s};default:}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func relay(in <-chan []byte,out chan<- []byte,ready <-chan int){
 defer close(out)
 n:=<-ready
 b:=<-in
 if n!=9000||len(b)!=9000||b[0]!=42{return}
 `+tc.forward+`
}
func main(){
 in:=make(chan []byte,1)
 out:=make(chan []byte,1)
 ready:=make(chan int)
 go relay(in,out,ready)
 p:=make([]byte,9000)
 p[0]=42
 in<-p
 close(in)
 ready<-9000
 a,first:=<-out
 b,second:=<-out
 if first&&a==nil&&!second&&b==nil{println("ok")}
}`)
			checkProjection(t, dir, 9000, 1)
		})
	}
}

func TestSliceMessageCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- []int,n int){
 p:=make([]int,8,13)
 if n>0{c<-p[1:4]}else{c<-p[:0]}
}
func main(){
 c:=make(chan []int)
 go send(c,1)
 go send(c,0)
 a:=<-c
 b:=<-c
 println(len(a)+len(b),cap(a)+cap(b))
}`)
	checkProfiles(t, dir, "3 25\n")
}

func TestSliceMessagePrivateCapacity(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{
		{"mixed", "go grow(c)"},
		{"forwarded", "go relay(c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func exact(c chan []int){p:=make([]int,8,13);c<-p[:1]}
func grow(c chan []int){p:=make([]int,0);p=append(p,7);c<-p}
func relay(c chan []int){go grow(c)}
func main(){
 c:=make(chan []int)
 go exact(c)
 `+tc.extra+`
 a:=<-c
 println(cap(a))
}`)
			rejectProfilesWith(t, dir, "cannot observe a capacity")
		})
	}
}
