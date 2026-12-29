// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestImplicitUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func report(n *int){*n=*n*10+3}
//go:noinline
func work(s []int,i int64,j uint64,op int,n *int){
	defer report(n)
	k:=int(i);x:=8
	t:="abc"
	switch op{
	case 0:x=s[i]
	case 1:s[j]=x
	case 2:x/=k
	case 3:x%=k
	case 4:x<<=i
	case 5:x>>=i
	case 6:_=t[i:j]
	}
	*n=x
}
func middle(s []int,i int64,j uint64,op int,n *int){
	defer report(n)
	work(s,i,j,op,n)
	*n+=1
}
func run(i int64,j uint64,op int)(n int){
	s:=make([]int,1)
	s[0]=1
	n=1
	defer func(){if recover()!=nil{n+=1000}}()
	middle(s,i,j,op,&n)
	return
}
func main(){
	if run(0,0,0)!=143 || run(0,0,1)!=843 || run(2,0,2)!=443 || run(2,0,3)!=43{return}
	if run(65,0,4)!=43 || run(65,0,5)!=43 || run(0,3,6)!=843{return}
	if run(-1,0,0)!=1133 || run(1,0,0)!=1133 || run(0,^uint64(0),1)!=1133{return}
	if run(0,0,2)!=1133 || run(0,0,3)!=1133 || run(-1,0,4)!=1133 || run(-1,0,5)!=1133{return}
	if run(-1,0,6)!=1133 || run(1,0,6)!=1133 || run(0,4,6)!=1133{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestImplicitValue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func at(s []int,i int) int{return s[i]}
func relay(s []int,i int) int{return at(s,i)}
func flag(i int) bool{if i<0{panic(1)};return i>0}
func divide(x,y int) (n int){
	defer func(){n++}()
	n=x/y
	return
}
func run(i int)(v int){
	v=42
	defer func(){if recover()!=nil{v+=100}}()
	s:=make([]int,2)
	s[1]=99
	v=relay(s,i)
	return
}
func test(i int)(v bool){
	v=true
	defer func(){if recover()!=nil{println("caught")}}()
	v=flag(i)
	return
}
func quotient(i int)(n int){
	n=10
	defer func(){if recover()!=nil{n+=100}}()
	n=divide(8,i)
	return
}
func main(){
	if run(0)!=0 || run(1)!=99 || run(-1)!=142 || run(2)!=142{return}
	if test(0) || !test(1) || !test(-1){return}
	if quotient(0)!=110 || quotient(4)!=3{return}
	println("ok")
}`)
	checkProfiles(t, dir, "caught\nok\n")
}

func TestDeferredScalarSlots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fail()int{panic(1)}
func work(x int,bad bool)(n int){
	p:=new(int)
	*p=7
	defer func(v int){n+=v+x+*p}(x)
	defer func(){if recover()!=nil{n+=100}}()
	defer func(){n++}()
	x=11
	n=3
	if bad{_=fail()}
	return
}
func main(){
	if work(2,false)!=24 || work(2,true)!=124{return}
	x:=1
	defer func(){println("closure");x++}()
}`)
	checkProfiles(t, dir, "closure\n")
}

func TestUnprotectedFault(t *testing.T) {
	const protect = "defer func(){if recover()!=nil{println(\"caught\")}}();"
	const prefix = `package main
//go:noinline
func bad(i int) int {var a [4]int;return a[i]}
func outer(i int) int {return bad(i)}
`
	for _, tc := range []struct{ name, code string }{
		{"before", "func main(){_=outer(-1);" + protect + "_=outer(0)}"},
		{"alternate", "func run(){" + protect + "_=outer(3)};func main(){run();_=bad(5)}"},
		{"indirect", "func main(){" + protect + "f:=bad;_=f(5)}"},
		{"deferred", "func main(){" + protect + "defer bad(4)}"},
		{"nested", "func main(){" + protect + "_=1+bad(4)}"},
		{"worker", "func work(c chan int){x:=outer(4);c<-x};func main(){" + protect + "c:=make(chan int);go work(c);<-c}"},
		{"indexed", "func main(){" + protect + "var a [2]int;a[1]=bad(4)}"},
		{"export", "func Exported(i int)int{return bad(i)};func main(){" + protect + "_=Exported(4)}"},
		{"address", "func main(){" + protect + "p:=new(int);*p=bad(4)}"},
		{"multi", "func main(){" + protect + "x,y:=bad(4),bad(0);_,_=x,y}"},
		{"closure", "func main(){" + protect + "func(){_=bad(4)}()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+tc.code)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
			}
		})
	}
}
