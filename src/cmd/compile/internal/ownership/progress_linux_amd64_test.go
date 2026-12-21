// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

func streamProgram(t *testing.T) string {
	t.Helper()
	dir := setup(t)
	src, err := os.ReadFile("testdata/streamwc/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	return dir
}

// Exercise descriptor scheduling, loop-post ownership restoration and
// a worker draining pointer messages. A word can span any number of
// short reads, including a run longer than the channel's whole buffer.
func TestStreamWC(t *testing.T) {
	dir := streamProgram(t)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, data := range [][]byte{
			nil, []byte(" \t\r\n\v\f"), []byte("one\x00two \xff\nthree"),
			bytes.Repeat([]byte{'x'}, 4096),
			append(bytes.Repeat([]byte{'x'}, 4095), ' ', 'y', '\n'),
			bytes.Repeat([]byte("alpha beta\t\ngamma"), 16385),
			bytes.Repeat([]byte{'x'}, (1<<18)+1),
		} {
			words := bytes.FieldsFunc(data, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
			want := fmt.Sprintf("%d %d %d\n", bytes.Count(data, []byte{'\n'}), len(words), len(data))
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(data)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Fatalf("%v %d bytes: got %q, %v, want %q", flags, len(data), out, err, want)
			}
		}
	}
}

// A full block crosses the channel exactly once. The final empty
// block belongs to the reader. An input error cancels the waiting
// worker and leaves that same unsent block with the reader.
func TestStreamWCRelease(t *testing.T) {
	dir := streamProgram(t)
	const blocks = 128
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, bytes.Repeat([]byte{'x'}, blocks*4096), 0600); err != nil {
		t.Fatal(err)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			path, output string
			full         int
		}{
			{input, fmt.Sprintf("0 1 %d\n", blocks*4096), blocks},
			{dir, "streamwc: read failed\n", 0},
		} {
			file, err := os.Open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = file
			log, err := cmd.CombinedOutput()
			file.Close()
			if err != nil {
				t.Fatalf("%v: %s: %v", flags, tc.path, err)
			}
			full, empty := 0, 0
			stats, err := readLedger(bytes.NewReader(log), tc.output, func(g generation, value uint64) {
				if g.size != 4096+8 {
					return
				}
				switch value {
				case 0:
					empty++
				case 0x7878787878787878: // eight 'x' bytes
					full++
				default:
					t.Errorf("unexpected block contents %#x", value)
				}
			})
			if err != nil || full != tc.full || empty != 1 || stats.acquired != stats.released || stats.peakObjects > 8 {
				t.Fatalf("%v: %s: %d full, %d empty, %+v, %v", flags, tc.path, full, empty, stats, err)
			}
		}
	}
}

const fileHelpers = `package stream
import "syscall"
func Get(b []byte)(int,error){return read(b)}
func read(b []byte)(int,error){return syscall.Read(0,b)}
func Put(b []byte)(int,error){return syscall.Write(1,b)}
func Skip(b []byte)(int,error){if len(b)>1{return 0,nil};return syscall.Read(0,b)}
func Observe(b []byte)(int,error){println(cap(b));return syscall.Write(1,b)}
`

func TestScheduledLoopHelpers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/file.go", fileHelpers)
	write(t, dir, "main.go", `package main
import("example.org/check/stream";"strconv")
func work(in <-chan int, done chan<- int){
	total:=0
	for n:=range in{total+=n}
	done<-total
}
func main(){
	in:=make(chan int)
	done:=make(chan int)
	go work(in,done)
	b:=make([]byte,8)
	for{
		n,err:=stream.Get(b)
		if err!=nil||n==0{break}
		in<-n
	}
	close(in)
	total:=<-done
	out:=make([]byte,0,8)
	out=strconv.AppendInt(out,int64(total),10)
	n,e:=stream.Put(out)
	if e!=nil||n!=len(out){println("failed")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdin = bytes.NewReader(bytes.Repeat([]byte("input"), 41))
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "205" {
			t.Fatalf("%v: got %q, %v, want 205", flags, out, err)
		}
	}
}

func TestScheduledLoopReject(t *testing.T) {
	const unbounded = "main reaches potentially unbounded function"
	for _, tc := range []struct{ name, body, want string }{
		{"optional call", "for {if len(in)>0 {stream.Get(b)}}", unbounded},
		{"early continue", "for {if len(in)==0 {continue};stream.Get(b)}", unbounded},
		{"labeled continue", "L:for {for range 2 {if len(in)==0 {continue L}};stream.Get(b)}", unbounded},
		{"empty range", "for {for range len(in){stream.Get(b)}}", unbounded},
		{"switch miss", "for {switch len(in){case 1:stream.Get(b)}}", unbounded},
		{"before loop", "n,e:=stream.Get(b);for n>0&&e==nil{}", unbounded},
		{"early helper return", "for {stream.Skip(b)}", unbounded},
		{"capacity observer", "stream.Observe(b)", "cannot observe a capacity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "stream/file.go", fileHelpers)
			write(t, dir, "main.go", `package main
import("example.org/check/stream";"strconv")
func work(in <-chan int){for n:=range in{println(n)}}
func main(){
	in:=make(chan int)
	go work(in)
	b:=make([]byte,0,8)
	b=strconv.AppendInt(b,42,10)
	`+tc.body+`
}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}
