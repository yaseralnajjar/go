// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// Each iteration should acquire exactly one buffer. Neither switching
// input nor retaining unread bytes should create or retire a generation.
func TestBufferedRebindLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import (
 "bufio"
 "strings"
)
func main(){
 for range 64 {
  r:=bufio.NewReaderSize(strings.NewReader("ab"),131073)
  a,e:=r.ReadByte()
  r.Reset(r)
  b,f:=r.ReadByte()
  r.Reset(strings.NewReader("c"))
  c,g:=r.ReadByte()
  if a!='a'||b!='b'||c!='c'||e!=nil||f!=nil||g!=nil{return}
 }
 println("done")
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(g generation, value uint64) {
			if g.size != 131073 || byte(value) != 'c' {
				t.Errorf("released buffer %+v with value %d", g, value)
			}
		})
		if err == nil && (stats.acquired != 64 || stats.released != 64 || stats.peakObjects != 1 || stats.peakBytes != 131073) {
			return fmt.Errorf("unexpected rebind ledger %v", stats)
		}
		t.Logf("rebind %v", stats)
		return err
	})
}

// A copy taken before a replacement owns the displaced counter. Check
// both the counter it mutates and the one reached by later field reads.
func TestStoredReceiverRebindLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "source/source.go", storedCounter)
	write(t, dir, "main.go", `package main
import "example.org/check/source"
func main(){
 for range 64 {
  a:=source.New(1)
  row:=source.Source{Reader:a}
  saved:=row.Reader
  b:=source.New(4)
  row.Reader=b
  buf:=make([]byte,1)
  n,e:=saved.Read(buf)
  if n!=1||e!=nil||buf[0]!=1{return}
  m,f:=row.Reader.Read(buf)
  if m!=1||f!=nil||buf[0]!=4{return}
 }
 println("done")
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(g generation, value uint64) {
			want := uint64(5)
			if g.id%2 != 0 {
				want = 2
			}
			if g.size != 8 || value != want {
				t.Errorf("released counter %+v with value %d, want %d", g, value, want)
			}
		})
		if err == nil && (stats.acquired != 128 || stats.released != 128 || stats.peakObjects != 2 || stats.peakBytes != 16) {
			return fmt.Errorf("unexpected counter ledger %v", stats)
		}
		t.Logf("counters %v", stats)
		return err
	})
}
