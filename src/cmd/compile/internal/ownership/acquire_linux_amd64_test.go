// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestFallibleRollback(t *testing.T) {
	for _, tc := range []struct{ name, operands, events string }{
		{"first", "fail(),leaf.New(4),leaf.New(5)", "1 2 3 4 -4 write -3 -2 -1"},
		{"middle", "leaf.New(4),fail(),leaf.New(5)", "1 2 3 4 5 -5 -4 write -3 -2 -1"},
		{"last", "leaf.New(4),leaf.New(5),fail()", "1 2 3 4 5 6 -6 -5 -4 write -3 -2 -1"},
		{"pending transfer", "q,leaf.New(5),fail()", "1 2 3 4 5 -5 -4 write -3 -2 -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
func fail()*leaf.Page{
	temp:=leaf.New(9)
	if temp[0]==9{panic(1)}
	return temp
}
func main(){
	p,q,r:=leaf.New(1),leaf.New(2),leaf.New(3)
	defer func(){if recover()!=nil&&p[0]==1&&q[0]==2&&r[0]==3{println("pass")}}()
	p,q,r=%s
	println("bad")
}`, tc.operands))
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Two imported guards must roll back the inner page and the first
// staged value before the recovery handler reads the original owners.
func TestImportedRollback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary+`
func Checked(n int)*Page{
	p:=New(n)
	if n==0{panic("invalid")}
	return p
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Build(n int)*leaf.Page{
	tmp:=leaf.New(17)
	p:=leaf.Checked(n)
	p[1]=tmp[0]
	return p
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/mid")
func main(){
	p,q:=leaf.New(11),leaf.New(12)
	defer func(){
		if recover()!=nil && p[0]==11 && q[0]==12{println("pass")}
	}()
	p,q=leaf.Checked(1),mid.Build(0)
	println("bad")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 4 5 -5 -4 -3 write -2 -1")
}

func TestImportedValueRollback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary+`
func Checked(n int)int{
	p:=New(n)
	if n==0{panic("invalid")}
	return p[0]
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	p,n:=leaf.New(11),12
	defer func(){
		if recover()!=nil && p[0]==11 && n==12{println("pass")}
	}()
	p,n=leaf.New(13),leaf.Checked(0)
	println("bad")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -3 -2 write -1")
}

// Copy the public result before retiring the input page. An error return
// also releases the input, while a panic in the decoder releases its
// private page before the caller's page.
func TestImportedAggregateCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", strings.Replace(relayLibrary, "package leaf", "package leaf\nimport \"errors\"", 1)+`
type ID [16]byte
func Parse(p *Page)(ID,error){
	if p[0]<0{return ID{},errors.New("negative")}
	return ID{0:byte(p[0])},nil
}
func Decode(n int) ID {
	p:=New(n)
	if n==0{panic("zero")}
	return ID{0:byte(p[0])}
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(n int)leaf.ID{
	p:=leaf.New(n)
	id,e:=leaf.Parse(p)
	if e!=nil{return leaf.ID{}}
	return id
}
func main(){
	first:=read(7);if first[0]!=7{return}
	if read(-1)!=(leaf.ID{}){return}
	p:=leaf.New(11)
	defer func(){if recover()!=nil && p[0]==11 {println("pass")}}()
	leaf.Decode(0)
	println("bad")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 -1 2 -2 3 4 -4 write -3")
}

func TestImportedAggregateRollback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary+`
type ID [16]byte
func Decode(n int) ID {
	p:=New(n)
	if n==0{panic("zero")}
	return ID{0:byte(p[0])}
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	p:=leaf.New(11)
	id:=leaf.ID{7}
	defer func(){if recover()!=nil && id[0]==7 && p[0]==11 {println("pass")}}()
	p,id=leaf.New(12),leaf.Decode(0)
	println("bad")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -3 -2 write -1")
}

// The failed factory drops its own page. The caller then drops the
// earlier page under its new name and finally the outer slice. No
// iteration may retain ownership from the preceding one.
func TestFrameAcquisition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/page.go", `package leaf
type Page [8193]byte
func New(n int)*Page{
 q:=new(Page)
 q[0]=byte(n)
 if n<0{panic(1)}
 return q
}`)
	for _, size := range []int{9135, 131073} {
		write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
func run(stop int)(out int){
 defer func(){if recover()!=nil{out=-1}}()
 b:=make([]byte,%d)
 for i:=range 4{
  p:=leaf.New(i+1)
  moved:=p
  q:=leaf.New(stop-i)
  b[0]+=moved[0]+q[0]
 }
 return int(b[0])
}
func main(){if run(3)==16&&run(1)==-1{println("ok")}}`, size))
		if size == 9135 {
			checkProfiles(t, dir, "ok\n")
			continue
		}
		compareOutputs(t, dir, "ok\n")
		checkLedgerProfiles(t, dir, func(r io.Reader) error {
			var order []uint64
			stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) { order = append(order, g.id) })
			if err != nil {
				return err
			}
			// The first call completes four iterations. The second
			// fails at the second acquisition in iteration three.
			want := []uint64{3, 2, 5, 4, 7, 6, 9, 8, 1, 12, 11, 14, 13, 16, 15, 10}
			if !slices.Equal(order, want) || stats.peakObjects != 3 {
				return fmt.Errorf("release order %v, want %v with three live objects, got %+v", order, want, stats)
			}
			return nil
		})
	}
}

// The derived divisor fails after the callee acquires its page. A
// forwarding frame must propagate that failure without committing the
// tuple, and the caller must retain the page borrowed by its handler.
func TestImportedFaultCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/page.go", relayLibrary)
	write(t, dir, "leaf/read.go", `package leaf
import "io"
func Read(i int)(int,error){
	p:=New(i)
	if i<0{
		d:=i+1
		n:=6/d
		return n+p[0],io.EOF
	}
	return p[0],nil
}`)
	write(t, dir, "mid/next.go", `package mid
import "example.org/check/leaf"
func Next(i int)(int,error){return leaf.Read(i)}`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"example.org/check/mid")
func main(){
	p:=leaf.New(7)
	defer func(){if recover()!=nil&&p[0]==7{println("pass")}}()
	n,e:=mid.Next(-1)
	println("bad",n,e==nil)
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 -2 write -1")
}
