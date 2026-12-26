// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

const multiResultSplit = `func Split(x int)([]byte,int,[]int){
	a:=make([]byte,1,4101)
	b:=make([]int,1,520)
	a[0]=40
	b[0]=x
	return a,x,b
}
`

// Separate widths and capacities make a crossed record observable even
// when both releases occur immediately after the same statement.
func TestIndependentSliceResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/split.go", "package leaf\n"+multiResultSplit)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func forward(n int)([]byte,int,[]int){return leaf.Split(n)}
func reverse(n int)([]int,[]byte){
	a,_,b:=forward(n)
	return b,a
}
func check()bool{
	for range 8 {
		a,n,b:=forward(2)
		if len(a)!=1 || len(b)!=1 || int(a[0])+b[0]!=42 || n!=2{return false}
		_,_,d:=leaf.Split(7)
		if len(d)!=1||d[0]!=7{return false}
		e,_,_:=leaf.Split(3)
		if len(e)!=1||e[0]!=40{return false}
		leaf.Split(0)
		x,y:=reverse(2)
		if len(x)!=1||len(y)!=1||x[0]+int(y[0])!=42{return false}
	}
	return true
}
func main(){if check(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var bytes, words int
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			switch g.size {
			case 4101:
				bytes++
			case 520 * 8:
				words++
			}
		})
		if err != nil {
			return err
		}
		if bytes != 40 || words != 40 || stats.peakObjects != 2 {
			return fmt.Errorf("retired %d byte arrays and %d word arrays, want 40 each and peak 2, got %+v", bytes, words, stats)
		}
		return nil
	})
}

func TestIndependentSliceRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pair(i int)([]byte,[]byte){
	defer func(){if recover()==nil{println("uncaught")}}()
	a:=make([]byte,1,4101)
	a[i]=1
	b:=make([]byte,1,4101)
	b[1-i]=2
	return a,b
}
func main(){
	a,b:=pair(-1)
	if a!=nil||b!=nil{return}
	x,y:=pair(0)
	if x==nil&&y==nil{println("ok")}
}`)
	checkProjection(t, dir, 4101, 3)
}

func TestIndependentSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"duplicate", "func pair()([]byte,[]byte){a:=make([]byte,1,4101);return a,a}", "pair()"},
		{"same allocation", "func pair()([]byte,[]byte){a:=make([]byte,2,4101);b:=a[1:];return a,b}", "pair()"},
		{"borrowed second", "func pair(s []byte)([]byte,[]byte){a:=make([]byte,1,4101);return a,s}", "s:=make([]byte,1);pair(s)"},
		{"second capacity", "", "_,_,b:=Split(2);println(cap(b))"},
		{"second reused", "", "_,_,b:=Split(2);a,n,b:=Split(3);println(len(a),n,len(b))"},
		{"second after move", "", "_,_,b:=Split(2);c:=make(chan []int);go func(){v:=<-c;println(len(v))}();c<-b;println(len(b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+multiResultSplit+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestIndependentSliceOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/main.go", `package leaf
func Create(i int)(int,[]byte,int,[]byte){
	defer func(){if recover()==nil{println("unexpected success")}}()
	return 3,make([]byte,1,4101),9/i,make([]byte,1,4101)
}
func Pair()(int,[]byte,int,[]byte){
	return 3,make([]byte,1,4101),9,make([]byte,2,4101)
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	x,a,y,b:=leaf.Create(0)
	if x!=0||a!=nil||y!=0||b!=nil{return}
	i,p,j,q:=leaf.Pair()
	if i!=3||j!=9||len(p)!=1||len(q)!=2{return}
	_,_,_,r:=leaf.Pair()
	if len(r)==2{println("ok")}
}`)
	checkProjection(t, dir, 4101, 5)
}

func TestIndependentSlicePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func split(i int)([]byte,[]byte){
	a:=make([]byte,1,4101)
	b:=make([]byte,2,4101)
	if i==0{return nil,a}
	if i==1{return b,nil}
	if i==2{return nil,nil}
	return b,a
}
func main(){
	total:=0
	for i:=range 4{
		a,b:=split(i)
		total+=len(a)+len(b)
	}
	if total==6{println("ok")}
}`)
	checkProjection(t, dir, 4101, 8)
}

func TestIndependentSliceWindows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/pair.go", `package leaf
import "errors"
func Project()([]byte,[]byte,error){
	a:=make([]byte,5,4103)
	b:=make([]byte,6,4105)
	a[1]=19
	b[2]=23
	return a[1:],b[:3:3],errors.New("partial")
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a,b,err:=leaf.Project()
	if err==nil||err.Error()!="partial"||len(a)!=4||len(b)!=3{return}
	if a[0]+b[2]==42{println("ok")}
}`)
	checkProjection(t, dir, 4105, 1)
}
