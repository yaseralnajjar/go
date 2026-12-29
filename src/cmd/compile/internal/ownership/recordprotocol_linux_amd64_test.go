// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestRecordBundleLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bufio";"strings")
type sink int
func(sink)Write(p []byte)(int,error){return len(p),nil}
func main(){
 for range 64{
  r:=bufio.NewReaderSize(strings.NewReader("hello"),131073)
  w:=bufio.NewWriterSize(sink(1),131074)
  rw:=bufio.NewReadWriter(r,w)
  x,e:=rw.ReadByte()
  f:=rw.WriteByte(x)
  g:=rw.Flush()
  if x!='h'||e!=nil||f!=nil||g!=nil{return}
 }
 println("done")
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		var reads, writes int
		stats, err := readLedger(in, "done\n", func(g generation, v uint64) {
			switch g.size {
			case 131073:
				reads++
			case 131074:
				writes++
			default:
				t.Errorf("unexpected release %+v", g)
			}
			if byte(v) != 'h' {
				t.Errorf("wrong payload %d for %+v", v, g)
			}
		})
		if err == nil && (reads != 64 || writes != 64 || stats.acquired != 128 || stats.released != 128 || stats.peakObjects != 2 || stats.peakBytes != 262147) {
			return fmt.Errorf("reader releases %d, writer releases %d, ledger %v", reads, writes, stats)
		}
		t.Logf("bundle %v", stats)
		return err
	})
}
