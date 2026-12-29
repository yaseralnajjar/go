// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestBufferedRecords(t *testing.T) {
	// Exercise both allocation forms at the buffer boundary, across
	// several refills, and on the unterminated last record and empty EOF.
	input := "\nwith\x00nul\n" + strings.Repeat("a", 15) + "\n" + strings.Repeat("b", 16) + "\n" + strings.Repeat("c", 32) + "\nlast"
	for _, method := range []string{"ReadString", "ReadBytes"} {
		t.Run(method, func(t *testing.T) {
			dir := setup(t)
			value := "s"
			if method == "ReadBytes" {
				value = "string(s)"
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
import ("bufio";"io";"strings")
func main(){
 r:=bufio.NewReaderSize(strings.NewReader(%q),16)
 for range 8 {
  s,e:=r.%s('\n')
  println(len(s),e==nil,e==io.EOF,r.Buffered(),%s)
 }
}`, input, method, value))
			checkProfiles(t, dir, "1 true false 15 \n\n9 true false 6 with\x00nul\n\n"+
				"16 true false 0 aaaaaaaaaaaaaaa\n\n17 true false 15 bbbbbbbbbbbbbbbb\n\n"+
				"33 true false 4 cccccccccccccccccccccccccccccccc\n\n4 false true 0 last\n"+
				"0 false true 0 \n0 false true 0 \n")
		})
	}
}

func TestBufferedRecordLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import ("bufio";"io";"strings")
func main(){
 for range 16 {
  r:=bufio.NewReaderSize(strings.NewReader(%q),4096)
  s,e:=r.ReadString('\n')
  if len(s)!=131073 || e!=nil {return}
  b,err:=r.ReadBytes('\n')
  if len(b)!=131072 || err!=io.EOF {return}
 }
 println("done")
}`, strings.Repeat("x", 131072)+"\n"+strings.Repeat("y", 131072)))
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		// Each 128 KiB record needs 32 independently owned fragments.
		// Allow for the reader, outer slice, builder and completed records.
		if err == nil && (stats.acquired < 16*2*32 || stats.peakObjects < 32 || stats.peakObjects > 40) {
			return fmt.Errorf("unexpected fragment lifetimes: %+v", stats)
		}
		t.Logf("buffered record lifetimes: %+v", stats)
		return err
	})
}

func TestRowReservation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func join(n int) int {
 var rows [][]byte
 b:=[]byte{1,2,3}
 total:=0
 for i:=range n {
  if i%2==0 {continue}
  if i%3==0 {
   rows=append(rows,append([]byte(nil),b...))
   total+=len(b)
  } else {
   rows=append(rows,bytes.Clone(b))
   total+=len(b)
  }
 }
 total+=len(b)
 size:=total
 total=0
 out:=make([]byte,0,size)
 for _,r:=range rows{out=append(out,r...)}
 return len(out)+cap(out)
}
func main(){println(join(0),join(2),join(100))}
`)
	checkProfiles(t, dir, "3 9 303\n")
}

func TestRowReservationReject(t *testing.T) {
	const record = "rows=append(rows,bytes.Clone(b));total+=len(b)"
	const rows = "var rows [][]byte"
	const save = "size:=total"
	for _, tc := range []struct{ name, setup, loop, finish, elem string }{
		{"repeated", rows, record + ";total+=len(b)", save, "byte"},
		{"missing", rows, "if i>3{rows=append(rows,bytes.Clone(b))};total+=len(b)", save, "byte"},
		{"drained", "", "var rows [][]byte;" + record, save, "byte"},
		{"different source", rows + ";other:=[]byte{1}", "rows=append(rows,bytes.Clone(other));total+=len(b)", save, "byte"},
		{"mixed owners", rows + ";var more [][]byte", record + ";more=append(more,bytes.Clone(b));total+=len(b)", save, "byte"},
		{"growing tail", rows + ";var tail []byte;tail=append(tail,1)", record, "total+=len(tail);" + save, "byte"},
		{"two tails", rows, record, "total+=len(b);total+=len(b);" + save, "byte"},
		{"mutable snapshot", rows, record, save + ";if total>2{size--}", "byte"},
		{"larger elements", rows, record, save, "uint64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "bytes"
func main(){
 %s
 b:=[]byte{1,2,3}
 total:=0
 for i:=range 15 {
  _=i
  %s
 }
 %s
 buf:=make([]%s,size)
 println(len(buf))
}`, tc.setup, tc.loop, tc.finish, tc.elem))
			rejectProfilesWith(t, dir, "allocation requires a nonnegative, bounded count on every path")
		})
	}
}

// The first rendezvous establishes that the entire collection is live.
// Main never accepts the second send. Cancellation must drain the rows
// before releasing the backing array, without resuming ordinary code.
func TestRowCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func worker(c chan int) {
 var rows [][]byte
 b:=[]byte{1,2,3}
 for range 32 {rows=append(rows,bytes.Clone(b))}
 c<-len(rows)
 c<-0
 println("late",len(rows))
}
func main(){c:=make(chan int);go worker(c);n:=<-c;if n==32{println("pass")}}
`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		rows := 0
		stats, err := readLedger(in, "pass\n", func(g generation, _ uint64) {
			if g.size == 8 {
				rows++
			}
		})
		if err == nil && (rows != 32 || stats.peakObjects < 33) {
			return fmt.Errorf("canceled %d rows: %+v", rows, stats)
		}
		return err
	})
}
