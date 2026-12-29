// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const parallelHelpers = `package main
var visited int
func step(i,stop int)int{
 visited=visited*10+i
 if i==stop{panic(i)}
 return 10+i
}
func first()int{
 visited=visited*10+1
 return 11
}
func quotient(divisor int)int{
 visited=visited*10+2
 return 12/divisor
}
`

func TestUnwindParallel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", parallelHelpers+`
func pair(stop int)(x,y int){
 x,y=4,5
 defer func(){if recover()!=nil{println("pair")}}()
 x,y=step(1,stop),step(2,stop)
 return x,y
}
func triple(stop int)(x,y,z int){
 x,y,z=4,5,6
 defer func(){if recover()!=nil{println("triple")}}()
 return first(),step(2,stop),step(3,stop)
}
func duplicate(stop int)(x int){
 x=4
 defer func(){if recover()!=nil{println("duplicate")}}()
 x,_,x=step(1,stop),step(2,stop),step(3,stop)
 return x
}
func division(d int)(x,y int){
 x,y=4,5
 defer func(){if recover()!=nil{println("division")}}()
 x,y=first(),quotient(d)
 return x,y
}
func main(){
 x,y:=pair(1)
 if visited!=1||x!=4||y!=5{return}
 visited=0
 x,y=pair(2)
 if visited!=12||x!=4||y!=5{return}
 visited=0
 x,y=pair(0)
 if visited!=12||x!=11||y!=12{return}
 visited=0
 x,y,z:=triple(2)
 if visited!=12||x!=4||y!=5||z!=6{return}
 visited=0
 x,y,z=triple(3)
 if visited!=123||x!=4||y!=5||z!=6{return}
 visited=0
 x,y,z=triple(0)
 if visited!=123||x!=11||y!=12||z!=13{return}
 visited=0
 if duplicate(2)!=4||visited!=12{return}
 visited=0
 if duplicate(0)!=13||visited!=123{return}
 visited=0
 x,y=division(0)
 if visited!=12||x!=4||y!=5{return}
 visited=0
 x,y=division(2)
 if visited!=12||x!=11||y!=6{return}
 println("ok")
}`)
	checkProfiles(t, dir, "pair\npair\ntriple\ntriple\nduplicate\ndivision\nok\n")
}

// Even when both results are discarded, a panic in the first call
// skips the divisor. A panic in the second call or the division keeps
// both calls' effects. No path may evaluate the divisor twice.
func TestUnwindDiscardedDivision(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"first", "d:=first();_,_=step(1,1),d/step(2,0)", "panic 11"},
		{"second", "d:=first();_,_=step(1,0),d/step(2,2)", "panic 112"},
		{"division", "d:=first();_,_=step(1,0),d/(step(2,0)-12)", "panic 112"},
		{"success", "d:=first();_,_=step(1,0),d/step(2,0)", "done 112"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", parallelHelpers+`
func main(){
 defer func(){if recover()!=nil{println("panic",visited)}}()
 `+tc.body+`
 println("done",visited)
}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestUnwindIndexedCall(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", parallelHelpers+`
func main(){
 defer func(){if recover()!=nil{println(visited)}}()
 var a [1]int
 a[first()],_=step(1,1),step(2,0)
}`)
	checkProfiles(t, dir, "11\n")
}

func TestUnwindParallelReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", parallelHelpers+"func main(){d:=first();_,_=step(1,1),d/step(2,0)}")
	rejectProfilesWith(t, dir, "panic requires a recovery handler")
	write(t, dir, "main.go", parallelHelpers+`func main(){
 defer func(){if recover()!=nil{}}()
 d:=first()
 _,_=step(1,1),step(1/d,step(2,0))
}`)
	rejectProfiles(t, dir)
}

func TestMixedAssignment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", parallelHelpers+`
func makeInt(i int)*int{
 visited=visited*10+i
 p:=new(int)
 *p=i
 if i==0{panic(1)}
 return p
}
func read(p *int)int{return *p}
func main(){
 defer func(){if recover()!=nil{println("unexpected")}}()
 p,n:=makeInt(1),step(2,0)
 if visited!=12||*p!=1||n!=12{return}
 q:=makeInt(3)
 n,p,q=step(4,0),q,p
 if visited!=1234||*p!=3||*q!=1||n!=14{return}
 p,n=makeInt(5),read(p)
 if visited!=12345||*p!=5||n!=3{return}
 p,n,p,n=makeInt(6),7,makeInt(7),step(8,0)
 if visited!=12345678||*p!=7||n!=18{return}
 p,n=new(int),n
 if *p==0&&n==18{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestUnwindTuple(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var calls int
func triple(i int) (int,bool,int){
 calls++
 if i<0{panic(i)}
 return i,true,i+1
}
func relay(i int)(int,bool,int){return triple(i)}
func named(i int)(x int,b bool,y int){
 x,b,y=relay(i)
 y+=10
 return
}
func store(i int)(x int,b bool,y int){
 x,b,y=4,false,5
 defer func(){if recover()!=nil{println("store")}}()
 x,b,y=named(i)
 return
}
func duplicate(i int)(x int){
 x=7
 defer func(){if recover()!=nil{println("duplicate")}}()
 x,_,x=triple(i)
 return
}
func divide(d int)(int,int){return 6/d,7}
func try(d int)(x,y int){
 x,y=8,9
 defer func(){if recover()!=nil{println("divide")}}()
 return divide(d)
}
func main(){
 x,b,y:=store(2)
 if x!=2||!b||y!=13{return}
 x,b,y=store(-1)
 if x!=4||b||y!=5{return}
 if duplicate(1)!=2||duplicate(-1)!=7||calls!=4{return}
 x,y=try(0)
 if x!=8||y!=9{return}
 x,y=try(2)
 if x!=3||y!=7{return}
 println("ok")
}`)
	checkProfiles(t, dir, "store\nduplicate\ndivide\nok\n")
}

func TestUnwindTupleStore(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pair()(int, int) { panic(1) }
func report(s []int) { if len(s) != 0 { println(s[0]) } }
func main() {
	s := make([]int, 1)
	s[0] = 7
	defer report(s)
	defer func(){ if recover() != nil { println("recovered") } }()
	s[0], _ = pair()
	println("unexpected return")
}`)
	checkProfiles(t, dir, "recovered\n7\n")
}

func TestUnwindTupleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"after call", "_,_=pair();" + tupleHandler},
		{"deferred", tupleHandler + "defer pair()"},
		{"launch", tupleHandler + "go pair()"},
		{"map store", tupleHandler + "m:=make(map[int]int);m[0],_=pair()"},
		{"indirect", tupleHandler + "f:=pair;p:=&f;_,_=(*p)()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc pair()(int,int){panic(1)}\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

const tupleHandler = "defer func(){if recover()!=nil{}}();"

func TestUnwindExpressions(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingValues)
	write(t, dir, "main.go", strings.Replace(parallelHelpers, "package main", "package main\nimport \"example.org/check/leaf\"", 1)+`
func pair(stop int)(x,y int){
	x,y=7,8
	defer func(){if recover()!=nil{println("pair")}}()
	x,y=2*first()+step(2,stop),int(int32(step(3,stop)))-step(4,stop)
	return
}
func condition(stop int)(value int){
	defer func(){if recover()!=nil{value=-1}}()
	if first()+step(2,stop)==step(3,stop)+10{return 42}
	return 0
}
func implicit(n int)(value int){
	defer func(){if recover()!=nil{value=-1}}()
	return first()+quotient(n)*step(3,0)
}
func combine(x,y int)int{visited=visited*10+4;return x+y}
func nested(stop int)(value int){
	defer func(){if recover()!=nil{value=-1}}()
	return combine(first()+step(2,stop),step(3,stop))
}
func imported(n int)(value int){
	defer func(){if recover()!=nil{value=-1}}()
	return 1+leaf.Next(n)-leaf.Next(n-1)
}
func main(){
	x,y:=pair(2)
	if x!=7||y!=8||visited!=12{return}
	visited=0
	x,y=pair(4)
	if x!=7||y!=8||visited!=1234{return}
	visited=0
	x,y=pair(0)
	if x!=34||y!=-1||visited!=1234{return}
	visited=0
	if condition(2)!=-1||visited!=12{return}
	visited=0
	if condition(0)!=42||visited!=123{return}
	visited=0
	if implicit(0)!=-1||visited!=12{return}
	visited=0
	if implicit(2)!=89||visited!=123{return}
	visited=0
	if nested(2)!=-1||visited!=12{return}
	visited=0
	if nested(3)!=-1||visited!=123{return}
	visited=0
	if nested(0)!=36||visited!=1234{return}
	if imported(0)!=-1||imported(1)!=-1||imported(2)!=2{return}
	println("ok")
}`)
	checkProfiles(t, dir, "pair\npair\nok\n")
}
