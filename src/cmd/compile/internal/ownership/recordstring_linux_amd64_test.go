// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestRecordStringRetirement(t *testing.T) {
	d := setup(t)
	write(t, d, "main.go", labeledRecord+`
func main(){
 for i:=range 257{
 p:=&Item{Label:"a",Data:cell(2*i)}
 name:=p.Label
 p=&Item{Label:"b",Data:cell(2*i+1)}
 if name!="a"||p.Label!="b"||*p.Data!=2*i+1{return}
 }
 println("ok")
}`)
	checkLedgerProfiles(t, d, func(r io.Reader) error {
		const count = 514
		var seen [count]bool
		stats, err := readLedger(r, "ok\n", func(g generation, value uint64) {
			if g.size != 8 || value >= count || seen[value] {
				t.Errorf("unexpected release %+v with value %d", g, value)
				return
			}
			seen[value] = true
		})
		if err != nil {
			return err
		}
		if stats.acquired != count || stats.released != count || stats.peakObjects > 2 {
			return fmt.Errorf("unexpected record lifetimes %+v", stats)
		}
		return nil
	})
}

// Fail before allocation, after construction, after moving the child
// and replacing the parent, or after swapping the two labels.
func TestRecordStringRecovery(t *testing.T) {
	d := setup(t)
	write(t, d, "main.go", labeledRecord+`
func step(trace *int,n,fail int){*trace=10*(*trace)+n;if n==fail{panic(1)}}
func run(i,fail int)(v int){
 trace:=0
 defer func(){if recover()!=nil{v= -trace}}()
 step(&trace,1,fail)
 p:=&Item{Label:"first",Data:cell(3*i),Next:&Item{Label:"child",Data:cell(3*i+1)}}
 step(&trace,2,fail)
 q:=p.Next
 old:=p.Label
 p=&Item{Label:"last",Data:cell(3*i+2)}
 step(&trace,3,fail)
 p.Label,q.Label=q.Label,p.Label
 step(&trace,4,fail)
 if old!="first"||p.Label!="child"||q.Label!="last"{return -1}
 return *p.Data+*q.Data
}
func main(){
 for i:=range 257{
 if run(i,0)!=6*i+3||run(i,1)!=-1||run(i,2)!=-12||run(i,3)!=-123||run(i,4)!=-1234{return}
 }
 println("ok")
}`)
	checkLedgerProfiles(t, d, func(r io.Reader) error {
		var seen [257][3]int
		stats, err := readLedger(r, "ok\n", func(g generation, v uint64) {
			if g.size != 8 || v >= 257*3 {
				t.Errorf("unexpected release %+v with value %d", g, v)
				return
			}
			seen[v/3][v%3]++
		})
		if err != nil {
			return err
		}
		// Four calls build the initial pair. Only three replace the parent.
		for i, counts := range seen {
			if counts != [3]int{4, 4, 3} {
				return fmt.Errorf("iteration %d released %v, want [4 4 3]", i, counts)
			}
		}
		if stats.acquired != 257*11 || stats.released != 257*11 || stats.peakObjects > 3 {
			return fmt.Errorf("unexpected record lifetimes %+v", stats)
		}
		return nil
	})
}

// The three snapshots have different sizes. A change in the branch
// changes which slot releases which allocation, including on unwind.
func TestSnapshotRecordDrops(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Row struct{Label string;ID int}
func fail(at,step int){if at==step{panic(step)}}
func run(x,y,z []byte,at int)(n int){
 defer func(){if recover()!=nil{n= -1}}()
 a:=Row{string(x),1}
 fail(at,1)
 b:=Row{string(y),2}
 fail(at,2)
 c:=Row{string(z),3}
 for i:=range 5{
  if i==1{continue}
  a,b,c=b,c,a
  fail(at,3+i)
 }
 if a.Label!="second"||b.Label!="third00000"||c.Label!="one"{return 0}
 return 100*a.ID+10*b.ID+c.ID
}
func main(){
 x:=[]byte("one")
 y:=[]byte("second")
 z:=[]byte("third00000")
 for range 97{
 for at:=range 8{
 n:=run(x,y,z,at)
 if at==0||at==4{if n!=231{return}}else if n!= -1{return}
 }
 }
 println("ok")
}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		sizes := map[uint64]int{}
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) { sizes[g.size]++ })
		if err != nil {
			return err
		}
		if len(sizes) != 3 || sizes[3] != 8*97 || sizes[6] != 7*97 || sizes[10] != 6*97 || stats.acquired != stats.released || stats.peakObjects > 3 {
			return fmt.Errorf("unexpected releases %v, %+v", sizes, stats)
		}
		return nil
	})
}
