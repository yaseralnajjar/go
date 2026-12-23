// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestChildSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		pair       bool
		want       string
	}{
		{"offset", "go child(c,n+1)", false, "10"},
		{"changed", "n++;go child(c,n)", false, "10"},
		{"changed after", "go child(c,n);n++;c<-n", true, "19 3"},
		{"local", "q:=n;go child(c,q);q++;c<-q", true, "19 3"},
		{"second changed", "go child(c,n);go child(c,n+1)", true, "19 3"},
		{"conditional mutation", "if n>0{go child(c,n)}else{n++}", false, "9"},
		{"negative", "go child(c,-42)", false, "-42"},
		{"read owner", "p:=new(n);go child(c,*p);*p=3;c<-*p", true, "12 10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			receive := "println(<-c)"
			if tc.pair {
				receive = "x:=<-c;y:=<-c;println(x+y,x^y)"
			}
			write(t, dir, "main.go", `package main
func child(c chan int,n int){c<-n}
func parent(c chan int,n int){`+tc.body+`}
func main(){
 c:=make(chan int)
 go parent(c,9)
 `+receive+`
}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestChildSnapshotDispatch(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"record", `
type code int8
type flag bool
type size uint64
type ratio float32
type pair struct {A code; B [2]size; C ratio; D flag}
type msg struct {Head int; Row [2]pair}
func leaf(c chan int,x msg,n int){
 if x.Head==39 && x.Row[1].A == -7 && x.Row[1].B[1]==1<<64-1 && x.Row[1].C==1.25 && x.Row[1].D && !x.Row[0].D {
 c<-x.Head+n
 }else{c<-0}
}
func branch(c chan int,x msg,n int){go leaf(c,x,n+1)}
func parent(c chan int,x msg){go branch(c,x,2)}
func main(){
 c:=make(chan int)
 x:=msg{39,[2]pair{1:{-7,[2]size{42,1<<64-1},1.25,true}}}
 go parent(c,x)
 if <-c==42{println("ok")}
}
`},
		{"wide", `
func leaf(c chan int,a,b int,z int8,u uint64,ok bool,f float64){if z==-3 && u==1<<64-1 && ok && f==1.25 {c<-a+b}else{c<-0}}
func parent(c chan int,n int){go leaf(c,n,n+2,-3,1<<64-1,true,1.25)}
func main(){c:=make(chan int);go parent(c,20);if <-c==42{println("ok")}}
`},
		{"nested", `
func leaf(c chan int,i,j,x,y int){c<-1000*i+100*j+10*x+y}
func branch(c chan int,i,j,x,y int){go leaf(c,i,j,x,y)}
func parent(c chan int,i int){for j:=range 3{go branch(c,i,j,j+1,i+1)}}
func main(){
 c:=make(chan int,9)
 for i:=range 99{go parent(c,i)}
 total:=0
 for range 297{x:=<-c;total+=x}
 if total==297*(49*1001+121){println("ok")}
}
`},
		{"flags", `
type Flag bool
func leaf(c chan int,x Flag, y bool){if bool(x) && !y {c<-42}else{c<-0}}
func parent(c chan int,x Flag,y bool){go leaf(c,!x,!y)}
func main(){c:=make(chan int);go parent(c,false,true);if <-c==42{println("ok")}}
`},
		{"float bits", `
type Value float32
func leaf(c chan int,x Value,y float64){if 1/x<0 && y!=y{c<-42}else{c<-0}}
func parent(c chan int,x Value,y float64){go leaf(c,-x,y/y)}
func main(){c:=make(chan int);go parent(c,0,0);if <-c==42{println("ok")}}
`},
		{"constants", `
type Value float64
func leaf(c chan int,x Value, y bool){if x==4.25 && y {c<-42}else{c<-0}}
func parent(c chan int,x Value,y bool){go leaf(c,4.25,true)}
func main(){c:=make(chan int);go parent(c,0,false);if <-c==42{println("ok")}}
`},
		{"diamond", `
func leaf(c chan int,n int){c<-n}
func middle(c chan int,n int){go leaf(c,n)}
func left(c chan int,n int){go middle(c,n+1)}
func right(c chan int,n int){go middle(c,n)}
func parent(c chan int,n int){go left(c,n);go right(c,n);go leaf(c,n-1)}
func main(){
 c:=make(chan int,17)
 for i:=range 137 {go parent(c,i)}
 total:=0
 for range 411 { x:=<-c;total+=x*x }
 expected:=0
 for i:=range 137 {expected+=3*i*i+2}
 if total==expected{println("ok")}
}`},
		{"positions", `
type Code int8
func leaf(x Code,c chan int,n uint64){if x == -128 && n==1<<64-1 {c<-42}else{c<-0}}
func parent(x Code,c chan int,n uint64){go leaf(x+1,c,n-1);n++;x++}
func main(){c:=make(chan int);go parent(127,c,0);if <-c==42{println("ok")}}
`},
		{"swapped", `
func leaf(a,b int,c chan int){c<-10*a+b}
func parent(a,b int,c chan int){go leaf(b,a,c);a++;b++}
func main(){c:=make(chan int);go parent(2,4,c);if <-c==42{println("ok")}}
`},
		{"mixed", `
func leaf(c chan int,n int){c<-n}
func parent(c chan int,n int){go leaf(c,n+1)}
func main(){
 c:=make(chan int)
 go leaf(c,1)
 go parent(c,40)
 x:=<-c;y:=<-c
 if x+y==42{println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "ok\n")
		})
	}
}
