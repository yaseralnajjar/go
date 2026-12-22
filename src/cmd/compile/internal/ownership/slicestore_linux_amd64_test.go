// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestSliceStore(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		count      int
	}{
		{"empty destination", `var out []byte
for i:=range 6{
 b:=make([]byte,9000)
 b[0]=byte(i)
 out=b
 if out[0]!=byte(i){return}
}
if len(out)!=9000{return}`, 6},
		{"conditional transfer", `out:=make([]byte,9000)
b:=make([]byte,9000)
for i:=range 5{
 if len(b)==0{return}
 b[0]=byte(i)
 if i!=3{out=b}
 b=make([]byte,9000)
 expected:=i
 if i==3{expected=2}
 if len(out)!=9000||out[0]!=byte(expected){return}
}
if len(b)!=9000||b[0]!=0{return}`, 7},
		{"refill", `out:=make([]byte,9000)
b:=make([]byte,9000)
for i:=range 4{
 if len(b)<2{return}
 b[1]=byte(i)
 out=b[1:]
 if i%2==0{
  b=make([]byte,9000)
  continue
 }
 b=make([]byte,9000)
}
if len(out)!=8999||out[0]!=3||len(b)!=9000{return}`, 6},
		{"clear", `b:=make([]byte,9000)
for range 4{
 b=nil
 if b!=nil{return}
 b=make([]byte,0)
 if b==nil{return}
 b=make([]byte,9000)
 b[0]=5
 if b[0]!=5{return}
}`, 5},
		{"same scope", `out:=make([]byte,9000)
b:=make([]byte,9000)
b[7]=42
window:=b[2:]
alias:=window
out=alias[5:]
if len(out)!=8993||out[0]!=42{return}`, 2},
		{"window", `var out []byte
for i:=range 4{
 b:=make([]byte,9000)
 for j:=range b{b[j]=byte(i+j)}
 length,offset:=0,0
 switch i{
 case 0:out=b[1:4:4];length,offset=3,1
 case 1:out=b[9000:]
 case 2:v:=b[3:5];out=v;length,offset=2,3
 case 3:out=b[:0:0]
 }
 if out==nil{return}
 out=append(out,99)
 if len(out)!=length+1{return}
 for j,v:=range out{
  if j==length{if v!=99{return}}else if v!=byte(i+j+offset){return}
 }
}`, 4},
		{"record", `type Row struct{b []byte;n int}
var row Row
for i:=range 6{
 row=Row{make([]byte,9000),i}
 row.b[0]=byte(i)
 if int(row.b[0])!=row.n{return}
}
if len(row.b)!=9000{return}`, 6},
		{"growth", `var out []byte
for i:=range 4{
 b:=make([]byte,9000)
 b[0]=byte(i)
 out=b
 out=append(out,7)
 if out[0]!=byte(i)||out[9000]!=7{return}
}`, 4},
		{"receive", `c:=make(chan []byte,1)
go produce(c)
var out []byte
for range 4{
 b:=<-c
 out=b
 if len(out)!=8998{return}
}
for i,v:=range out{if v!=byte(i+5){return}}`, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			var helper string
			if tc.name == "receive" {
				helper = `func produce(c chan []byte){
 for i:=range 4{
  b:=make([]byte,9000)
  for j:=range b{b[j]=byte(i+j)}
  c<-b[2:]
 }
}`
			}
			write(t, dir, "main.go", "package main\n"+helper+"\nfunc main(){"+tc.body+"\nprintln(\"ok\")}")
			checkProjection(t, dir, 9000, tc.count)
		})
	}
}

func TestSliceStoreReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing refill", "out:=make([]byte,9);b:=make([]byte,9);for i:=range 4{out=b;if i==2{continue};b=make([]byte,9)};use(out)"},
		{"partial refill", "out:=make([]byte,9);b:=make([]byte,9);out=b;if len(out)>3{b=make([]byte,9)};use(b)"},
		{"self refill", "out:=make([]byte,9);b:=make([]byte,9);out=b;b=append(b,1);use(out);use(b)"},
		{"stale generation", "out:=make([]byte,9);b:=make([]byte,9);v:=b[:];out=b;b=make([]byte,9);use(out);use(v)"},
		{"stale bound", "out:=make([]byte,9);b:=make([]byte,9);out=b;b=make([]byte,2);use(out);println(b[8])"},
		{"source", "var out []byte;for range 3{b:=make([]byte,9);out=b;println(b[0])};println(len(out))"},
		{"parent after move", "var out []byte;for range 2{b:=make([]byte,9);v:=b[2:];w:=v;out=w[2:];use(v)};use(out)"},
		{"leaf after move", "var out []byte;for range 2{b:=make([]byte,9);v:=b[2:];out=v;use(v)};use(out)"},
		{"old source", "var out []byte;for range 2{b:=make([]byte,9);v:=b[2:];b=make([]byte,7);out=v};use(out)"},
		{"growth before move", "var out []byte;for range 2{b:=make([]byte,9);v:=b[2:];b=append(b,1);out=v};use(out)"},
		{"old bounds", "out:=make([]byte,9);b:=make([]byte,9);out=b[:1:1];println(out[8])"},
		{"spare capacity", "out:=make([]byte,9);b:=make([]byte,2,9);v:=b[:];w:=v;out=w[:4:4];use(out)"},
		{"old projection", "out:=make([]byte,9);for range 3{v:=out[:];out=make([]byte,3);println(len(v))}"},
		{"element loan", "out:=make([]byte,9);p:=&out[0];out=make([]byte,2);println(*p)"},
		{"deferred use", "out:=make([]byte,9);defer use(out);out=make([]byte,1)"},
		{"range", "out:=make([]byte,9);for range out{out=make([]byte,1)}"},
		{"reuse after branch", "out:=make([]byte,9);if len(out)>0{out=make([]byte,1)};println(out[8])"},
		{"backedge", "out:=make([]byte,9);for range 3{println(out[8]);out=make([]byte,1)}"},
		{"capacity", "out:=make([]byte,9);for range 3{use(out[:8]);out=make([]byte,1)}"},
		{"nested escape", "out:=make([]byte,9);for range 3{v:=out[:];if len(out)>0{out=make([]byte,9)};use(v)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func use(b []byte){println(len(b))}
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestLongestCommand(t *testing.T) {
	dir := streamProgram(t, "longest")
	payload := strings.Repeat("a\x00\xff", 32769)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ in, want string }{
			{"", ""}, {"\n\n", "\n"}, {"a\nb\nc", "a\n"}, {"a\nlonger", "longer\n"},
			{"x\n" + payload + "\n" + strings.Repeat("b", len(payload)), payload + "\n"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.in)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("%v on %d input bytes: got %d bytes, want %d, %v", flags, len(tc.in), len(out), len(tc.want), err)
			}
		}
	}
}

// Sending nil is an ordinary transfer. The receiver replaces its
// previous owner on each iteration, including the final empty message.
func TestSliceStoreDrain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(in <-chan []byte, done chan<- bool){
 var v []byte
 count:=0
 for b:=range in{
  v=b[:]
  count++
  if count==1 && (len(v)!=9000 || v[0]!=42){done<-false;return}
 }
 done<-count==2 && v==nil
}
func main(){
 in:=make(chan []byte,1)
 done:=make(chan bool)
 go worker(in,done)
 s:=make([]byte,9000)
 s=make([]byte,9000)
 s[0]=42
 in<-s
 in<-nil
 close(in)
 if <-done{println("ok")}
}`)
	checkProjection(t, dir, 9000, 2)
}

func TestTailCommand(t *testing.T) {
	dir := streamProgram(t, "tail")
	const size = 32 << 10
	data := make([]byte, 5*size+1)
	for i := range data {
		data[i] = byte(i*31 + i/size)
	}
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, n := range []int{0, 1, size - 1, size, size + 1, 2 * size, 2*size + 1, 4 * size, len(data)} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(data[:n])
			want := data[max(0, n-size):n]
			if out, err := cmd.CombinedOutput(); err != nil || !bytes.Equal(out, want) {
				t.Fatalf("%v on %d input bytes: got %d bytes, want %d, %v", flags, n, len(out), len(want), err)
			}
		}
	}
}

func TestSliceRefillChannel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(c chan<- []byte){
 b:=make([]byte,9000)
 for i:=range 5{
  if len(b)==0{return}
  b[0]=byte(i)
  c<-b
  b=make([]byte,9000)
 }
 c<-b
 close(c)
}
func main(){
 c:=make(chan []byte,1)
 go worker(c)
 i:=0
 for b:=range c{
  if len(b)!=9000||b[0]!=byte(i%5){return}
  i++
 }
 if i==6{println("ok")}
}`)
	checkProjection(t, dir, 9000, 6)
}

// The default slice can borrow a stable source through the last use.
// Replacing the source while the destination remains observable instead
// requires a transfer with an independent cleanup record.
func TestSliceStoreInference(t *testing.T) {
	for _, tc := range []struct {
		name, body  string
		allocations int
	}{
		{"borrow", "dst=src;dst[0]=42;if src[0]!=42{return}", 0},
		{"transfer", "src[0]=42;dst=src;src=nil;if len(dst)!=9000||dst[0]!=42||src!=nil{return}", 1},
		{"projected transfer", "src[1]=42;dst=src[1:];src=nil;if len(dst)!=8999||dst[0]!=42{return}", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){var dst []byte;src:=make([]byte,9000);"+tc.body+";println(\"ok\")}")
			if tc.allocations == 0 {
				compareOutputs(t, dir, "ok\n")
				checkNoAllocations(t, dir, []byte("ok\n"))
				return
			}
			checkProjection(t, dir, 9000, tc.allocations)
		})
	}
}

// The temporary used to rotate each cycle holds an allocation record,
// never a copy of the elements. No backing store can be retired while
// another destination in the same assignment still needs it.
func TestParallelSliceStore(t *testing.T) {
	for _, tc := range []struct {
		name, body  string
		allocations int
	}{
		{"acquire and move", `a:=make([]byte,9000)
b:=make([]byte,9000)
c:=make([]byte,9000)
b[0]=42
a,b,c=b,make([]byte,9000),nil
if len(a)!=9000||a[0]!=42||len(b)!=9000||b[0]!=0||c!=nil{return}`, 4},
		{"loop refill", `var a []byte
b:=make([]byte,9000)
for i:=range 6{
 if len(b)!=9000||b[0]!=0{return}
 b[0]=byte(i)
 a,b=b,make([]byte,9000)
 if len(a)!=9000||a[0]!=byte(i){return}
}
if len(b)!=9000||b[0]!=0{return}`, 7},
		{"path and cycle", `a:=make([]byte,9000)
b:=make([]byte,9000)
c:=make([]byte,9000)
d:=make([]byte,9000)
e:=make([]byte,9000)
a[0]=1;b[0]=2;c[0]=3;d[0]=4;e[0]=5
b,d,a,e=c,e,b,d
c=make([]byte,9000)
if len(a)==0||len(b)==0||len(c)==0||len(d)==0||len(e)==0{return}
if a[0]!=2||b[0]!=3||c[0]!=0||d[0]!=5||e[0]!=4{return}`, 6},
		{"nested destination", `a:=make([]byte,9000)
b:=make([]byte,9000)
a[0]=42;b[0]=19
{
 var x,y []byte
 x,y=b,a
 if len(x)!=9000||len(y)!=9000||x[0]!=19||y[0]!=42{return}
}`, 2},
		{"cycles", `a:=make([]byte,9000)
b:=make([]byte,9000)
c:=make([]byte,9000)
d:=make([]byte,9000)
e:=make([]byte,9000)
a[0]=1;b[0]=2;c[0]=3;d[0]=4;e[0]=5
for range 7{
 a,b,c,d,e=b,c,a,e,d
}
if len(a)==0||len(b)==0||len(c)==0||len(d)==0||len(e)==0{return}
if a[0]!=2||b[0]!=3||c[0]!=1||d[0]!=5||e[0]!=4{return}`, 5},
		{"empty", `var a []byte
b:=make([]byte,0)
c:=make([]byte,9000)
a,b,c=c,a,b
if a==nil||b!=nil||c==nil||len(a)!=9000||len(c)!=0{return}`, 1},
		{"interior", `var a []byte
{p:=make([]byte,9000);p[3]=42;a=p[3:4:4]}
b:=make([]byte,9000)
a,b=b,a
b=append(b,7)
if len(b)!=2||b[0]!=42||b[1]!=7||len(a)!=9000{return}`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+";println(\"ok\")}")
			checkProjection(t, dir, 9000, tc.allocations)
		})
	}
}

func TestParallelSliceStoreReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlapping view", "v:=a[:];a,b=b,a;use(v)"},
		{"element loan", "p:=&b[0];a,b=b,a;println(*p)"},
		{"last source", "c:=make([]byte,9);a,b=b,c;use(c)"},
		{"path alias", "c:=make([]byte,9);v:=c[:];a,b=b,c;use(v)"},
		{"path old view", "c:=make([]byte,9);v:=a[:];a,b=b,c;use(v)"},
		{"short path", "c:=make([]byte,1);a,b=b,c;println(a[7])"},
		{"nested capacity", "{var x,y []byte;x,y=a,b;println(cap(x),len(y))};a=nil;b=nil"},
		{"old view on refill", "v:=a[:];a,b=b,make([]byte,9);use(v)"},
		{"old element on reset", "v:=&b[0];a,b=make([]byte,9),nil;println(*v)"},
		{"duplicate fresh destination", "a,a=make([]byte,4),nil"},
		{"stale length on refill", "a,b=make([]byte,1),a;println(a[7])"},
		{"duplicate source", "a,b=b,b"},
		{"duplicate destination", "a,a=b,a"},
		{"stale length", "a,b=b,a;println(a[7])"},
		{"stale loop length", "for range 2{println(a[7]);a,b=b,a}"},
		{"range", "for range a{a,b=b,a}"},
		{"saved header", "defer use(a);a,b=b,a"},
		{"moved", "var out []byte;out=a;a,b=b,a;use(out)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func use(p []byte){println(len(p))}
func main(){a:=make([]byte,8);b:=make([]byte,1);`+tc.body+";use(a);use(b)}")
			rejectProfiles(t, dir)
		})
	}
}

func TestSliceStoreFactory(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func clipped() []byte {
 b:=make([]byte,6)
 b[0]=42
 return b[:1:1]
}
func main(){
 s:=leaf.New()
 s[0]=1
 s=leaf.New()
 if len(s)!=7||s[0]!=0{return}
 p:=clipped()
 p=append(p,7)
 if len(p)==2&&p[0]==42&&p[1]==7{println("ok")}
}`)
	checkProjection(t, dir, 16402, 2)
}

func TestSliceForwardGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func relay(in <-chan []byte,out chan<- []byte,stop <-chan int) {
 defer close(out)
 select{
 case s,ok:= <-in:
  if ok{s=append(s,42);out<-s}
 case <-stop:
 }
}
func main(){
 in:=make(chan []byte,1)
 out:=make(chan []byte,1)
 stop:=make(chan int)
 go relay(in,out,stop)
 s:=make([]byte,1,9000)
 s[0]=7
 in<-s
 close(in)
 for b:=range out{
  if len(b)==2&&b[0]==7&&b[1]==42{println("ok")}
 }
}`)
	checkProjection(t, dir, 9000, 1)
}

// Only the first call succeeds. All old owners and its result must
// still be live when make fails. The last call must never run.
func TestParallelSliceStoreUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fresh(x byte) []byte {
 b:=make([]byte,9000)
 b[0]=x
 return b
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 a:=fresh(1)
 b:=fresh(2)
 c:=fresh(3)
 d:=fresh(4)
 n:=-1
 a,b,c,d=fresh(5),make([]byte,n),a,fresh(6)
 println(len(a),len(b),len(c),len(d))
}`)
	checkReplacementLedger(t, dir, 9000, []uint64{1, 2, 3, 4, 5}, 5)
}

// Equal-sized sends still need distinct records when a receive replaces
// a local. Preserve FIFO order and distinguish closure from cancellation.
func TestParallelSliceStoreReceive(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- []byte){
 x:=make([]byte,9000)
 y:=make([]byte,9000)
 x[0]=41
 y[0]=42
 c<-x
 c<-y
 close(c)
}
func main(){c:=make(chan []byte,2);go send(c)
 a:=make([]byte,9000)
 b:=make([]byte,9000)
 a,b= <-c, <-c
 if len(a)!=9000||len(b)!=9000||a[0]!=41||b[0]!=42{return}
 a,b=b,<-c
 if len(a)!=9000||a[0]!=42||b!=nil{return}
 a=<-c
 if a==nil{println("ok")}
}`)
	checkProjection(t, dir, 9000, 4)
}

// Main exits after the first handoff. The parked worker owns both old
// destinations and the first message until the second wait is cancelled.
func TestParallelSliceStoreCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func consume(in <-chan []byte) {
 a:=make([]byte,9000)
 b:=make([]byte,9000)
 a,b=<-in,<-in
 println(len(a),len(b))
}
func main(){
 in:=make(chan []byte)
 go consume(in)
 p:=make([]byte,9000)
 in<-p
 println("ok")
}`)
	checkProjection(t, dir, 9000, 3)
}

func TestSliceReceiveStoreReject(t *testing.T) {
	for _, body := range []string{
		"v:=a[:];a=<-c;println(len(v))",
		"p:=&a[0];a,b=b,<-c;println(*p)",
		"a,b=<-c,a;println(a[8])",
		"a,a=<-c,b",
		"v:=a[:];ok:=false;a,ok=<-c;println(len(v),ok)",
		"v:=a[:];a,ok:=<-c;println(len(v),ok)",
		"p:=&a[0];a,ok:=<-c;println(*p,ok)",
		"p:=&a[0];select{case a=<-c:println(*p)}",
		"v:=a[:];ok:=false;select{case a,ok=<-c:};println(len(v),ok)",
		"ok:=false;a,ok=<-c;if ok{println(a[8])}",
		"var flags [1]bool;a,flags[0]=<-c;println(flags[0])",
	} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan<- []byte){p:=make([]byte,1);c<-p}
func main(){
 c:=make(chan []byte)
 go send(c)
 a:=make([]byte,9)
 b:=make([]byte,9)
 `+body+`
 println(len(a),len(b))
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSliceResetAfterGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 var s []int
 s=append(s,1)
 s=nil
 if s==nil{println("ok")}
}`)
	compareOutputs(t, dir, "ok\n")
}

// Hold back the producer until the default arm has observed the old
// value. A winning receive then replaces it, including on closure.
func TestSliceReceiveStore(t *testing.T) {
	for _, tc := range []struct{ name, read, closed, want string }{
		{"pair", "a,ok=<-c", "a,ok=<-c", "false"},
		{"selected", "select{case a,ok=<-c:}", "select{case a,ok=<-c:}", "false"},
		{"single", "a,ok=<-c", "select{case a=<-c:}", "true"},
		{"discard", "a,ok=<-c", "a,_=<-c", "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan<- []byte,start <-chan int){
 n:=<-start
 x:=make([]byte,9000)
 x[0]=byte(n)
 c<-x
 close(c)
}
func main(){
 c:=make(chan []byte)
 start:=make(chan int)
 go send(c,start)
 a:=make([]byte,9000)
 a[0]=41
 ok:=false
 select{case a,ok=<-c:return;default:}
 if ok||len(a)!=9000||a[0]!=41{return}
 start<-42
 `+tc.read+`
 if !ok||len(a)!=9000||a[0]!=42{return}
 `+tc.closed+`
 if a!=nil{return}
 if ok!=`+tc.want+`{return}
 println("ok")
}`)
			checkProjection(t, dir, 9000, 2)
		})
	}
}

// Only the names introduced by := acquire a new lexical binding.
// Existing owners are replaced and shadowed owners are untouched.
func TestReceiveDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		count      int
	}{
		{"new status", `a:=make([]byte,9000)
 a,ok:=<-c
 if !ok||len(a)!=9000||a[0]!=42{return}
 a,ok=<-c
 if ok||a!=nil{return}`, 2},
		{"new buffer", `ok:=false
 a,ok:=<-c
 if !ok||len(a)!=9000||a[0]!=42{return}
 b,ok:=<-c
 if ok||b!=nil||a[0]!=42{return}`, 1},
		// The outer array stays on the stack. Only the message allocates.
		{"shadow", `a:=make([]byte,9000)
 a[0]=99
 ok:=false
 if a,ok:=<-c;!ok||len(a)!=9000||a[0]!=42{return}
 if ok||len(a)!=9000||a[0]!=99{return}`, 1},
		{"new status on close", `a:=<-c
 if len(a)!=9000||a[0]!=42{return}
 a,ok:=<-c
 if ok||a!=nil{return}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan<- []byte){
 b:=make([]byte,9000)
 b[0]=42
 c<-b
 close(c)
}
func main(){
 c:=make(chan []byte)
 go send(c)
 `+tc.body+`
 println("ok")
}`)
			checkProjection(t, dir, 9000, tc.count)
		})
	}
}
