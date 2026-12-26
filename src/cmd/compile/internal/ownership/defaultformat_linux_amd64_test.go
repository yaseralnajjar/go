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

func TestDefaultFormatLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("fmt";"io")
func main(){
 for i:=range 512{
  n,e:=fmt.Fprintln(io.Discard,"event",i,true)
  if e!=nil||n<13{return}
  b:=make([]byte,0,1)
  b=fmt.Appendln(b,"event",i,true)
  if len(b)!=n{return}
 }
 println("done")
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err == nil && (stats.acquired < 512 || stats.peakObjects > 8) {
			return fmt.Errorf("unexpected formatting lifetimes: %+v", stats)
		}
		t.Logf("formatted output: %+v", stats)
		return err
	})
}

func TestDefaultFormatStream(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("fmt";"os";"bufio")
func main(){
 w:=bufio.NewWriter(os.Stdout)
 tag:="event"
 for i:=range 8192 {
  if _,err:=fmt.Fprintln(w,tag,i,i%2==0);err!=nil{return}
 }
 if w.Flush()!=nil{return}
}`)
	var want strings.Builder
	for i := range 8192 {
		fmt.Fprintln(&want, "event", i, i%2 == 0)
	}
	checkProfiles(t, dir, want.String())
}

func TestDefaultFormatLiveView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "fmt"
func main(){
 b:=make([]byte,1,1)
 v:=b[:1]
 b=fmt.Appendln(b,"message",42)
 println(v[0],len(b))
}`)
	rejectProfiles(t, dir)
}
