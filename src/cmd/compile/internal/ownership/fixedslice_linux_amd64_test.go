// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixedSliceReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	for _, tc := range []struct {
		name, main, events string
		sizes              []int
	}{
		{"normal", fixedMain, "1 -1 2 -2 3 -3 write", []int{16402, 16402, 8193}},
		{"forward", `package main
import "example.org/check/leaf"
func read(skip bool)int{
 s:=leaf.New()
 if skip{goto end}
 if len(s)>0{
  t:=leaf.Spare()
  if cap(t)==8193{goto end}
  return 0
 }
end:
 return len(s)
}
func main(){if read(true)+read(false)==14{println("pass")}}`, "1 -1 2 3 -3 -2 write", []int{16402, 16402, 8193}},
		{"bounds", `package main
import "example.org/check/leaf"
func read(i int)int{
	a:=leaf.New()
	a[0]=4
	n:=leaf.New()[i]
	return int(a[0])+int(n)
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	_=read(7)
	println("missed")
}`, "1 2 -2 -1 write", []int{16402, 16402}},
		{"worker", `package main
import "example.org/check/leaf"
func work() int { s:=leaf.New(); return len(s) }
func worker(c chan int){ n:=work(); c<-n; c<-8 }
func main(){ c:=make(chan int);go worker(c);n:= <-c;if n==7 {println("pass")} }`, "A B 1 -1 write -B -A", []int{16402}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", tc.main)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestFixedSlicePools(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
// Force physical allocations even when only a header is observed.
//go:noinline
func cell() []byte { return make([]byte,0,64) }
//go:noinline
func page() []byte { return make([]byte,1,65) }
//go:noinline
func full() []uint64 { return make([]uint64,512) }
//go:noinline
func mapped() []byte { return make([]byte,0,12289) }
func main(){
	a:=cell();b:=page();c:=full();d:=mapped()
	if len(a)==0 && cap(a)==64 && len(b)==1 && cap(b)==65 && len(c)==512 && cap(d)==12289 {println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 1, 2)
	}
}

func TestMixedAllocationReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", mixedLeaf)
	const prefix = `package main
import "example.org/check/leaf"
func host(k int) int {
	p := leaf.NewPage()
	s := leaf.New()
	q := leaf.NewPage()
	v := leaf.Words(s)
	p[0] = 1
	q[12288] = 2
	if k == 0 {
		return int(p[0])
	}
	return leaf.Count(v) + int(q[12288])
}
`
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"returns", `func main(){if host(0)==1 && host(1)==9{println("pass")}}`, "1 2 3 -3 -2 -1 4 5 6 -4 -6 -5 write", []int{12289, 16402, 12289, 12289, 16402, 12289}},
		{"worker", `func worker(c chan int){n:=host(1);c<-n;c<-8}
func main(){c:=make(chan int);go worker(c);n:= <-c;if n==9{println("pass")}}`, "A B 1 2 3 -1 -3 -2 write -B -A", []int{12289, 16402, 12289}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", prefix+tc.body)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if msg, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v\n%s", flags, err, msg)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestScopedAllocationReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func work(stop int) (int, bool) {
	outer:=leaf.NewPage()
	outer[0]=4
	for i:=range 4 {
		s:=leaf.New()
		if i==0 {continue}
		if t:=leaf.Spare(); cap(t)>0 {
			p:=leaf.NewPage()
			q:=p
			q[0]=byte(len(s))
			if i==stop {return int(q[0])+int(outer[0]),true}
			break
		}
	}
	return int(outer[0]),false
}
func main(){
	if v,ok:=work(1); !ok || v!=11 {return}
	if v,ok:=work(3); ok || v!=4 {return}
	println("pass")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, msg)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"),
			"1 2 -2 3 4 5 -5 -4 -3 -1 6 7 -7 8 9 10 -10 -9 -8 -6 write",
			12289, 16402, 16402, 8193, 12289, 12289, 16402, 16402, 8193, 12289)
	}
}

func TestScopedContainerPools(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func buffer() []byte {return make([]byte,7)}
func work(k int) int {
	m:=make(map[int]int)
	s:=buffer()
	var a []int
	for i:=range 24 {a=append(a,i);m[i]=i}
	if k==0{return len(m)+len(a)+len(s)}
	clear(m)
	m[1]=7
	return m[1]+len(a)
}
func main(){
	for range 1000 {
		if work(0)!=55 || work(1)!=31{return}
	}
	println("pass")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, msg)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 0)
	}
}

func TestPrivatePointerQueue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func run(early bool) int {
	s:=leaf.New()
	queue:=make(chan *leaf.Page, 2)
	p:=leaf.NewPage()
	p[0]=1
	q:=leaf.NewPage()
	q[0]=2
	queue<-p
	queue<-q
	if early {return len(s)+len(queue)}
	a:=<-queue
	queue<-a
	close(queue)
	b:=<-queue
	c:=<-queue
	return 10*int(b[0])+int(c[0])+len(queue)
}
func take() *int {
	queue:=make(chan *int,1)
	p:=new(int)
	*p=9
	queue<-p
	q:=<-queue
	return q
}
func main(){
	p:=take()
	if *p==9 && run(true)==9 && run(false)==21 {println("pass")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, msg)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("%v: %v, %q", flags, err, out)
		}
		if len(flags) != 0 {
			checkOwnershipMappingTrace(t, app, "1 2 3 -3 -2 -1 4 5 6 -4 -6 -5 write",
				16402, 12289, 12289, 16402, 12289, 12289)
		}
	}
}

func TestSwitchAllocationReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", switchProgram)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 -3 -2 4 5 -5 -4 6 7 8 -8 -7 -6 9 -9 -1 write",
			12289, 16402, 8193, 16402, 12289, 16402, 12289, 8193, 16402)
	}
}

func TestFactoryGrowthMappings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func data() []uint64 {return make([]uint64,0,2048)}
func use(k int) int {
	s:=data()
	for i:=range k {s=append(s,uint64(i))}
	sum:=0
	for _,x:=range s{sum+=int(x)}
	return sum
}
func spread()bool{
	s:=data()
	var block [128]uint64
	for i:=range block{block[i]=uint64(i)}
	for range 128{s=append(s,block[:]...)}
	s=append(s,s...)
	for i,v:=range s{if v!=uint64(i&127){return false}}
	return len(s)==32768
}
func main(){
	if use(0)==0 && use(2048)==2047*2048/2 && use(16384)==16383*16384/2 && spread(){println("ok")}
}`)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "inject=mremap:error=ENOMEM", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("requires ptrace and strace fault injection: %v %s", err, out)
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, msg)
		}
		for _, errno := range []string{"native", "ENOMEM"} {
			args := []string{"-qq", "-o", trace, "-e", "trace=mmap,mremap,munmap"}
			if errno != "native" {
				args = append(args, "-e", "inject=mremap:error="+errno)
			}
			if out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("%v %s: %v %q", flags, errno, err, out)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(data), "mmap(NULL, 16384,"); got != 4 {
				t.Fatalf("got %d initial mappings, want 4\n%s", got, data)
			}
			checkSliceMappings(t, string(data), errno)
		}
	}
}

func TestSharedReturnCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func report(v int) {if v==1 {println("pass")}}
func work(n int)int {
	s:=leaf.New()
	if n<0 {return len(s)}
	p:=leaf.NewPage()
	p[0]=byte(n)
	if n==0 {return len(s)}
	defer report(n)
	switch n {
	case 1:
		return int(p[0])
	default:
		return len(s)+int(p[0])
	}
}
func main(){
	if work(-1)!=7 || work(0)!=7 || work(1)!=1 || work(3)!=10 { println("bad") }
}`)
	for _, flags := range [][]string{nil, {"-ownership", "-gcflags=-m=2"}, {"-ownership", "-gcflags=all=-N -l"}} {
		msg, err := build(t, dir, flags...)
		if err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if len(flags) == 0 {
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || string(out) != "pass\n" {
				t.Fatalf("ordinary: %v %q", err, out)
			}
			continue
		}
		if flags[1] == "-gcflags=-m=2" && !strings.Contains(msg, "shared cleanup of 2 allocations across 3 returns in work") {
			t.Fatalf("missing shared return proof:\n%s", msg)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 3 -3 -2 4 5 write -5 -4 6 7 -7 -6", 16402, 16402, 12289, 16402, 12289, 16402, 12289)
	}
}

// Four returns share two releases. Only the last two share the third.
// One branch has an unrelated temporary, and one defer prints before
// the final cleanup. Check both the order and the size of each release.
func TestSharedCleanupSuffixes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func report(n int) {if n==3 {println("pass")}}
func work(n int) int {
 s:=leaf.New()
 p:=leaf.NewPage()
 p[0]=byte(n)
 defer report(n)
 if n==0 {return len(s)}
 if n==1 {
  q:=leaf.Spare()
  return int(p[0])+len(s)+cap(q)
 }
 t:=leaf.NewPage()
 t[0]=byte(n+1)
 if n==2 {return int(t[0])+len(s)}
 return int(p[0])+int(t[0])+len(s)
}
func main(){
 if work(0)!=7 || work(1)!=8201 || work(2)!=10 || work(3)!=14 {println("bad")}
}`)
	compareOutputs(t, dir, "pass\n")
	for _, flags := range []string{"-m=2 -d=ssa/check/on", "-N -l"} {
		msg, err := build(t, dir, "-ownership", "-gcflags="+flags)
		if err != nil {
			t.Fatalf("build %s: %v\n%s", flags, err, msg)
		}
		if flags != "-N -l" {
			for _, proof := range []string{"shared cleanup of 2 allocations across 4 returns in work", "shared cleanup of 3 allocations across 2 returns in work"} {
				if !strings.Contains(msg, proof) {
					t.Fatalf("missing %q in %s", proof, msg)
				}
			}
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 5 -5 -4 -3 6 7 8 -8 -7 -6 9 10 11 write -11 -10 -9",
			16402, 12289, 16402, 12289, 8193, 16402, 12289, 12289, 16402, 12289, 12289)
	}
}

func TestSharedCleanupLoopAndClosure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func scan(n int) int {
	s := leaf.New()
	for i := range n {
		p := leaf.NewPage()
		p[0] = byte(i)
		if i == 1 { return int(p[0]) + len(s) }
		if i == 2 { return len(s) + int(p[0]) }
	}
	return -1
}
func callback(n int) int {
	s := leaf.New()
	p := leaf.NewPage()
	p[0] = byte(n)
	add := func(x int) int { return x+n }
	if n == 0 { return add(len(s)) }
	return add(int(p[0])+len(s))
}
func main() {
	if scan(2)==8 && callback(0)==7 && callback(4)==15 { println("pass") }
}`)
	for _, flags := range []string{"-m=2", "-m=2 -d=ssa/check/on"} {
		msg, err := build(t, dir, "-ownership", "-gcflags="+flags)
		if err != nil {
			t.Fatalf("build %s: %v\n%s", flags, err, msg)
		}
		for _, fn := range []string{"scan", "callback"} {
			if !strings.Contains(msg, "shared cleanup of 2 allocations across 2 returns in "+fn) {
				t.Fatalf("missing shared cleanup in %s:\n%s", fn, msg)
			}
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 3 -3 -1 4 5 -5 -4 6 7 -7 -6 write",
			16402, 12289, 12289, 16402, 12289, 16402, 12289)
	}
}

func TestBulkReleasePaths(t *testing.T) {
	for _, tc := range []struct {
		name, decl, source, events string
		sizes                      []int
	}{
		{"string first", "s:=x+x; a:=buf()", "s", "1 2 -1 -2 write", []int{16386, 8193}},
		{"slice first", "a:=buf();s:=x+x", "s", "1 2 -2 -1 write", []int{8193, 16386}},
		{"converted source", "s:=x+x; a:=buf()", "[]byte(s)", "1 2 -1 -2 write", []int{16386, 8193}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func buf()[]byte{return make([]byte,8193)}
func fill(x string)bool{
	`+tc.decl+`
	if len(a)<8193||copy(a,`+tc.source+`)!=8193||a[8192]!='a'{return false}
	clear(a)
	return a[8192]==0
}
func main(){if fill("`+strings.Repeat("a", 8193)+`"){println("pass")}}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestViewChainRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", viewChainLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(stop bool)int{
 s:=leaf.New()
 if len(s)!=8{return 0}
 a:=s[1:7:7]
 b:=leaf.Tail(a)
 c:=leaf.Pair(b)
 d:=a[4:6:6]
 leaf.Fill(c,d)
 if stop{return d[0]}
 s=append(s,c...)
 if len(s)!=10||s[8]!=7{return 0}
 return s[5]
}
func main(){if run(true)==42&&run(false)==42{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 72000, 72000)
	}
}

// FIFO discards can free an older mapping while a newer one is queued.
// Check the address order through an early return and a closed receive.
func TestPrivateDiscardRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(early bool) int {
 q:=make(chan *leaf.Page,2)
 a:=leaf.NewPage()
 b:=leaf.NewPage()
 b[0]=7
 q<-a
 q<-b
 _,ok:=<-q
 if !ok{return -1}
 if early{return len(q)}
 close(q)
 p:=<-q
 _,ok=<-q
 if ok{return -2}
 return int(p[0])
}
func main(){if run(true)==1 && run(false)==7{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, msg)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -1 -2 3 4 -3 -4 write", 12289, 12289, 12289, 12289)
	}
}

// A fallthrough leaves its case, retaining only the switch initializer.
// The default is in the middle and can also be reached directly.
func TestSwitchFallthroughRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func f(n int)int{
	switch outer:=leaf.NewPage(); n {
	case 1:
		s:=leaf.New()
		outer[0]=byte(len(s))
		fallthrough
	default:
		t:=leaf.Spare()
		if cap(t)!=8193{return 0}
		outer[0]++
		fallthrough
	case 3:
		return int(outer[0])
	}
}
func main(){if f(1)==8 && f(2)==1 && f(3)==0{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, msg)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 3 -3 -1 4 5 -5 -4 6 -6 write", 12289, 16402, 8193, 12289, 8193, 12289)
	}
}

// Continue and break both release three nested owners while retaining
// the for initializer. A break to the outer switch crosses two loops.
func TestNamedBranchRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run()int{
	n:=0
Loop:
	for first:=leaf.NewPage();n<3;{
		a:=leaf.New()
		for range 2 {
			b:=leaf.NewPage()
			switch len(a){
			case 7:
				c:=leaf.Spare()
				if cap(c)!=8193{return 0}
				n++
				first[0]=byte(n)
				b[0]=first[0]
				if b[0]==1{continue Loop}
				break Loop
			}
		}
	}
Choice:
	switch n{
	case 2:
		for range 2{
			t:=leaf.Spare()
			for range 2{
				p:=leaf.NewPage()
				p[0]=byte(cap(t)-8192)
				n+=int(p[0])
				break Choice
			}
		}
	}
	return n
}
func main(){if run()==3{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, msg)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 -4 -3 -2 5 6 7 -7 -6 -5 -1 8 9 -9 -8 write", 12289, 16402, 12289, 8193, 16402, 12289, 8193, 8193, 12289)
	}
}

// Deletion and compaction return shorter borrowed headers. The sole
// release must use the original base and allocation size even when
// both projections have length zero.
func TestFilterRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func filter(drop bool)bool{
 data:=make([]byte,131073)
 for i:=range data{data[i]=byte(i&1)}
 kept:=slices.DeleteFunc(data,func(v byte)bool{return drop||v==0})
 unique:=slices.CompactFunc(kept,func(a,b byte)bool{return a==b})
 if drop{return unique!=nil&&len(unique)==0&&cap(unique)==131073}
 return len(kept)==65536&&len(unique)==1&&unique[0]==1&&data[1]==0
}
func main(){if filter(true)&&filter(false){println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 131073, 131073)
	}
}

// Each argument must stay live until its consumer returns or unwinds.
// An argument after a failed one must never acquire storage.
func TestTemporaryMakeRelease(t *testing.T) {
	const recoverPanic = `defer func(){if recover()!=nil{println("pass")}}();`

	for _, tc := range []struct {
		name, helpers, body, events string
		sizes                       []int
	}{
		{"two", "", "n:=pair(make([]byte,131073),make([]byte,131075));if n==42{println(\"pass\")}", "1 2 -2 -1 write", []int{131073, 131075}},
		{"nested", "", "n:=take(make([]byte,131073),first(make([]byte,131075)));if n==42{println(\"pass\")}", "1 2 -2 -1 write", []int{131073, 131075}},
		{"loop", "", "for range 2 { n:=take(make([]byte,131073),2);if n==42{println(\"pass\")} }", "1 -1 write 2 -2 write", []int{131073, 131073}},
		{"skip", "func yes() bool { return true }", "if yes() || take(make([]byte,131073),2)>0 {println(\"pass\")}", "write", []int{}},
		{"trailing failure", "func fail() int { panic(1) }", recoverPanic + "take(make([]byte,131073),fail())", "1 write -1", []int{131073}},
		{"argument failure", `
func fail() int { panic(1) }
func consume(a []byte, n int, b []byte) { println(n) }
`, recoverPanic + "consume(make([]byte,131073),fail(),make([]byte,131075))", "1 write -1", []int{131073}},
		{"callee failure", `
func stop(a,b []byte) { if len(a)>0 && len(b)>0 {panic(1)} }
`, recoverPanic + "stop(make([]byte,131073),make([]byte,131075))", "1 2 write -2 -1", []int{131073, 131075}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func first(s []byte)int { if len(s)>0 { return int(s[0])+2 };return 0 }
func take(s []byte,n int)int { if len(s)>0 { s[0]=40;return int(s[0])+n };return 0 }
func pair(a,b []byte)int {
	if len(a)>0 && len(b)>0 {
		a[0]=40
		b[0]+=2
		return int(a[0])+int(b[0])
	}
	return 0
}
`+tc.helpers+"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, strings.Repeat("pass\n", strings.Count(tc.events, "write")))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

// The first two allocations must remain live across an intervening
// acquisition until the selected view is dead. The third remains live
// across both releases. A return from inside the last use bypasses
// normal retirement and releases the entire active frame.
func TestFrameLastUse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(pick,early bool)int{
 a:=make([]byte,131073)
 b:=make([]byte,147457)
 a[1],b[1]=3,4
 var v []byte
 if pick{v=a}else{v=b}
 c:=make([]byte,155649)
 c[0]=6
 n:=0
 if len(v)>1 {
  if early{return int(v[1])}
  n=int(v[1])
 }
 d:=make([]byte,163841)
 d[0]=7
 return n+int(c[0])+int(d[0])
}
func main(){
 if work(true,false)==16 && work(false,false)==17 && work(true,true)==3{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"),
			"1 2 3 -2 -1 4 -4 -3 5 6 7 -6 -5 8 -8 -7 9 10 11 -11 -10 -9 write",
			131073, 147457, 155649, 163841, 131073, 147457, 155649, 163841, 131073, 147457, 155649)
	}
}

// A single frame can combine sized allocations and growth from both
// empty and stack-backed headers. End each loan at its last read.
func TestMixedBufferLastUse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 var a []byte
 a=append(a,make([]byte,1<<18)...)
 a[0]=1
 v:=a[:1]
 b:=make([]byte,131073)
 b[0]=2
 n:=int(v[0])
 c:=[]byte{3}
 c=append(c,make([]byte,(1<<18)-1)...)
 n+=int(c[0])
 n+=int(b[0])
 if n==6{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"),
			"1 2 -1 3 -3 -2 write", 1<<18, 131073, 1<<18)
	}
}

// Returning a cursor extends the loan, without moving the mapping's
// release address to the first visible byte. Both exits release it.
func TestCursorViewRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "scan/scan.go", cursorLibrary+`
//go:noinline
func Buffer() []byte {return make([]byte,70000)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/scan"
func run(stop bool) byte {
 p:=scan.Buffer()
 if len(p)<6{return 0}
 p[0]=' '
 p[1]=41
 p[5]=' '
 field:=scan.Trim(p[:6])
 if len(field)!=4{return 0}
 if stop{return field[0]}
 field[0]++
 return p[1]
}
func main(){if run(true)==41 && run(false)==42{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 70000, 70000)
	}
}

func TestViewStorageReleases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func scratch() []byte{return make([]byte,70001)}
//go:noinline
func input() []byte{return make([]byte,70003)}
//go:noinline
func scan(s []byte) ([]byte,[]byte,int){
 tmp:=scratch()
 tmp[0]=byte(len(s))
 if len(s)<2{return s,nil,int(tmp[0])}
 saved:=s
 s=s[1:]
 return saved[:1],s,int(tmp[0])
}
func main(){
 data:=input()
 a,b,n:=scan(data[:1])
 c,d,k:=scan(data[:3])
 if len(d)>0{d[0]=7}
 if n==1 && k==3 && len(a)==1 && b==nil && len(c)==1 && data[1]==7{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		// The linker can supply a separate stack for the entry frame.
		const want = "1 2 -2 3 -3 write -1"
		events := ownershipMappingTrace(t, filepath.Join(dir, "app"), "pass\n", 70003, 70001, 70001)
		if events != want && events != "A "+want+" -A" {
			t.Fatalf("%v: mapping events %q, want %q with balanced stack", flags, events, want)
		}
	}
}

func TestOrderedWindowReleases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
//go:noinline
func input() []byte{return make([]byte,70001)}
func main(){
 s:=input()
 s[3]=7
 s=slices.Delete(s,1,3)
 if len(s)==69999 && s[1]==7{println("pass");return}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		const want = "1 write -1"
		events := ownershipMappingTrace(t, filepath.Join(dir, "app"), "pass\n", 70001)
		if events != want && events != "A "+want+" -A" {
			t.Fatalf("%v: mapping events %q, want %q with balanced stack", flags, events, want)
		}
	}
}

// The callee writes both temporary copies. Both mappings must be
// released before the caller observes the scalar result.
func TestByteArgumentReleases(t *testing.T) {
	// Use a size larger than the runtime span pool can supply.
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Edit(p,q []byte)bool{
 if len(p)==0 || len(q)==0{return false}
 p[0]='a'
 q[0]++
 return p[0]=='a' && q[0]=='y'
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func check(s string)bool{return leaf.Edit([]byte(s),[]byte(s))}
func main(){if check("`+strings.Repeat("x", 262147)+`"){println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		const want = "1 2 -2 -1 write"
		events := ownershipMappingTrace(t, filepath.Join(dir, "app"), "pass\n", 262147, 262147)
		if events != want && events != "A "+want+" -A" {
			t.Fatalf("%v: mapping events %q, want %q with balanced stack", flags, events, want)
		}
	}
}
