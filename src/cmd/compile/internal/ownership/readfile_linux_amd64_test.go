// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"strings"
	"testing"
)

func TestReadFileContents(t *testing.T) {
	dir := setup(t)
	write(t, dir, "empty", "")
	write(t, dir, "π", strings.Repeat("abc\x00\xff", 3277))
	write(t, dir, "relay/read.go", `package relay
import "os"
func Load(path string)([]byte,error){return os.ReadFile(path)}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/relay";"syscall")
func probe(path string,missing,bad bool,size int)bool{
 data,err:=relay.Load(path)
 if (data==nil)!=missing || (err!=nil)!=bad || len(data)!=size{return false}
 for i,b:=range data{if b!="abc\x00\xff"[i%5]{return false}}
 return true
}
func main(){
 for range 16{
  if !probe("empty",false,false,0)||!probe("π",false,false,16385){return}
  if !probe(".",false,true,0)||!probe("missing",true,true,0)||!probe("empty\x00",true,true,0){return}
 }
 // Check descriptor reuse across both successful and failed reads.
 a,e:=syscall.Open("empty",syscall.O_RDONLY,0)
 if e!=nil{return}
 syscall.Close(a)
 if !probe(".",false,true,0)||!probe("π",false,false,16385){return}
 b,f:=syscall.Open("empty",syscall.O_RDONLY,0)
 if f!=nil{return}
 syscall.Close(b)
 if a==b{println("ok")}
}`)
	if out := descriptorProgram(t, dir); string(out) != "ok\n" {
		t.Fatalf("ordinary: %q", out)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		out := descriptorProgram(t, dir, flags...)
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 5 {
			t.Fatalf("%v: %+v, %v", flags, stats, err)
		}
	}
}

func TestRejectReadFileObservations(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ body, want string }{
		{`if err!=nil{println(err.Error())}`, "presence-only error"},
		{`println(err==fs.ErrNotExist)`, "presence-only error"},
		{`println(errors.Is(err,fs.ErrNotExist))`, "presence-only error"},
		{`println(cap(data))`, "cannot observe a capacity"},
	} {
		write(t, dir, "main.go", `package main
import ("os";"io/fs";"errors")
func main(){data,err:=os.ReadFile("missing");_=data;_=err;if errors.Is(fs.ErrNotExist,nil){return};`+tc.body+`}`)
		if out, err := build(t, dir); err != nil {
			t.Fatal(err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: %v %s", tc.body, err, out)
		}
	}
}
