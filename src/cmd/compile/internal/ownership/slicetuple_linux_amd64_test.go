// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/hex"
	"internal/testenv"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

const sliceTuples = `package leaf
import "errors"
func Prefix(src []byte) ([]byte,int,error) {
	dst:=make([]byte,0,len(src))
	for i,b:=range src {
		if b==0 {
			if i==0 {return nil,0,errors.New("empty")}
			return dst,i,errors.New("partial")
		}
		dst=append(dst,b)
	}
	return dst,len(dst),nil
}
func Grow(n int) ([]byte,int) {
	var dst []byte
	for i:=range n {dst=append(dst,byte(i))}
	return dst,len(dst)
}
`

// Discarded buffers must be retired after the call. Keeping them until
// the end of the block would overlap independent four-byte generations.
func TestSliceTupleTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", sliceTuples)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func prefix(s []byte)([]byte,int,error){
	b,n,e:=leaf.Prefix(s)
	return b,n,e
}
func check(s []byte)bool{
	_,_,err:=leaf.Prefix(s)
	if err==nil || err.Error()!="partial"{return false}
	leaf.Prefix(s)
	_,n,_:=leaf.Prefix(s)
	if n!=2{return false}
	b,m,e:=prefix(s)
	if e==nil||e.Error()!="partial"||m!=2||len(b)!=2{return false}
	clear(s)
	if b[0]!=9||b[1]!=8{return false}
	out,k,fail:=prefix(b)
	if fail!=nil||k!=2||len(out)!=2{return false}
	out=append(out,7)
	if len(out)!=3||out[2]!=7{return false}
	none,zero,bad:=prefix(s)
	return bad!=nil&&bad.Error()=="empty"&&zero==0&&none==nil
}
func main(){
	for range 3 {
		s:=[]byte{9,8,0,6}
		if !check(s){return}
		leaf.Grow(19000)
		_,_=leaf.Grow(70000)
		a,n:=leaf.Grow(100)
		if len(a)!=n||n!=100{return}
	}
	println("pass")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		log, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v", flags, err)
		}
		if flags == nil {
			if string(log) != "pass\n" {
				t.Fatalf("ordinary: %q", log)
			}
			continue
		}
		fours := 0
		stats, err := readLedger(bytes.NewReader(log), "pass\n", func(g generation, _ uint64) {
			if g.size == 4 {
				fours++
			}
		})
		if err != nil || fours != 15 || stats.acquired != stats.released || stats.peakObjects > 2 {
			t.Fatalf("%v: %d prefix buffers, %+v, %v", flags, fours, stats, err)
		}
	}
}

// A by-value capture transfers the allocation returned by the call.
// Join the worker before checking its result and the final releases.
func TestSliceTupleLaunch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", sliceTuples)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p,n:=leaf.Grow(6)
 done:=make(chan int)
 go func(){
  sum:=0
  for _,v:=range p{sum+=int(v)}
  done<-sum
 }()
 if <-done==15 && n==6{println("ok")}
}`)
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		_, err := readLedger(r, "ok\n", func(generation, uint64) {})
		return err
	})
}

func TestSliceTupleTransferReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", sliceTuples)
	for _, tc := range []struct{ name, body string }{
		{"observe", "p,n:=leaf.Grow(6);println(cap(p),n)"},
		{"observe error", "s:=[]byte{0};p,_,e:=leaf.Prefix(s);println(cap(p),e==nil)"},
		{"replace", "p,n:=leaf.Grow(6);p,m:=leaf.Grow(3);println(len(p),n,m)"},
		{"aliased growth", "p,_:=leaf.Grow(6);q:=p[:];p=append(p,0);println(len(q))"},
		{"reuse after launch", "p,_:=leaf.Grow(6);go func(){println(len(p))}();println(len(p))"},
		{"view after launch", "p,_:=leaf.Grow(6);v:=p[:];go func(){println(len(p))}();println(len(v))"},
		{"capture by reference", "p,_:=leaf.Grow(6);go func(){println(len(p))}();p=make([]byte,1);println(len(p))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("ownership: %v %s", err, out)
			}
		})
	}
}

func TestUnhex(t *testing.T) {
	dir := streamProgram(t, "unhex")
	var alphabet [256]byte
	for i := range alphabet {
		alphabet[i] = byte(i)
	}
	data := bytes.Repeat(alphabet[:], 1024)
	text := hex.EncodeToString(data)
	// Force a high nibble across a full block and the following spaces.
	input := text[:32767] + " \r\n" + text[32767:]
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			src  string
			want []byte
			msg  string
		}{
			{"", nil, ""}, {" A\tB fF", []byte{0xab, 255}, ""},
			{input, data, ""}, {input + "7", data, "unhex: incomplete byte\n"},
			{input + "0z", data, "unhex: invalid digit\n"},
			{"\xff", nil, "unhex: invalid digit\n"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.src)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			got, err := cmd.Output()
			if err != nil || !bytes.Equal(got, tc.want) || stderr.String() != tc.msg {
				t.Fatalf("%v input length %d: got %d bytes and %q, %v", flags, len(tc.src), len(got), &stderr, err)
			}
		}
	}
}

// Both conversions of an error must refer to the results of one call,
// even when a wrapper owns other allocations that must be dropped.
func TestForwardOwnedTuple(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", sliceTuples)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func forward(src []byte)([]byte,int,error){return decode(src)}
func decode(src []byte)([]byte,int,error){
	other:=make([]byte,len(src))
	copy(other,src)
	println("decode")
	return leaf.Prefix(other)
}
func length()int{println("length");return 16385}
func values()([]byte,int){return leaf.Grow(length())}
func pair(s []byte)([]byte,int){return make([]byte,len(s)),len(s)}
func main(){
	src:=[]byte{1,2,0,4}
	p,n,e:=forward(src)
	if e==nil||e.Error()!="partial"||n!=2||len(p)!=2||p[1]!=2{return}
	q,m:=values()
	if m!=16385||len(q)!=m{return}
	r,k:=pair(q)
	if len(r)==k&&k==m{println("pass")}
}`)
	checkProfiles(t, dir, "decode\nlength\npass\n")
}

// A recovered panic before return zeros every copy and drops the
// allocation. A panic in a defer after return preserves all results.
func TestSliceTupleRecordRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/pair.go", `package leaf
type State struct{Total int; Last [3]byte}
func fail(){panic("stop")}
func Block(s State,src []byte,mode int)([3]byte,[]byte,State){
 defer func(){if recover()!=nil{}}()
 b:=make([]byte,8001)
 s.Total+=copy(b,src)
 if mode==1{panic("before return")}
 if mode==2{defer fail()}
 prev:=s.Last
 s.Last[1]=b[0]
 return prev,b,s
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 var s leaf.State
 s.Last[1]=3
 a:=[]byte{5,6,7}
 for mode:=range 3{
  old,b,next:=leaf.Block(s,a,mode)
  if mode==1{
   if b!=nil||next.Total!=0||old[1]!=0||next.Last[1]!=0{return}
  }else{
   if b==nil||len(b)!=8001||b[0]!=5||old[1]!=3||next.Total!=3||next.Last[1]!=5{return}
  }
  if s.Total!=0||s.Last[1]!=3{return}
 }
 println("ok")
}
`)
	checkProjection(t, dir, 8001, 3)
}

func TestSliceTupleRecordReject(t *testing.T) {
	dir := setup(t)
	for _, field := range []string{"*int", "[2][]byte", "[129]byte"} {
		write(t, dir, "main.go", `package main
type State struct{ Slot `+field+` }
func block()([]byte,State){
 var s State
 b:=make([]byte,42)
 return b,s
}
func main(){b,_:=block();println(len(b))}`)
		rejectProfiles(t, dir)
	}
}
