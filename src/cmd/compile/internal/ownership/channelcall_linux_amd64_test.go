// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestChannelHelper(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"resolved local", `package main
func put(c chan<- int){c<-42}
func receive(c <-chan int, result chan<- int){v:=<-c;result<-v}
func main(){
 c:=make(chan int)
 result:=make(chan int)
 go receive(c,result)
 f:=put
 f(c)
 if <-result==42{println("ok")}
}`},
		{"nested snapshots", `package main
func send(out chan<- int, x int){x++;out<-x}
func twice(c chan<- int,x int){send(c,x);send(c,x+1)}
func worker(in <-chan int, out chan<- int){ defer close(out);for i:=range in{twice(out,i)} }
func main(){
 in:=make(chan int,1)
 out:=make(chan int,2)
 go worker(in,out)
 x:=40
 in<-x
 close(in)
 a:=<-out
 b:=<-out
 if x==40&&a==41&&b==42{println("ok")}
}`},
		{"return resumes caller", `package main
func first(in <-chan int, out chan<- int) {
 for v:=range in{
  if v!=0{out<-v;return}
 }
}
func worker(in <-chan int,out chan<- int) {
 first(in,out)
 out<-17
 first(in,out)
 close(out)
}
func main(){
 in:=make(chan int,3)
 out:=make(chan int,3)
 go worker(in,out)
 in<-0
 in<-41
 in<-42
 close(in)
 a:=<-out
 b:=<-out
 c:=<-out
 if a==41&&b==17&&c==42{println("ok")}
}`},
		{"main and worker", `package main
func put(c chan<- int, x int){x++; c<-x}
func worker(c chan<- int){put(c,41)}
func main(){c:=make(chan int,2);go worker(c);put(c,40);a:=<-c;b:=<-c;if a+b==83&&a!=b{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.src)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelHelperLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		count     int
	}{
		{"blocked helper", `package main
func hold(in <-chan []byte,ready chan<- int){
 x:=make([]byte,131073)
 x[0]=7
 ready<-len(x)
 b:=<-in
 println(x[0],len(b))
}
func worker(in <-chan []byte,ready chan<- int){
 p:=make([]byte,131073)
 p[0]=8
 hold(in,ready)
 println(p[0])
}
func main(){
 in:=make(chan []byte)
 ready:=make(chan int)
 go worker(in,ready)
 n:=<-ready
 if n==131073{println("ok")}
}`, 2},
		{"recovered panic", `package main
func put(c chan<- []byte, n int){
 b:=make([]byte,131073)
 b[0]=42
 if n==0 {panic("bad")}
 c<-b
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 c:=make(chan []byte)
 go drain(c)
 put(c,0)
}
func drain(c <-chan []byte) {b:=<-c;println(len(b))}`, 1},
		{"forwarded window", `package main
func relay(in <-chan []byte,out chan<- []byte){
 for b:=range in{out<-b}
}
func worker(in <-chan []byte,out chan<- []byte){defer close(out);relay(in,out)}
func main(){
 in:=make(chan []byte,1)
 out:=make(chan []byte,1)
 go worker(in,out)
 b:=make([]byte,131073)
 b[4]=42
 in<-b[4:]
 close(in)
 a:=<-out
 if len(a)==131069&&a[0]==42{println("ok")}
}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.src)
			checkProjection(t, dir, 131073, tc.count)
		})
	}
}

// The sends use distinct frames but the same channel. With no receiver
// all three builds must report a deadlock and terminate the process.
func TestChannelHelperDeadlock(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func h(c chan int){c<-1}
func w(c chan int){h(c)}
func main(){c:=make(chan int);go w(c);h(c)}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		status, ok := err.(*exec.ExitError)
		if !ok || status.ExitCode() != 2 || !strings.HasPrefix(string(out), "fatal error: all goroutines are asleep - deadlock!\n") {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

func TestChannelHelperReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, body string }{
		{"alias", "func h(a,b chan int){a<-1;println(<-b)}", "h(c,c)"},
		{"rebind formal", "func h(a,b chan int){a=b;a<-1}", "h(c,d)"},
		{"rebind actual", "func h(a chan int){a<-1}", "c=d;close(d);h(c)"},
		{"address", "func h(a chan int){p:=&a;*p=nil}", "h(c)"},
		{"defer", "func h(a chan int){defer close(a)}", "h(c)"},
		{"nonlocal return", "func h(a chan int){for v:=range a{if v==0{return}};a<-2}", "h(c)"},
		{"indirect", "func h(a chan int){a<-1}", "f:=h;p:=&f;(*p)(c)"},
		{"cycle", "func h(a chan int){j(a)};func j(a chan int){h(a)}", "h(c)"},
		{"nested launch alias", "func h(a,b chan int){go worker(a);b<-1}", "h(c,c)"},
		{"late send", "func h(a chan int){a<-1}", "close(c);h(c)"},
		{"retained slice", "func h(a chan []byte){b:=make([]byte,9000);v:=b[:];a<-b;println(len(v))}", "h(data)"},
		{"reuse after send", "func h(a chan []byte){b:=make([]byte,9000);a<-b;a<-b}", "h(data)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func worker(c chan int){println(<-c)}
func sink(d chan int,data chan []byte){println(<-d);b:=<-data;println(len(b))}
`+tc.helper+`
func main(){
 c:=make(chan int,1)
 d:=make(chan int,1)
 data:=make(chan []byte,1)
 go sink(d,data)
 go worker(c)
 `+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestLaunchProjectedTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "work/work.go", `package work
func send(c chan []byte,n int){b:=make([]byte,131073);b[1]=byte(n);c<-b[1:2:2]}
func Launch(c chan []byte,n int){go send(c,n)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/work"
func start(c chan []byte,n int){work.Launch(c,n)}
func main(){
 a:=make(chan []byte)
 b:=make(chan []byte)
 start(a,3)
 start(b,4)
 y:=<-b
 x:=<-a
 if len(x)==1&&len(y)==1&&x[0]==3&&y[0]==4{println("ok")}
}`)
	checkProjection(t, dir, 131073, 2)
}
